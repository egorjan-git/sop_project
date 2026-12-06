package history

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

type RegistryImport struct {
	Registry string            `json:"registry"`
	Students []RegistryStudent `json:"students"`
}

type RegistryStudent struct {
	ExternalID   string          `json:"external_id"`
	StudentID    int64           `json:"student_id,omitempty"`
	Cohort       string          `json:"cohort"`
	ZulipUserIDs []int64         `json:"zulip_user_ids"`
	Sheets       []RegistrySheet `json:"sheets"`
}

type RegistrySheet struct {
	BookID  string `json:"book_id"`
	SheetID *int   `json:"sheet_id"`
	SheetMatch
}

type RegistryStats struct {
	Students   int
	ZulipLinks int
	SheetLinks int
}

// ImportRegistry applies reviewed links together, including the registry IDs.
// In dry-run mode the same checks and writes are performed and then rolled back.
func ImportRegistry(ctx context.Context, db *sql.DB, manifest RegistryImport, dryRun bool) (RegistryStats, error) {
	registry := strings.TrimSpace(manifest.Registry)
	if registry == "" || len(manifest.Students) == 0 {
		return RegistryStats{}, fmt.Errorf("provide a registry name and at least one student")
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return RegistryStats{}, err
	}
	defer tx.Rollback()
	// Serialize registry imports, including the creation of new student records.
	if _, err := tx.ExecContext(ctx, `LOCK TABLE integration.student_registry_ids IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return RegistryStats{}, fmt.Errorf("lock student registry: %w", err)
	}

	seenStudents := make(map[string]bool)
	sheets := make(map[sheetKey]*lockedSheet)
	var stats RegistryStats
	for i, entry := range manifest.Students {
		entry.ExternalID = strings.TrimSpace(entry.ExternalID)
		entry.Cohort = strings.TrimSpace(entry.Cohort)
		if entry.ExternalID == "" || entry.Cohort == "" || entry.StudentID < 0 || len(entry.Sheets) == 0 {
			return RegistryStats{}, fmt.Errorf("student entry %d: provide external_id, cohort and at least one sheet", i+1)
		}
		if seenStudents[entry.ExternalID] {
			return RegistryStats{}, fmt.Errorf("student entry %d: duplicate external_id", i+1)
		}
		seenStudents[entry.ExternalID] = true
		if err := importRegistryStudent(ctx, tx, registry, entry, sheets, &stats); err != nil {
			return RegistryStats{}, fmt.Errorf("student entry %d: %w", i+1, err)
		}
	}
	if dryRun {
		return stats, tx.Rollback()
	}
	if err := tx.Commit(); err != nil {
		return RegistryStats{}, err
	}
	return stats, nil
}

func importRegistryStudent(ctx context.Context, tx *sql.Tx, registry string, entry RegistryStudent,
	sheets map[sheetKey]*lockedSheet, stats *RegistryStats) error {
	const method = "reviewed_registry"
	id, err := registryStudentID(ctx, tx, registry, entry)
	if err != nil {
		return err
	}
	for _, userID := range entry.ZulipUserIDs {
		if userID <= 0 {
			return fmt.Errorf("expected a positive Zulip user ID")
		}
		if err := linkZulip(ctx, tx, id, userID, method); err != nil {
			return fmt.Errorf("link Zulip user %d: %w", userID, err)
		}
		stats.ZulipLinks++
	}
	for _, ref := range entry.Sheets {
		book := strings.TrimSpace(ref.BookID)
		if book == "" || ref.SheetID == nil || *ref.SheetID < 0 {
			return fmt.Errorf("provide a book_id and nonnegative sheet_id for every sheet")
		}
		key := sheetKey{book, *ref.SheetID}
		sheet := sheets[key]
		if sheet == nil {
			sheet, err = lockSheet(ctx, tx, key.book, key.id)
			if err != nil {
				return err
			}
			sheets[key] = sheet
		}
		if _, err := sheet.link(ctx, tx, id, ref.SheetMatch, method); err != nil {
			return fmt.Errorf("link sheet %s/%d: %w", key.book, key.id, err)
		}
		stats.SheetLinks++
	}
	stats.Students++
	return nil
}

func registryStudentID(ctx context.Context, tx *sql.Tx, registry string, entry RegistryStudent) (int64, error) {
	var id int64
	err := tx.QueryRowContext(ctx, `
		SELECT student_id FROM integration.student_registry_ids
		WHERE registry = $1 AND external_id = $2
	`, registry, entry.ExternalID).Scan(&id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	newMapping := errors.Is(err, sql.ErrNoRows)
	if newMapping {
		id = entry.StudentID
	} else if entry.StudentID != 0 && entry.StudentID != id {
		return 0, fmt.Errorf("external_id already belongs to a different student")
	}

	if id == 0 {
		err = tx.QueryRowContext(ctx, `
			INSERT INTO integration.students (cohort_code) VALUES ($1) RETURNING student_id
		`, entry.Cohort).Scan(&id)
	} else {
		err = tx.QueryRowContext(ctx, `
			UPDATE integration.students SET cohort_code = COALESCE(cohort_code, $2)
			WHERE student_id = $1 AND (cohort_code IS NULL OR cohort_code = $2)
			RETURNING student_id
		`, id, entry.Cohort).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return 0, fmt.Errorf("student %d does not exist or has a different cohort", id)
		}
	}
	if err != nil {
		return 0, err
	}
	if newMapping {
		_, err = tx.ExecContext(ctx, `
			INSERT INTO integration.student_registry_ids (registry, external_id, student_id)
			VALUES ($1, $2, $3)
		`, registry, entry.ExternalID, id)
	}
	return id, err
}
