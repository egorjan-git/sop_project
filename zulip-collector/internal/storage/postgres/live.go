package postgres

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"time"
)

func (s *PostgresStore) WithLiveChannel(ctx context.Context, channelID int64, run func() error) error {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	var locked bool
	err = conn.QueryRowContext(ctx, "SELECT pg_try_advisory_lock($1)", -channelID).Scan(&locked)
	if err != nil {
		conn.Raw(func(any) error { return driver.ErrBadConn })
		return err
	}
	if !locked {
		return fmt.Errorf("another collection is running for channel %d", channelID)
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := conn.ExecContext(unlockCtx, "SELECT pg_advisory_unlock($1)", -channelID); err != nil {
			conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}()

	return run()
}

// StartLiveScan is called under the channel lock. An unfinished scan keeps its
// run and counters, even when the previous process stopped without cleanup.
func (s *PostgresStore) StartLiveScan(ctx context.Context, scope string, channelID int64, from, until time.Time) (*PostgresStore, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var runID int64
	var status string
	err = tx.QueryRowContext(ctx, `
		SELECT run_id, status FROM zulip.sync_runs
		WHERE scope_id = $1 AND target_id IS NULL
		ORDER BY run_id DESC LIMIT 1
	`, scope).Scan(&runID, &status)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if runID != 0 && status != "completed" {
		_, err = tx.ExecContext(ctx, `
			UPDATE zulip.sync_runs SET status = 'running', finished_at = NULL
			WHERE run_id = $1
		`, runID)
	} else {
		mode := "initial"
		if runID != 0 {
			mode = "reconcile"
		}
		var cursor string
		var done bool
		err = tx.QueryRowContext(ctx, `
			SELECT cursor, is_complete FROM zulip.sync_state
			WHERE scope_id = $1 AND last_run_id IS NULL
			FOR UPDATE
		`, scope).Scan(&cursor, &done)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if done {
			mode = "reconcile"
			cursor = ""
			if _, err := tx.ExecContext(ctx, `
				UPDATE zulip.sync_state SET cursor = '', is_complete = false, updated_at = now()
				WHERE scope_id = $1
			`, scope); err != nil {
				return nil, err
			}
		}
		err = tx.QueryRowContext(ctx, `
			INSERT INTO zulip.sync_runs (scope_id, mode, period_start, period_end, scope_config)
			VALUES ($1, $2, $3, $4, jsonb_build_object('channel_id', $5::bigint, 'initial_cursor', $6::text))
			RETURNING run_id
		`, scope, mode, from, until, channelID, cursor).Scan(&runID)
	}
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &PostgresStore{db: s.db, liveRunID: runID}, nil
}

func (s *PostgresStore) PrepareLiveChannel(ctx context.Context, channelID int64, name string, retentionDays *int) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var approved bool
	err = tx.QueryRowContext(ctx, `
		INSERT INTO zulip.channels (channel_id, name, approved_public, checked_at)
		VALUES ($1, $2, true, now())
		ON CONFLICT (channel_id) DO UPDATE
		SET name = CASE WHEN zulip.channels.approved_public THEN EXCLUDED.name ELSE zulip.channels.name END,
		    updated_at = CASE WHEN zulip.channels.name IS DISTINCT FROM EXCLUDED.name
		                      AND zulip.channels.approved_public THEN now() ELSE zulip.channels.updated_at END,
		    checked_at = now()
		RETURNING approved_public
	`, channelID, name).Scan(&approved)
	if err != nil {
		return err
	}
	if !approved {
		return fmt.Errorf("channel %d is disabled in zulip.channels", channelID)
	}
	_, err = tx.ExecContext(ctx, `
		UPDATE zulip.sync_runs SET scope_config = scope_config ||
			jsonb_build_object('channel_name', $2::text, 'channel_retention_days', $3::integer)
		WHERE run_id = $1
	`, s.liveRunID, name, retentionDays)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *PostgresStore) RecordLiveFailure(ctx context.Context, channelID int64, failure error) error {
	// Ctrl-C cancels the scan context, but the failure still belongs in the report.
	reportCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()

	status := "failed"
	if errors.Is(failure, context.Canceled) {
		status = "cancelled"
	}
	_, err := s.db.ExecContext(reportCtx, `
		WITH stopped AS (
			UPDATE zulip.sync_runs SET status = $2, finished_at = now(), error_summary = $3
			WHERE run_id = $1 AND status = 'running' RETURNING run_id
		)
		INSERT INTO zulip.sync_errors (run_id, category, message, channel_id)
		SELECT run_id, $2, $3, $4 FROM stopped
	`, s.liveRunID, status, failure.Error(), channelID)
	return err
}
