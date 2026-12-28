package eliteacore

// The Audit Trail resolves a person's email when it is READ (ADR-0058
// E11.1a, issue #2481).
//
// centry.audit_events.user_email is a copy of the address taken when the row
// was written. Read from the row, it shows the address a person had then, and
// it keeps showing it after the account is deleted. So every read here takes
// the email of a row that names a user from the account table:
//
//   - a live account: its current email;
//   - an account that no longer exists (deleted, erased): no email. The page
//     shows "deleted user" with the id; the stored copy is never shown;
//   - a row with no user id (a SCIM client's label, a system task): the
//     stored actor label: actor_label (shared 0336, ADR-0058 E11.1b), or for
//     a row written before it the label the old writers put in user_email.
//
// The join is on the primary key, so it adds at most one row per event and
// the page can never disagree with its count.
//
// A database built without the account table (test fixtures that build only
// centry.audit_events) still answers: the probe below finds the table absent
// before any statement names it, and a user's email then reads as absent,
// never as the stored copy. A probe and not a caught 42P01: PostgreSQL
// resolves FROM names while parsing, so a guard inside the statement cannot
// help (internal/infra/db/repos/analytics.go, userIdentities, says more).

import (
	"context"
	"fmt"
	"strings"
)

// auditUserTable is the account table a row's user id names.
const auditUserTable = `public.auth_core__user`

// auditIdentity is how one read finds the email of a row: the JOIN of the
// account table as `u` (empty when the table does not exist) and the SQL
// expression of the row's email over `e` and `u`.
type auditIdentity struct {
	join  string
	email string
}

// Both expressions keep a stored value only for a row with no user id: the
// stored column there is an actor label, not a person's address.
// actor_label first: rows from shared 0336 on write no user_email.
const (
	// auditNamesPerson is true for a row that names a person: by GUID, or by the
	// number a sealed row of before the GUIDs still holds. Such an old row has no
	// account to join, so its person has no email and its label is not shown as
	// one.
	auditNamesPerson = `(e.user_guid IS NOT NULL OR e.user_id IS NOT NULL)`
	auditActorLabel  = `coalesce(e.actor_label, e.user_email)`
	auditEmailJoined = `CASE WHEN NOT ` + auditNamesPerson + ` THEN ` + auditActorLabel + ` ELSE u.email END`
	auditEmailAlone  = `CASE WHEN NOT ` + auditNamesPerson + ` THEN ` + auditActorLabel + ` END`
)

// auditIdentityFor is the identity source with or without the account table.
func auditIdentityFor(userTablePresent bool) auditIdentity {
	if !userTablePresent {
		return auditIdentity{email: auditEmailAlone}
	}
	return auditIdentity{
		join:  ` LEFT JOIN ` + auditUserTable + ` AS u ON u.id = e.user_guid`,
		email: auditEmailJoined,
	}
}

// source is the FROM clause of a span-level statement: the audit table as
// `e`, joined to the account table only when the statement needs the email
// (a search, or a sort on it). A count or a heatmap with no search never
// pays for the join.
func (i auditIdentity) source(needsEmail bool) string {
	if needsEmail {
		return auditTable + ` AS e` + i.join
	}
	return auditTable + ` AS e`
}

// resolveAuditIdentity probes for the account table. A present table is
// remembered for the handler's life (it does not go away); an absent one is
// probed again, so a table created later is used. A failed probe is a
// failure, not an absent table: answering "no table" for a dropped
// connection would show every person as deleted with nothing reporting it.
func (h *Handler) resolveAuditIdentity(ctx context.Context) (auditIdentity, error) {
	if h.auditAccountsPresent.Load() {
		return auditIdentityFor(true), nil
	}
	var present bool
	if err := h.pool.QueryRow(ctx,
		`SELECT to_regclass($1) IS NOT NULL`, auditUserTable).Scan(&present); err != nil {
		return auditIdentity{}, fmt.Errorf("probe the account table: %w", err)
	}
	if present {
		h.auditAccountsPresent.Store(true)
	}
	return auditIdentityFor(present), nil
}

// escapeLikePattern escapes the LIKE wildcards in a search term, so `%`, `_`
// and `\` match themselves (PostgreSQL's default LIKE escape is `\`). Copied
// from internal/api/v2/supportassistant.
func escapeLikePattern(term string) string {
	replaced := strings.ReplaceAll(term, `\`, `\\`)
	replaced = strings.ReplaceAll(replaced, "%", `\%`)
	return strings.ReplaceAll(replaced, "_", `\_`)
}
