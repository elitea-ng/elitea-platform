package audit

// A deleted person's email leaves centry.audit_events (ADR-0058 section 7,
// story E11.1c, issue 2710; shared migration 0345).
//
// Rows chained in forms v1 and v2 hash user_email, and every form hashes
// entity_name, so blanking them would break the chain. Shared 0345 gives
// them a recorded exception: centry.audit_events_erase_person nulls the
// email under a transaction-local setting the append-only trigger admits,
// and the trigger writes an erasure record per chained row whose hashed
// content changed, with the hash of the row's content after the erasure.
// VerifyChain checks the link of such a row and that residual hash, and
// counts it in ChainReport.Erased.
//
// A `user` legal hold wins over the erasure: the person is recorded as
// pending and their rows keep the email until the last hold that names them
// is released; the release calls FinishErasure in its own transaction.

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// ErasureDB is the part of a pgx.Tx the erasure runs through.
type ErasureDB interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// PersonErasure is what ErasePerson did for one person.
type PersonErasure struct {
	// Rows counts the audit rows whose email was removed.
	Rows int64
	// Deferred is true when an active `user` legal hold names the person:
	// nothing was changed and the erasure runs when the hold is released.
	Deferred bool
}

// erasureInstalledSQL: shared 0345 has run. A fixture built from part of
// the migration history has no erasure path and erases nothing.
const erasureInstalledSQL = `
SELECT to_regprocedure('centry.audit_events_erase_person(uuid,text)') IS NOT NULL`

// ErasePerson removes the email of the person userID (whose account email
// was email) from every audit row that holds it, in tx. Call it in the
// account delete's transaction, AFTER the account row is deleted: the
// database refuses the erasure of an account that still exists (shared 0389,
// issue 3579), so read the email before the delete. An empty email erases
// the person's own rows and the rows that target them.
func ErasePerson(ctx context.Context, tx ErasureDB, userID objectids.UserID, email string) (PersonErasure, error) {
	var out PersonErasure
	if tx == nil {
		return out, errors.New("audit erasure needs a transaction")
	}
	if !userID.Valid() {
		return out, nil
	}
	var installed bool
	if err := tx.QueryRow(ctx, erasureInstalledSQL).Scan(&installed); err != nil {
		return out, fmt.Errorf("audit erasure: check the erasure path: %w", err)
	}
	if !installed {
		return out, nil
	}
	var emailArg *string
	if email != "" {
		emailArg = &email
	}
	if err := tx.QueryRow(ctx, `SELECT erased, deferred FROM centry.audit_events_erase_person($1::uuid, $2)`,
		userID.String(), emailArg).Scan(&out.Rows, &out.Deferred); err != nil {
		return out, fmt.Errorf("audit erasure: erase the person's rows: %w", err)
	}
	return out, nil
}

// Person names one account to erase: its id and the email it had (empty
// for none).
type Person struct {
	UserID objectids.UserID
	Email  string
}

// PeopleErasure is what ErasePeople did.
type PeopleErasure struct {
	// Rows counts the audit rows whose email was removed.
	Rows int64
	// Deferred lists the people an active `user` legal hold names: nothing
	// was changed for them and the erasure runs when the hold is released.
	Deferred []objectids.UserID
}

// erasePeopleInstalledSQL: shared 0345 with the batch form.
const erasePeopleInstalledSQL = `
SELECT to_regprocedure('centry.audit_events_erase_people(uuid[],text[])') IS NOT NULL`

// ErasePeople is ErasePerson for several people in one scan of the audit
// table (the admin bulk delete): one statement whatever the number of
// people, with the erasure path checked once.
func ErasePeople(ctx context.Context, tx ErasureDB, people []Person) (PeopleErasure, error) {
	var out PeopleErasure
	if tx == nil {
		return out, errors.New("audit erasure needs a transaction")
	}
	ids := make([]string, 0, len(people))
	emails := make([]*string, 0, len(people))
	for _, person := range people {
		if !person.UserID.Valid() {
			continue
		}
		ids = append(ids, person.UserID.String())
		if person.Email == "" {
			emails = append(emails, nil)
		} else {
			email := person.Email
			emails = append(emails, &email)
		}
	}
	if len(ids) == 0 {
		return out, nil
	}
	var installed bool
	if err := tx.QueryRow(ctx, erasePeopleInstalledSQL).Scan(&installed); err != nil {
		return out, fmt.Errorf("audit erasure: check the erasure path: %w", err)
	}
	if !installed {
		return out, nil
	}
	var deferred []string
	if err := tx.QueryRow(ctx, `SELECT erased, deferred::text[] FROM centry.audit_events_erase_people($1::uuid[], $2::text[])`,
		ids, emails).Scan(&out.Rows, &deferred); err != nil {
		return out, fmt.Errorf("audit erasure: erase the people's rows: %w", err)
	}
	for _, text := range deferred {
		id, err := objectids.ParseUserID(text)
		if err != nil {
			return out, fmt.Errorf("audit erasure: the database named a person that is not a GUID: %w", err)
		}
		out.Deferred = append(out.Deferred, id)
	}
	return out, nil
}

// FinishErasure runs the pending erasure of userID once no active `user`
// legal hold names them. It returns the rows erased; 0 when nothing was
// pending or a hold still applies.
func FinishErasure(ctx context.Context, tx ErasureDB, userID objectids.UserID) (int64, error) {
	if tx == nil {
		return 0, errors.New("audit erasure needs a transaction")
	}
	if !userID.Valid() {
		return 0, nil
	}
	var installed bool
	if err := tx.QueryRow(ctx, `
SELECT to_regprocedure('centry.audit_events_finish_erasure(uuid)') IS NOT NULL`).Scan(&installed); err != nil {
		return 0, fmt.Errorf("audit erasure: check the erasure path: %w", err)
	}
	if !installed {
		return 0, nil
	}
	var rows int64
	if err := tx.QueryRow(ctx, `SELECT centry.audit_events_finish_erasure($1::uuid)`, userID.String()).Scan(&rows); err != nil {
		return 0, fmt.Errorf("audit erasure: finish the pending erasure: %w", err)
	}
	return rows, nil
}
