package repos

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// projectBudgetExhaustedSQL answers whether an ENFORCED project budget has no
// room left this billing month. It reads the durable tier the gateway's own
// snapshot reads (failmode snapshotSQL): gateway.project_budget (`is_unlimited`
// and `hard_limit_usd` are what the gateway enforces, not `enabled`) joined to
// the project-scope accumulator of the current UTC month. The gateway refuses
// a call when the spend has reached the limit (`accumulated >= hard limit`)
// and treats a limit that is not positive as no cap, so this does too.
//
// $1 project id, $2 the project's scope id, $3 the start of the billing month.
const projectBudgetExhaustedSQL = `
SELECT (NOT pb.is_unlimited)
       AND pb.hard_limit_usd IS NOT NULL
       AND pb.hard_limit_usd > 0
       AND COALESCE(acc.accumulated_cost, 0) >= pb.hard_limit_usd
FROM gateway.project_budget AS pb
LEFT JOIN gateway.llm_budget_accumulators AS acc
       ON acc.scope = 'project' AND acc.scope_id = $2 AND acc.period_start = $3::timestamptz
WHERE pb.project_id = $1`

// ProjectBudgetExhausted reports whether the project has an enforced monthly
// budget that is used up, so every model call of an evaluation run would be
// refused. It is what lets a run be refused at start with the budget as the
// reason (issue 4160), instead of starting, spending its time on calls the
// gateway refuses one by one, and ending "No score".
//
// The durable tier lags the gateway's live counter by the write-back, so a
// project a few calls under its limit here can still be refused by the gateway
// on a call: the per-call refusal is mapped to the same reason by the
// orchestrator. A database with no budget tables, or no row for the project,
// has no enforced budget.
func (r *EvalRunsRepo) ProjectBudgetExhausted(ctx context.Context, projectID string) (bool, error) {
	id, err := objectids.ParseProjectID(projectID)
	if err != nil || !id.Valid() {
		return false, fmt.Errorf("eval budget: bad project id %q", projectID)
	}
	var present bool
	if err := r.pool.QueryRow(ctx,
		`SELECT bool_and(to_regclass(name) IS NOT NULL)
		   FROM unnest(ARRAY['gateway.project_budget', 'gateway.llm_budget_accumulators']) AS name`).
		Scan(&present); err != nil {
		return false, fmt.Errorf("eval budget: relation probe: %w", err)
	}
	if !present {
		return false, nil
	}
	now := time.Now().UTC()
	periodStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	var exhausted bool
	err = r.pool.QueryRow(ctx, projectBudgetExhaustedSQL, id, id.String(), periodStart).Scan(&exhausted)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, fmt.Errorf("eval budget: read: %w", err)
	}
	return exhausted, nil
}
