package adminaccess

// The user-level active-elevation check (ADR-0064 decision 4, "Break-glass").
//
// A person who holds an active elevation (started, not ended, not expired), in
// ANY session of theirs, is refused every admin MCP call, authorize, token and
// refresh request and plan apply. The query was an inline subquery of
// AnswerElevationRequest (an approver under an elevation answers nothing);
// it is this function now, and every path that needs the answer calls it, so
// the paths cannot disagree about what "elevated" means.

import (
	"context"
	"fmt"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/jackc/pgx/v5"
)

// activeElevationQuery selects a row when the person $1 holds an elevation at
// the instant $2: started, not ended, not expired. It is the subquery of
// ActiveElevation and of AnswerElevationRequest, one text.
const activeElevationQuery = `
        SELECT 1 FROM elitea_auth.admin_elevations
        WHERE user_id = $1 AND started_at IS NOT NULL AND ended_at IS NULL AND expires_at > $2`

// RowQuerier is what ActiveElevation reads from: a pool, a connection or a
// transaction.
type RowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// ActiveElevation answers whether the person holds an active elevation at
// `at`, in any session. The caller refuses on true, and on an error: the
// closed failure.
func ActiveElevation(ctx context.Context, q RowQuerier, userID objectids.UserID, at time.Time) (bool, error) {
	var elevated bool
	if err := q.QueryRow(ctx, `SELECT EXISTS (`+activeElevationQuery+`)`, userID, at).Scan(&elevated); err != nil {
		return false, fmt.Errorf("read the active elevation of a person: %w", err)
	}
	return elevated, nil
}
