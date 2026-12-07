package repos

// The access review sets of the entitlement export (ADR-0059 story R4.3,
// issue 2549; the row shapes are internal/domain/entitlements/access_review.go):
//
//   - role_holders: every standing assignment of an administration-mode role
//     NOW (auth_core__user_role), with the latest `granted` row of the grant
//     history for it: since when, by whom, from which source;
//   - role_history: the rows of elitea_auth.admin_role_grants (shared 0260)
//     that occurred in the period, every mode;
//   - tokens: the personal access tokens whose admin_access is not `none`
//     NOW (shared 0265), as the Access page lists them;
//   - elevations: the elevations whose life overlaps the period (shared 0269
//     and later), with the latest review attestation (shared 0283).
//
// Every set is read in ONE read-only repeatable-read snapshot, counted first
// so the audit row can name the counts before the first byte leaves. The
// queries never select a token's uuid, an elevation's reason text, its
// denial text or a note: the export cannot leak what it does not read.

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/entitlements"
)

// AccessReviewQuery is what one access review export reads.
type AccessReviewQuery struct {
	// Sets are the sets, each at most once, in export order.
	Sets   []string
	Period entitlements.AccessReviewPeriod
}

// AccessReviewAudit is the audit_events row of one access review export.
type AccessReviewAudit struct {
	UserID int64
	Actor  string
	Format string
	Sets   []string
	Period entitlements.AccessReviewPeriod
	// Counts are the rows of each set.
	Counts map[string]int
	Route  string
	// ActingRoles are the caller's standing administration roles, nil when
	// the request resolved none; CredentialKind is the credential_kind
	// value, "" for NULL.
	ActingRoles    []string
	CredentialKind string
}

const accessReviewHoldersSQL = `
SELECT account.id::bigint, COALESCE(account.name, account.email, ''), COALESCE(account.email, ''),
       account.suspended IS NOT TRUE, role.name,
       latest.occurred_at, latest.actor_user_id::bigint, actor.email, latest.source
FROM public.auth_core__user_role AS assignment
JOIN public.auth_core__role AS role ON role.id = assignment.role_id AND role.mode = 'administration'
JOIN public.auth_core__user AS account ON account.id = assignment.user_id
LEFT JOIN LATERAL (
    SELECT grant_row.occurred_at, grant_row.actor_user_id, grant_row.source
    FROM elitea_auth.admin_role_grants AS grant_row
    WHERE grant_row.user_id = assignment.user_id AND grant_row.role_name = role.name
      AND grant_row.role_mode = role.mode AND grant_row.action = 'granted'
    ORDER BY grant_row.occurred_at DESC, grant_row.id DESC
    LIMIT 1) AS latest ON true
LEFT JOIN public.auth_core__user AS actor ON actor.id = latest.actor_user_id
ORDER BY account.id, role.name`

// $1 from, $2 to (infinity for an open end).
const accessReviewHistorySQL = `
SELECT grant_row.id, grant_row.occurred_at, grant_row.user_id::bigint, account.name, account.email,
       grant_row.role_name, grant_row.role_mode, grant_row.action,
       grant_row.actor_user_id::bigint, actor.email, grant_row.source, grant_row.source_ref
FROM elitea_auth.admin_role_grants AS grant_row
LEFT JOIN public.auth_core__user AS account ON account.id = grant_row.user_id
LEFT JOIN public.auth_core__user AS actor ON actor.id = grant_row.actor_user_id
WHERE grant_row.occurred_at >= $1 AND grant_row.occurred_at < $2
ORDER BY grant_row.occurred_at, grant_row.id`

// A row with uuid NULL is a native device session anchor, not a personal
// access token (shared 0265), as in the Access listing.
const accessReviewTokensSQL = `
SELECT token.id::bigint, token.name, account.id::bigint, COALESCE(account.name, account.email, ''),
       COALESCE(account.email, ''), account.suspended IS TRUE,
       token.admin_access, token.admin_scopes, token.expires
FROM public.auth_core__token AS token
JOIN public.auth_core__user AS account ON account.id = token.user_id
WHERE token.uuid IS NOT NULL AND token.admin_access <> 'none'
ORDER BY account.id, token.id`

