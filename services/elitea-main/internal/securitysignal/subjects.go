package securitysignal

// Subject surrogates (ADR-0058 decision 7, story E0.3).
//
// The ledger and its chain never hold a user id. Each user a signal names
// gets a random surrogate in elitea_runtime.security_signal_subjects
// (migration 0295): 128 random bits written as a uuid, not derived from the
// user id. That row is the only link between the person and their signals.
// Erasure deletes it (Delete): the surrogate then resolves to nobody, in
// every mode, and the chain still verifies because it never covered the
// user id.
//
// A row marked erasure_pending belongs to a deleted user under an active
// legal hold of kind 'user' (E0.7d1). It serves the hold and nothing else
// (ADR-0058 "Legal hold on a surrogate subject"): UserFor does not resolve
// it, SurrogateFor refuses it, and Append refuses a new signal that names it
// with ErrSubjectErasurePending. What to do with such a signal is ingest's
// policy (E0.4a, ingest.go): it is stored with the person withheld.

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// ErrSubjectNotFound reports a surrogate that resolves to nobody: never
// issued, erased, or erasure-pending.
var ErrSubjectNotFound = errors.New("security signal subject not found")

// ErrSubjectErasurePending reports a user, or a surrogate, whose mapping is
// kept only for a legal hold after the user was deleted. No new signal may
// name it. Ingest decides what to do with such a signal; it must not drop it
// silently.
var ErrSubjectErasurePending = errors.New("security signal subject is pending erasure")

// ErrInvalidUserID refuses a user id that is not positive.
var ErrInvalidUserID = errors.New("security signal subject user id is invalid")

// ErrSubjectFailed wraps every database failure of the subject service.
var ErrSubjectFailed = errors.New("security signal subject lookup failed")

// queryRower is a transaction or a pool.
type queryRower interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

const selectSubjectByUserSQL = `
SELECT surrogate::text, erasure_pending FROM elitea_runtime.security_signal_subjects
 WHERE user_id = $1`

// insertSubjectSQL inserts or skips: a conflict on the user id (another
// writer got there first) or, with odds of 2^-128, on the surrogate.
const insertSubjectSQL = `
INSERT INTO elitea_runtime.security_signal_subjects (user_id, surrogate)
VALUES ($1, $2::text::uuid)
ON CONFLICT DO NOTHING
RETURNING surrogate::text`

const selectUserBySurrogateSQL = `
SELECT user_id FROM elitea_runtime.security_signal_subjects
 WHERE surrogate = $1::text::uuid AND NOT erasure_pending`

// lockSubjectUserSQL serialises the creation and the deletion of one user's
// mapping row for the rest of the transaction, so an erasure cannot miss a
// row that a concurrent first use has inserted but not yet committed. It
// runs as its own statement, so the statement that follows takes a new
// snapshot (READ COMMITTED) and sees what the lock holder committed.
const lockSubjectUserSQL = `
SELECT pg_advisory_xact_lock(hashtextextended('elitea.security_signal_subject:' || $1::uuid::text, 0))`

// clearSubjectClientKeysSQL nulls the clear client key side column of every
// ledger row whose actor or target is the surrogate (an address is personal
// data, ADR-0058 decision 7). It updates the side column only, which the
// append-only trigger admits; the chained keyed digest stays, so the chain
// still verifies. It finds the rows through the hold key columns of shared
// 0308 (actor_surrogate, target_surrogate: the person surrogates of the
// chained form, checked by the verifier, filled by a trigger for every
// insert and backfilled for older rows), which are indexed, so the cost is
// the person's rows and not a scan of the ledger. A chain.epoch_link row
// (EpochLinkType) names no person and holds no client key; it is left out
// explicitly.
const clearSubjectClientKeysSQL = `
UPDATE elitea_runtime.security_signals
   SET client_key = NULL
 WHERE client_key IS NOT NULL
   AND signal_type <> 'chain.epoch_link'
   AND (actor_surrogate = $1::text::uuid OR target_surrogate = $1::text::uuid)`

const deleteSubjectSQL = `
DELETE FROM elitea_runtime.security_signal_subjects WHERE user_id = $1`

// newSurrogate is 128 random bits in the uuid text form. It carries no
// version bits: every bit is random.
func newSurrogate() (string, error) {
	var u uuid.UUID
	if _, err := rand.Read(u[:]); err != nil {
		return "", err
	}
	return u.String(), nil
}

