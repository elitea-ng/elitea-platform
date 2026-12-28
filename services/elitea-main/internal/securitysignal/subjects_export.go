package securitysignal

// The surrogate of a person named by an exported audit record (ADR-0058
// decision 7, story E0.9a, issue 2336): a pseudonymous sink names a person
// by HMAC(per-sink key, surrogate) on every source, so the export path needs
// the surrogate of a user id it reads from the security audit, the admin
// audit or a run step record.

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// accountTableSQL reads whether the database has the account table (test
// templates built from a part of the corpus may not); accountExistsSQL
// whether the account still exists.
const (
	accountTableSQL  = `SELECT to_regclass('public.auth_core__user') IS NOT NULL`
	accountExistsSQL = `SELECT EXISTS (SELECT 1 FROM public.auth_core__user WHERE id = $1)`
)

// SurrogateForExport returns the surrogate of a user an exported record
// names, creating the mapping row on first use (as SurrogateFor does) only
// while the account exists. An account that was deleted gets no new mapping
// row: an export of the deleted person's older records must not undo the
// erasure of their signals (Delete). ErrSubjectNotFound: the account is gone
// and has no mapping row, or the database has no account table.
// ErrSubjectErasurePending: the row is kept only for a legal hold. The
// existence check runs under the user's advisory lock, which the erasure
// takes too, so an account delete in flight is either seen or waited for.
// The transaction must be READ COMMITTED (see subjectFor).
func SurrogateForExport(ctx context.Context, tx pgx.Tx, userID objectids.UserID) (string, error) {
	if tx == nil {
		return "", ErrNoTransaction
	}
	if !userID.Valid() {
		return "", ErrInvalidUserID
	}
	var (
		surrogate string
		pending   bool
	)
	err := tx.QueryRow(ctx, selectSubjectByUserSQL, userID).Scan(&surrogate, &pending)
	switch {
	case err == nil && pending:
		return "", ErrSubjectErasurePending
	case err == nil:
		return surrogate, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return "", fmt.Errorf("%w: read: %w", ErrSubjectFailed, err)
	}
	if _, err := tx.Exec(ctx, lockSubjectUserSQL, userID); err != nil {
		return "", fmt.Errorf("%w: lock: %w", ErrSubjectFailed, err)
	}
	// The table test is its own statement: naming a missing table would
	// abort the caller's transaction.
	var exists bool
	if err := tx.QueryRow(ctx, accountTableSQL).Scan(&exists); err != nil {
		return "", fmt.Errorf("%w: account table: %w", ErrSubjectFailed, err)
	}
	if exists {
		if err := tx.QueryRow(ctx, accountExistsSQL, userID).Scan(&exists); err != nil {
			return "", fmt.Errorf("%w: account: %w", ErrSubjectFailed, err)
		}
	}
	if !exists {
		return "", ErrSubjectNotFound
	}
	return SurrogateFor(ctx, tx, userID)
}

// ExistingSurrogate returns the surrogate of a user that already has a
// mapping row, and never creates one: a re-drive of a stored export
// envelope (E4.16) finds the surrogate the first send used, and an erased
// person stays erased. ErrSubjectNotFound: no mapping row, or the row is
// kept only for a legal hold.
func ExistingSurrogate(ctx context.Context, db queryRower, userID objectids.UserID) (string, error) {
	if !userID.Valid() {
		return "", ErrSubjectNotFound
	}
	var (
		surrogate string
		pending   bool
	)
	err := db.QueryRow(ctx, selectSubjectByUserSQL, userID).Scan(&surrogate, &pending)
	switch {
	case errors.Is(err, pgx.ErrNoRows), err == nil && pending:
		return "", ErrSubjectNotFound
	case err != nil:
		return "", fmt.Errorf("%w: read: %w", ErrSubjectFailed, err)
	}
	return surrogate, nil
}