// An elevation belongs to the period when its life overlaps it: from the
// request to the end; or, for a started elevation that was never closed, to
// its expiry (an active elevation is the predicate expires_at > now(), and no
// job has to set ended_at, shared 0269); or to the decision of a request that
// was not approved. A request still pending, or approved and not started, is
// open. $1 from, $2 to.
const accessReviewElevationsSQL = `
SELECT elevation.id::text, elevation.user_id, holder.email,
       elevation.requester_user_id, elevation.approver_user_id, approver.email,
       elevation.path, elevation.level, elevation.reason_code, elevation.ticket,
       elevation.requested_at, elevation.decision, elevation.denial_reason_code, elevation.decided_at,
       elevation.started_at, elevation.expires_at, elevation.ended_at, elevation.end_reason,
       elevation.review_state, review.outcome, review.user_id, reviewer.email, review.created_at,
       EXISTS (SELECT 1 FROM elitea_auth.admin_elevation_items AS note
               WHERE note.elevation_id = elevation.id AND note.kind = 'note' AND note.acknowledgement)
FROM elitea_auth.admin_elevations AS elevation
LEFT JOIN public.auth_core__user AS holder ON holder.id = elevation.user_id
LEFT JOIN public.auth_core__user AS approver ON approver.id = elevation.approver_user_id
LEFT JOIN LATERAL (
    SELECT item.outcome, item.user_id, item.created_at
    FROM elitea_auth.admin_elevation_items AS item
    WHERE item.elevation_id = elevation.id AND item.kind = 'review'
    ORDER BY item.created_at DESC, item.id DESC
    LIMIT 1) AS review ON true
LEFT JOIN public.auth_core__user AS reviewer ON reviewer.id = review.user_id
WHERE elevation.requested_at < $2
  AND COALESCE(elevation.ended_at,
               elevation.expires_at,
               CASE WHEN elevation.decision IS DISTINCT FROM 'approved' THEN elevation.decided_at END,
               'infinity'::timestamptz) >= $1
ORDER BY elevation.requested_at, elevation.id`

// accessReviewSQL is the statement of a set and whether it takes the period.
func accessReviewSQL(set string) (string, bool) {
	switch set {
	case entitlements.SetRoleHolders:
		return accessReviewHoldersSQL, false
	case entitlements.SetRoleHistory:
		return accessReviewHistorySQL, true
	case entitlements.SetTokens:
		return accessReviewTokensSQL, false
	case entitlements.SetElevations:
		return accessReviewElevationsSQL, true
	}
	return "", false
}

// periodBounds are the period as the queries take it: open ends are
// -infinity and infinity.
func periodBounds(period entitlements.AccessReviewPeriod) []any {
	from := pgtype.Timestamptz{InfinityModifier: pgtype.NegativeInfinity, Valid: true}
	if !period.From.IsZero() {
		from = pgtype.Timestamptz{Time: period.From, Valid: true}
	}
	to := pgtype.Timestamptz{InfinityModifier: pgtype.Infinity, Valid: true}
	if !period.To.IsZero() {
		to = pgtype.Timestamptz{Time: period.To, Valid: true}
	}
	return []any{from, to}
}