// subjectFor is the get-or-create of the mapping row, erasure-pending rows
// included. It is safe under concurrent callers in READ COMMITTED (the
// default): a first use takes the user's advisory lock, which Delete takes
// too, and then inserts or skips on the user id's primary key; a loser waits
// for the winner's commit, and the read that follows (a new statement, so a
// new snapshot) sees the winner's row. Under REPEATABLE READ or SERIALIZABLE
// the transaction's snapshot cannot see a row another transaction created
// meanwhile, so a concurrent first use fails with ErrSubjectFailed instead
// of returning that row.
func subjectFor(ctx context.Context, tx pgx.Tx, userID objectids.UserID) (string, bool, error) {
	if tx == nil {
		return "", false, ErrNoTransaction
	}
	if !userID.Valid() {
		return "", false, ErrInvalidUserID
	}
	for range 3 {
		var (
			surrogate string
			pending   bool
		)
		err := tx.QueryRow(ctx, selectSubjectByUserSQL, userID).Scan(&surrogate, &pending)
		if err == nil {
			return surrogate, pending, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return "", false, fmt.Errorf("%w: read: %w", ErrSubjectFailed, err)
		}
		if _, err := tx.Exec(ctx, lockSubjectUserSQL, userID); err != nil {
			return "", false, fmt.Errorf("%w: lock: %w", ErrSubjectFailed, err)
		}
		candidate, err := newSurrogate()
		if err != nil {
			return "", false, fmt.Errorf("%w: random surrogate: %w", ErrSubjectFailed, err)
		}
		err = tx.QueryRow(ctx, insertSubjectSQL, userID, candidate).Scan(&surrogate)
		if err == nil {
			return surrogate, false, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return "", false, fmt.Errorf("%w: insert: %w", ErrSubjectFailed, err)
		}
		// Skipped: another writer inserted this user, or the surrogate
		// collided. Read again.
	}
	return "", false, fmt.Errorf("%w: no mapping after three attempts (the transaction must be READ COMMITTED)", ErrSubjectFailed)
}

// SurrogateFor returns the user's surrogate, creating the mapping row on
// first use, inside the caller's transaction. The same user always gets the
// same surrogate, also under concurrent callers; two users never share one.
// ErrSubjectErasurePending: the user was deleted and the row is kept only
// for a legal hold. The transaction must be READ COMMITTED (see subjectFor).
func SurrogateFor(ctx context.Context, tx pgx.Tx, userID objectids.UserID) (string, error) {
	surrogate, pending, err := subjectFor(ctx, tx, userID)
	if err != nil {
		return "", err
	}
	if pending {
		return "", ErrSubjectErasurePending
	}
	return surrogate, nil
}

// UserFor resolves a surrogate to its user id, for the identified export
// and the console. ErrSubjectNotFound for a value that is not an issued
// surrogate, for an erased subject and for an erasure-pending one. It is
// Resolve with PurposeExport; the console's hold-scoped resolution is
// Resolve with ConsoleForHold (resolve.go).
func UserFor(ctx context.Context, db queryRower, surrogate string) (objectids.UserID, error) {
	if !surrogateForm(surrogate) {
		return objectids.UserID{}, ErrSubjectNotFound
	}
	var userID objectids.UserID
	err := db.QueryRow(ctx, selectUserBySurrogateSQL, surrogate).Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return objectids.UserID{}, ErrSubjectNotFound
	}
	if err != nil {
		return objectids.UserID{}, fmt.Errorf("%w: resolve: %w", ErrSubjectFailed, err)
	}
	return userID, nil
}

// selectSubjectSurrogateSQL reads the surrogate of a user, erasure-pending
// or not.
const selectSubjectSurrogateSQL = `
SELECT surrogate::text FROM elitea_runtime.security_signal_subjects WHERE user_id = $1`

// Delete removes the user's mapping row: the erasure of the user's
// signals. Before it, it nulls the clear client key of every ledger row
// that names the user's surrogate as actor or target. Signals written earlier keep their surrogate and still verify;
// it resolves to nobody. Deleting a user with no row is not an error.
// It takes the user's advisory lock first, so a first use of the user that
// is in flight in another transaction commits before the delete reads, and
// its row is deleted too. A use that starts after the delete creates a new,
// unrelated surrogate: the deletion path (E0.7d1) deletes the user in the
// same transaction so that no new signal resolves the user afterwards.
func Delete(ctx context.Context, tx pgx.Tx, userID objectids.UserID) error {
	if tx == nil {
		return ErrNoTransaction
	}
	if !userID.Valid() {
		return ErrInvalidUserID
	}
	if _, err := tx.Exec(ctx, lockSubjectUserSQL, userID); err != nil {
		return fmt.Errorf("%w: lock: %w", ErrSubjectFailed, err)
	}
	// The person's clear client keys go first, in the same transaction, while
	// the mapping still names the surrogate (owner decision of 2026-12-04:
	// the deletion path of E0.7d1, #2334, must keep this step).
	var surrogate string
	switch err := tx.QueryRow(ctx, selectSubjectSurrogateSQL, userID).Scan(&surrogate); {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return fmt.Errorf("%w: read: %w", ErrSubjectFailed, err)
	default:
		if _, err := tx.Exec(ctx, clearSubjectClientKeysSQL, surrogate); err != nil {
			return fmt.Errorf("%w: clear client keys: %w", ErrSubjectFailed, err)
		}
	}
	if _, err := tx.Exec(ctx, deleteSubjectSQL, userID); err != nil {
		return fmt.Errorf("%w: delete: %w", ErrSubjectFailed, err)
	}
	return nil
}

// surrogateForm is the text form of an issued surrogate: a uuid in its
// canonical lower-case hyphenated form. It refuses an email by shape. A user id
// has the same shape, so only the check of Append (the table issued the value)
// tells a surrogate from a user id.
func surrogateForm(value string) bool {
	u, err := uuid.Parse(value)
	return err == nil && u.String() == value
}
