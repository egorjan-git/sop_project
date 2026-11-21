SELECT r.run_id,
       (r.scope_config->>'channel_id')::bigint AS channel_id,
       r.scope_config->>'channel_name' AS channel_name,
       (r.period_start AT TIME ZONE 'Europe/Moscow')::date AS from_date,
       ((r.period_end AT TIME ZONE 'Europe/Moscow')::date - 1) AS through_date,
       r.mode, r.status, r.started_at, r.finished_at,
       r.processed_pages, r.fetched_messages, r.selected_messages,
       r.inserted_messages, r.updated_messages, r.history_limited,
       r.scope_config->>'channel_retention_days' AS channel_retention_days,
       r.scope_config->>'initial_cursor' AS initial_cursor,
       r.error_summary,
       COALESCE(errors.entries, '[]'::jsonb) AS errors
FROM zulip.sync_runs AS r
LEFT JOIN LATERAL (
    SELECT jsonb_agg(jsonb_build_object('at', e.occurred_at, 'message', e.message)
                     ORDER BY e.error_id) AS entries
    FROM zulip.sync_errors AS e
    WHERE e.run_id = r.run_id
) AS errors ON true
WHERE r.target_id IS NULL AND r.scope_id LIKE 'live:%'
ORDER BY r.run_id DESC;