// StreamAccessReview counts the sets of query, calls before with the counts,
// then emits every row of each set in order, from one read-only snapshot. An
// error from before or emit stops the export and is returned as is.
func (s *Entitlements) StreamAccessReview(
	ctx context.Context, query AccessReviewQuery,
	before func(counts map[string]int) error, emit func(set string, row entitlements.AccessReviewRow) error,
) error {
	if err := s.ready(); err != nil {
		return err
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return fmt.Errorf("access review: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	bounds := periodBounds(query.Period)
	counts := make(map[string]int, len(query.Sets))
	for _, set := range query.Sets {
		statement, periodic := accessReviewSQL(set)
		if statement == "" {
			return fmt.Errorf("access review: unknown set %q", set)
		}
		var args []any
		if periodic {
			args = bounds
		}
		var count int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM (`+statement+`) AS review_set`, args...).Scan(&count); err != nil {
			return fmt.Errorf("access review: count %s: %w", set, err)
		}
		counts[set] = count
	}
	if err := before(counts); err != nil {
		return err
	}
	for _, set := range query.Sets {
		if err := streamAccessReviewSet(ctx, tx, set, bounds, emit); err != nil {
			return err
		}
	}
	return nil
}

func streamAccessReviewSet(
	ctx context.Context, tx pgx.Tx, set string, bounds []any,
	emit func(set string, row entitlements.AccessReviewRow) error,
) error {
	statement, periodic := accessReviewSQL(set)
	var args []any
	if periodic {
		args = bounds
	}
	rows, err := tx.Query(ctx, statement, args...)
	if err != nil {
		return fmt.Errorf("access review: query %s: %w", set, err)
	}
	defer rows.Close()
	for rows.Next() {
		row, err := scanAccessReviewRow(set, rows)
		if err != nil {
			return fmt.Errorf("access review: scan %s: %w", set, err)
		}
		if err := emit(set, row); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("access review: rows %s: %w", set, err)
	}
	return nil
}

func scanAccessReviewRow(set string, rows pgx.Rows) (entitlements.AccessReviewRow, error) {
	switch set {
	case entitlements.SetRoleHolders:
		var h entitlements.RoleHolder
		err := rows.Scan(&h.UserID, &h.UserName, &h.UserEmail, &h.UserActive, &h.RoleName,
			&h.Since, &h.GrantedByID, &h.GrantedByEmail, &h.Source)
		h.Since = utcPointer(h.Since)
		return h, err
	case entitlements.SetRoleHistory:
		var c entitlements.RoleChange
		err := rows.Scan(&c.ID, &c.OccurredAt, &c.UserID, &c.UserName, &c.UserEmail,
			&c.RoleName, &c.RoleMode, &c.Action, &c.ActorUserID, &c.ActorEmail, &c.Source, &c.SourceRef)
		c.OccurredAt = c.OccurredAt.UTC()
		return c, err
	case entitlements.SetTokens:
		var t entitlements.AdminToken
		err := rows.Scan(&t.ID, &t.Name, &t.OwnerID, &t.OwnerName, &t.OwnerEmail, &t.OwnerSuspended,
			&t.AdminAccess, &t.AdminScopes, &t.Expires)
		// auth_core__token.expires is TIMESTAMP without time zone, written
		// in UTC by the token routes.
		t.Expires = utcPointer(t.Expires)
		if t.AdminScopes == nil {
			t.AdminScopes = []string{}
		}
		return t, err
	default:
		var e entitlements.Elevation
		err := rows.Scan(&e.ID, &e.UserID, &e.UserEmail, &e.RequesterUserID, &e.ApproverUserID, &e.ApproverEmail,
			&e.Path, &e.Level, &e.ReasonCode, &e.Ticket, &e.RequestedAt, &e.Decision, &e.DenialReasonCode,
			&e.DecidedAt, &e.StartedAt, &e.ExpiresAt, &e.EndedAt, &e.EndReason, &e.ReviewState,
			&e.ReviewOutcome, &e.ReviewedByUserID, &e.ReviewedByEmail, &e.ReviewedAt, &e.Acknowledged)
		e.RequestedAt = e.RequestedAt.UTC()
		for _, field := range []**time.Time{&e.DecidedAt, &e.StartedAt, &e.ExpiresAt, &e.EndedAt, &e.ReviewedAt} {
			*field = utcPointer(*field)
		}
		return e, err
	}
}

func utcPointer(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	utc := value.UTC()
	return &utc
}

// RecordAccessReview writes the audit_events row of one access review
// export, synchronously: an export the trail cannot record is refused by the
// caller. The action names the format, the sets with their row counts and the
// period.
func (s *Entitlements) RecordAccessReview(ctx context.Context, record AccessReviewAudit) error {
	if err := s.ready(); err != nil {
		return err
	}
	// The person is the user id; no email is stored (ADR-0058 E11.1b). A
	// caller with no user id is named by its label.
	var user, label any
	if record.UserID > 0 {
		user = int32(record.UserID)
	} else {
		label = nullableText(truncateEvidence(audit.NonPersonLabel(record.Actor), 256))
	}
	parts := make([]string, 0, len(record.Sets))
	for _, set := range record.Sets {
		parts = append(parts, fmt.Sprintf("%s=%d", set, record.Counts[set]))
	}
	action := fmt.Sprintf("export access review %s: %s; period %s to %s", record.Format,
		strings.Join(parts, " "), periodEnd(record.Period.From, "open"), periodEnd(record.Period.To, "open"))
	var roles any
	if record.ActingRoles != nil {
		roles = record.ActingRoles
	}
	if _, err := s.pool.Exec(ctx, `
INSERT INTO centry.audit_events
    (timestamp, user_id, actor_label, event_type, action, http_method, http_route, status_code, duration_ms,
     is_error, entity_type, entity_name, acting_roles, credential_kind)
VALUES (clock_timestamp(), $1, $2, 'api', $3, 'GET', $4, 200, 0, false, 'access_review', $5, $6, $7)`,
		user, label, truncateEvidence(action, 512),
		truncateEvidence(record.Route, 512), record.Format, roles, nullableText(record.CredentialKind)); err != nil {
		return fmt.Errorf("access review: record the export: %w", err)
	}
	return nil
}

func periodEnd(at time.Time, open string) string {
	if at.IsZero() {
		return open
	}
	return at.UTC().Format(time.RFC3339)
}
