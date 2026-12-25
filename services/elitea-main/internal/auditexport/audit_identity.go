package auditexport

// The admin_audit stream exports the email a person has NOW (ADR-0058
// E11.1a, issue #2481).
//
// centry.audit_events.user_email is a copy taken when the row was written.
// The export resolves actor.email from the account table instead, the same
// way the Audit Trail reads do (internal/api/v2/eliteacore/audit_identity.go):
//
//   - an event whose actor is a user carries that account's current email;
//   - an event whose user no longer has an account (deleted, erased) carries
//     no email, never the stored copy;
//   - an event with no user id keeps the stored actor label.
//
// So the two environment sinks receive, for a live user, the envelope they
// received before. The relay's chain fields are unchanged: they are read from
// the chain table, not recomputed here.

import (
	"context"
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// auditAccountTable is the account table an audit row's user id names.
const auditAccountTable = `public.auth_core__user`

// probeAuditAccountsSQL asks whether the account table exists. A database
// built without it (test fixtures) exports user events with no email: the
// name is passed as a string, so this statement parses either way, which a
// guard inside the email query could not (PostgreSQL resolves FROM names
// while parsing).
const probeAuditAccountsSQL = `SELECT to_regclass($1) IS NOT NULL`

// selectAuditAccountEmailsSQL reads the emails of the accounts $1 names, as
// two arrays in id order (RowQuerier reads one row).
const selectAuditAccountEmailsSQL = `
SELECT coalesce(array_agg(u.id ORDER BY u.id), '{}'),
       coalesce(array_agg(u.email ORDER BY u.id), '{}')
  FROM public.auth_core__user u
 WHERE u.id = ANY($1::uuid[]) AND u.email IS NOT NULL`

// resolveAuditActorEmails is the admin_audit stream's prepare step: it sets
// the email of every event whose actor is a user to that account's current
// email, or to none when the account no longer exists.
func resolveAuditActorEmails(ctx context.Context, db RowQuerier, events []Event) error {
	ids := auditActorUserIDs(events)
	if len(ids) == 0 {
		return nil
	}
	emails, err := auditAccountEmails(ctx, db, ids)
	if err != nil {
		return err
	}
	for i := range events {
		if actor := &events[i].Actor; actor.Type == "user" {
			actor.Email = emails[actor.ID]
		}
	}
	return nil
}

// auditActorUserIDs is the distinct user ids the batch's actors name. A person
// of a row written before the switch has no id here.
func auditActorUserIDs(events []Event) []objectids.UserID {
	seen := map[objectids.UserID]bool{}
	ids := []objectids.UserID{}
	for i := range events {
		actor := events[i].Actor
		if actor.Type != "user" {
			continue
		}
		id, ok := objectids.Param[objectids.UserID](actor.ID)
		if !ok || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	return ids
}

// auditAccountEmails maps each live account of ids (as the actor id string)
// to its email. An absent account table maps nothing.
func auditAccountEmails(ctx context.Context, db RowQuerier, ids []objectids.UserID) (map[string]string, error) {
	var present bool
	if err := db.QueryRow(ctx, probeAuditAccountsSQL, auditAccountTable).Scan(&present); err != nil {
		return nil, fmt.Errorf("probe the account table: %w", err)
	}
	emails := map[string]string{}
	if !present {
		return emails, nil
	}
	var (
		found     []objectids.UserID
		addresses []string
	)
	if err := db.QueryRow(ctx, selectAuditAccountEmailsSQL, ids).Scan(&found, &addresses); err != nil {
		return nil, fmt.Errorf("read the actors' emails: %w", err)
	}
	if len(found) != len(addresses) {
		return nil, fmt.Errorf("read the actors' emails: %d ids for %d emails", len(found), len(addresses))
	}
	for i, id := range found {
		emails[id.String()] = addresses[i]
	}
	return emails, nil
}
