-- The three sources of the Access history (GET /console/access/history;
-- ADR-0059 decision 4 "What changes on upgrade" and decision 8 "Recording
-- role use"; stories R0.10b and R3.17, issues 2588 and 2621).
--
-- Each source is paged by keyset on (time, id), newest first:
-- `before_time`/`before_id` are the position the page starts below (the
-- handler passes 'infinity' for the first page), and `from_time`/`to_time`
-- bound the period (from inclusive, to exclusive; -infinity and infinity when
-- open). Each count takes the same filters without the position.

-- A role grant has a GUID; the rows of one instant are in the order they were
-- written (seq). No before_id takes every row of the instant.
-- name: ListAccessHistoryRoleGrants :many
SELECT grant_row.id,
       grant_row.user_id,
       account.name AS user_name,
       account.email AS user_email,
       grant_row.role_name,
       grant_row.role_mode,
       grant_row.action,
       grant_row.actor_user_id,
       actor.name AS actor_name,
       actor.email AS actor_email,
       grant_row.occurred_at,
       grant_row.reason,
       grant_row.source,
       grant_row.source_ref
FROM elitea_auth.admin_role_grants AS grant_row
LEFT JOIN public.auth_core__user AS account ON account.id = grant_row.user_id
LEFT JOIN public.auth_core__user AS actor ON actor.id = grant_row.actor_user_id
WHERE (sqlc.narg(user_id)::uuid IS NULL OR grant_row.user_id = sqlc.narg(user_id)::uuid)
  AND (sqlc.narg(role_name)::text IS NULL OR grant_row.role_name = sqlc.narg(role_name)::text)
  AND grant_row.occurred_at >= sqlc.arg(from_time)::timestamptz
  AND grant_row.occurred_at < sqlc.arg(to_time)::timestamptz
  AND (grant_row.occurred_at < sqlc.arg(before_time)::timestamptz
       OR (grant_row.occurred_at = sqlc.arg(before_time)::timestamptz
           AND (sqlc.narg(before_id)::uuid IS NULL
                OR grant_row.seq < (SELECT position.seq FROM elitea_auth.admin_role_grants AS position
                                    WHERE position.id = sqlc.narg(before_id)::uuid))))
ORDER BY grant_row.occurred_at DESC, grant_row.seq DESC
LIMIT sqlc.arg(row_limit)::integer;

-- name: CountAccessHistoryRoleGrants :one
SELECT count(*)
FROM elitea_auth.admin_role_grants AS grant_row
WHERE (sqlc.narg(user_id)::uuid IS NULL OR grant_row.user_id = sqlc.narg(user_id)::uuid)
  AND (sqlc.narg(role_name)::text IS NULL OR grant_row.role_name = sqlc.narg(role_name)::text)
  AND grant_row.occurred_at >= sqlc.arg(from_time)::timestamptz
  AND grant_row.occurred_at < sqlc.arg(to_time)::timestamptz;

-- One entry per elevation, at the time it was requested: that time never
-- changes, so a page position stays valid while the elevation starts, ends and
-- is reviewed.
-- name: ListAccessHistoryElevations :many
SELECT elevation.id,
       elevation.user_id,
       account.name AS user_name,
       account.email AS user_email,
       elevation.requester_user_id,
       requester.name AS requester_name,
       requester.email AS requester_email,
       elevation.approver_user_id,
       approver.name AS approver_name,
       approver.email AS approver_email,
       elevation.level,
       elevation.path,
       elevation.reason_code,
       elevation.reason,
       elevation.requested_at,
       elevation.decision,
       elevation.started_at,
       elevation.expires_at,
       elevation.ended_at,
       elevation.end_reason,
       elevation.review_state
FROM elitea_auth.admin_elevations AS elevation
LEFT JOIN public.auth_core__user AS account ON account.id = elevation.user_id
LEFT JOIN public.auth_core__user AS requester ON requester.id = elevation.requester_user_id
LEFT JOIN public.auth_core__user AS approver ON approver.id = elevation.approver_user_id
WHERE (sqlc.narg(user_id)::uuid IS NULL OR elevation.user_id = sqlc.narg(user_id)::uuid)
  AND elevation.requested_at >= sqlc.arg(from_time)::timestamptz
  AND elevation.requested_at < sqlc.arg(to_time)::timestamptz
  AND (elevation.requested_at, elevation.id) < (sqlc.arg(before_time)::timestamptz, sqlc.arg(before_id)::uuid)
ORDER BY elevation.requested_at DESC, elevation.id DESC
LIMIT sqlc.arg(row_limit)::integer;

-- name: CountAccessHistoryElevations :one
SELECT count(*)
FROM elitea_auth.admin_elevations AS elevation
WHERE (sqlc.narg(user_id)::uuid IS NULL OR elevation.user_id = sqlc.narg(user_id)::uuid)
  AND elevation.requested_at >= sqlc.arg(from_time)::timestamptz
  AND elevation.requested_at < sqlc.arg(to_time)::timestamptz;

-- The audit rows of the central override (R0.6), served by the partial index
-- of shared 0292. The person filter is the writer. The reason TEXT is not
-- selected: the history shows the reason code only.
-- The project is the GUID of a row written after the switch (shared 0432). A row
-- from before it holds only the old number, which names no GUID here, so it is
-- listed without a project.
-- name: ListAccessHistoryCentralOverrides :many
SELECT event.id,
       event.timestamp,
       event.user_guid AS user_id,
       actor.name AS actor_name,
       actor.email AS actor_email,
       event.user_email,
       event.actor_label,
       event.credential_kind,
       event.action,
       event.http_method,
       event.http_route,
       event.status_code,
       event.project_guid,
       event.elevation_id,
       event.reason_code
FROM centry.audit_events AS event
LEFT JOIN public.auth_core__user AS actor ON actor.id = event.user_guid
WHERE event.central_override IS TRUE
  AND (sqlc.narg(user_id)::uuid IS NULL OR event.user_guid = sqlc.narg(user_id)::uuid)
  AND event.timestamp >= sqlc.arg(from_time)::timestamptz
  AND event.timestamp < sqlc.arg(to_time)::timestamptz
  AND (event.timestamp, event.id) < (sqlc.arg(before_time)::timestamptz, sqlc.arg(before_id)::bigint)
ORDER BY event.timestamp DESC, event.id DESC
LIMIT sqlc.arg(row_limit)::integer;

-- name: CountAccessHistoryCentralOverrides :one
SELECT count(*)
FROM centry.audit_events AS event
WHERE event.central_override IS TRUE
  AND (sqlc.narg(user_id)::uuid IS NULL OR event.user_guid = sqlc.narg(user_id)::uuid)
  AND event.timestamp >= sqlc.arg(from_time)::timestamptz
  AND event.timestamp < sqlc.arg(to_time)::timestamptz;

-- The audit rows of the access review export (issue 2549), served by the
-- partial index of shared 0366. The person filter is the person who ran it.
-- The format, the sets with their row counts and the period are in the
-- action text (entitlements.AccessReviewAction).
-- name: ListAccessHistoryAccessReviews :many
SELECT event.id,
       event.timestamp,
       event.user_guid AS user_id,
       actor.name AS actor_name,
       actor.email AS actor_email,
       event.actor_label,
       event.credential_kind,
       event.action,
       event.acting_roles
FROM centry.audit_events AS event
LEFT JOIN public.auth_core__user AS actor ON actor.id = event.user_guid
WHERE event.entity_type = 'access_review'
  AND (sqlc.narg(user_id)::uuid IS NULL OR event.user_guid = sqlc.narg(user_id)::uuid)
  AND event.timestamp >= sqlc.arg(from_time)::timestamptz
  AND event.timestamp < sqlc.arg(to_time)::timestamptz
  AND (event.timestamp, event.id) < (sqlc.arg(before_time)::timestamptz, sqlc.arg(before_id)::bigint)
ORDER BY event.timestamp DESC, event.id DESC
LIMIT sqlc.arg(row_limit)::integer;

-- name: CountAccessHistoryAccessReviews :one
SELECT count(*)
FROM centry.audit_events AS event
WHERE event.entity_type = 'access_review'
  AND (sqlc.narg(user_id)::uuid IS NULL OR event.user_guid = sqlc.narg(user_id)::uuid)
  AND event.timestamp >= sqlc.arg(from_time)::timestamptz
  AND event.timestamp < sqlc.arg(to_time)::timestamptz;
