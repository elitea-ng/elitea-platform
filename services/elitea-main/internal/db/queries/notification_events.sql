-- name: CurrentNotificationHighWater :one
SELECT COALESCE(MAX(seq), 0)::bigint AS cursor
FROM centry.notifications
WHERE user_id = sqlc.arg(user_id);

-- name: ListCurrentNotificationEventsAfter :many
SELECT id,
       seq,
       is_seen,
       project_id,
       user_id,
       meta,
       event_type,
       created_at,
       updated_at
FROM centry.notifications
WHERE user_id = sqlc.arg(user_id)
  AND seq > sqlc.arg(after_cursor)::bigint
ORDER BY seq
LIMIT sqlc.arg(page_limit);
