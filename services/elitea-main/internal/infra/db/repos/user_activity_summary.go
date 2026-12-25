package repos

// The per-day model-call summary of ONE person across every project
// (ADR-0058 E10.4b, issue 2707): the "Activity summary" strip of the admin
// User activity drawer.
//
// # One table, one statement
//
// Both figures come from gateway.llm_request_logs, in one statement:
//
//   - model calls: the completed inference calls the person made, the row set
//     and UTC day bucketing of dailyActivity;
//   - runs that called a model: the distinct execution ids among those calls.
//     A run that made no model call is not counted. No index serves "runs of
//     one person by time" on run_step_heads, execution_jobs or the
//     conversations, and this read adds none, so the run figure is read from
//     the same rows as the call figure rather than from a table it would have
//     to scan whole.
//
// # Cost
//
// The log has no index on user_id, and this read adds none (an index build on
// that table is a tested hazard, see execution_trigger_origin's integration
// test). The statement is an index range scan of idx_llm_request_logs_time
// over the window, filtered by the person, so the caller bounds the window
// (UserActivitySummaryMaxWindow).
//
// # People, not unattended runs
//
// humanCallFilter drops the calls of runs no person started (schedule,
// webhook and index triggers, and idle compaction): an unattended run
// executes as the person who configured it, and its calls would otherwise be
// reported as theirs.

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/analytics"
)

// UserActivitySummaryMaxWindow is the widest window the summary reads: the
// gateway keeps 92 days of request log (requestLogRetentionSQL), so a wider
// window could only add days that read as empty.
const UserActivitySummaryMaxWindow = 90 * 24 * time.Hour

// UserActivityDay is one UTC day of one person's model calls.
type UserActivityDay struct {
	// Date is the UTC day, YYYY-MM-DD.
	Date string
	// ModelCalls counts the completed inference calls the person made.
	ModelCalls int64
	// RunsWithModelCalls counts the distinct runs those calls were made for.
	RunsWithModelCalls int64
}

// userActivitySummarySQL is the one statement of the read; human is
// humanCallFilter's fragment.
func userActivitySummarySQL(human string) string {
	return `
SELECT to_char(date_trunc('day', l.occurred_at AT TIME ZONE 'UTC'), 'YYYY-MM-DD'),
       count(*)::bigint,
       count(DISTINCT l.execution_id)::bigint
FROM gateway.llm_request_logs AS l
WHERE l.user_id = $1
  AND l.occurred_at >= $2
  AND l.occurred_at < $3` + completedCallOnLog + human + `
GROUP BY 1
ORDER BY 1`
}

// ReadUserActivitySummary answers one entry per UTC day in [from, to) on which
// userID made a completed model call, in day order. A person with no calls
// gets an empty list.
func ReadUserActivitySummary(ctx context.Context, pool *pgxpool.Pool, userID objectids.UserID, from, to time.Time) ([]UserActivityDay, error) {
	ctx, cancel := context.WithTimeout(ctx, analyticsReadTimeout)
	defer cancel()

	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("user activity summary: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Asked before the statement names trigger_origin: a missing column fails
	// at parse time and would abort the snapshot.
	origins, err := readOriginSources(ctx, tx)
	if err != nil {
		return nil, err
	}

	rows, err := tx.Query(ctx, userActivitySummarySQL(humanCallFilter(origins)), userID, from, to)
	if err != nil {
		return nil, userActivitySummaryError(err)
	}
	defer rows.Close()

	days := make([]UserActivityDay, 0)
	for rows.Next() {
		var day UserActivityDay
		if err := rows.Scan(&day.Date, &day.ModelCalls, &day.RunsWithModelCalls); err != nil {
			return nil, fmt.Errorf("user activity summary scan: %w", err)
		}
		days = append(days, day)
	}
	if err := rows.Err(); err != nil {
		return nil, userActivitySummaryError(err)
	}
	return days, nil
}

// userActivitySummaryError names an absent request log (pgx reports it from
// Query or, deferred, from rows.Err) and wraps anything else.
func userActivitySummaryError(err error) error {
	if missingRelation(err) {
		return analytics.NoSourceError("user activity summary",
			"gateway.llm_request_logs is absent — shared migration 0099 has not run on this database")
	}
	return fmt.Errorf("user activity summary: %w", err)
}
