package securitysignal

// The reviewer id of a signal review (ADR-0058 decision 7): a reviewer is
// an administrator acting in a role, so a review row keeps the reviewer's
// user id while the account exists. User deletion (E0.7d1) replaces it with
// the reviewer's surrogate by calling ReplaceReviewerWithSurrogate before it
// deletes the mapping row.
//
// The reviews table (elitea_runtime.security_signal_reviews) comes with
// E5.5a; it must have a reviewer_user_id and a reviewer_surrogate column and
// can use ReviewerColumns as its ReviewerTable.

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// ReviewerTable is a table that names reviewers by user id.
type ReviewerTable interface {
	// ReplaceReviewer sets the surrogate in place of userID on every row
	// that names userID as its reviewer, and returns how many rows changed.
	ReplaceReviewer(ctx context.Context, tx pgx.Tx, userID objectids.UserID, surrogate string) (int64, error)
}

// ReviewerColumns is a ReviewerTable over one table with a reviewer user id
// column and a reviewer surrogate column. The replacement clears the user
// id and sets the surrogate in one UPDATE.
type ReviewerColumns struct {
	Schema, Table, UserIDColumn, SurrogateColumn string
}

// ReplaceReviewer implements ReviewerTable.
func (c ReviewerColumns) ReplaceReviewer(ctx context.Context, tx pgx.Tx, userID objectids.UserID, surrogate string) (int64, error) {
	if c.Schema == "" || c.Table == "" || c.UserIDColumn == "" || c.SurrogateColumn == "" {
		return 0, errors.New("reviewer table: schema, table and both columns are required")
	}
	userCol := pgx.Identifier{c.UserIDColumn}.Sanitize()
	sql := fmt.Sprintf(`UPDATE %s SET %s = NULL, %s = $2::text::uuid WHERE %s = $1`,
		pgx.Identifier{c.Schema, c.Table}.Sanitize(), userCol,
		pgx.Identifier{c.SurrogateColumn}.Sanitize(), userCol)
	tag, err := tx.Exec(ctx, sql, userID, surrogate)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// ReplaceReviewerWithSurrogate replaces userID by the user's surrogate on
// every review row of table, inside the caller's transaction, creating the
// mapping row when the user has none. An erasure-pending mapping is used as
// it is: its rows are the ones a hold keeps. Other users' rows are not
// touched.
func ReplaceReviewerWithSurrogate(ctx context.Context, tx pgx.Tx, userID objectids.UserID, table ReviewerTable) (int64, error) {
	if table == nil {
		return 0, errors.New("reviewer table is required")
	}
	surrogate, _, err := subjectFor(ctx, tx, userID)
	if err != nil {
		return 0, err
	}
	n, err := table.ReplaceReviewer(ctx, tx, userID, surrogate)
	if err != nil {
		return 0, fmt.Errorf("%w: replace reviewer: %w", ErrSubjectFailed, err)
	}
	return n, nil
}
