package repos

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runcaps"
)

// RunWallCapRepository cancels an agent run past the whole-run wall cap
// (ADR-0041 decision 3, run_caps.max_wall_seconds; #1496, #1498).
//
// The cancel is the same durable primitive as every other stop
// (execution_suspensions.go): desired_state CANCELLED, which the worker
// observes on the lease renewal that triggered it, and settlement writes
// the terminal state. It also records cancel_reason cap_reached (shared
// 0201), which the projection turns into the typed CAP_REACHED outcome.
//
// The clock is the run's ORIGINAL start: run_started_at, which a
// continuation copies from the execution it continues, else admitted_at.
// Both are database clock values, and so is the comparison.
type RunWallCapRepository struct {
	pool *pgxpool.Pool
}

// NewRunWallCapRepository builds the repository.
func NewRunWallCapRepository(pool *pgxpool.Pool) (*RunWallCapRepository, error) {
	if pool == nil {
		return nil, errors.New("run wall cap database is required")
	}
	return &RunWallCapRepository{pool: pool}, nil
}

// CapReasonWallCap is execution_jobs.cancel_reason for the wall cap.
const CapReasonWallCap = "cap_reached"

// wallCapPastLimitSQL selects one running agent generation whose run
// started at least $3 milliseconds ago, twice that for a run that consumed
// a max_wall_seconds override grant (run_caps.override, shared 0212). A run
// another stop already cancelled keeps that stop: desired_state must still
// be RUNNING.
const wallCapPastLimitSQL = `
WHERE j.execution_id = $1
  AND j.generation = $2
  AND j.desired_state = 'RUNNING'
  AND j.capability_id IN ('agent.execute.application.v1', 'agent.execute.adhoc.v1')
  AND j.state IN ('PENDING', 'DISPATCHED', 'CLAIMED', 'RUNNING', 'SETTLING')
  AND COALESCE(j.run_started_at, j.admitted_at)
      <= clock_timestamp() - ($3::bigint
          * CASE WHEN j.run_caps->>'override' = 'max_wall_seconds' THEN 2 ELSE 1 END
          * interval '1 millisecond')`

// enforceWallCapSQL cancels that generation.
const enforceWallCapSQL = `
UPDATE elitea_runtime.execution_jobs AS j
SET desired_state = 'CANCELLED', cancel_reason = 'cap_reached', cancel_cap = 'max_wall_seconds'
` + wallCapPastLimitSQL + `
RETURNING COALESCE(j.resource_project_id, '00000000-0000-0000-0000-000000000000'::uuid)`

// wallCapDueSQL is the lease renewal's cheap check: one autocommit read
// with the cancel's own predicate, so a run inside its cap (the common
// case) costs one round trip and no transaction. Only a run past it opens
// the transaction that cancels it and writes its signal.
const wallCapDueSQL = `
SELECT EXISTS (SELECT 1 FROM elitea_runtime.execution_jobs AS j
` + wallCapPastLimitSQL + `)`

// EnforceWallCap cancels the run when it is past limit and reports whether
// this call cancelled it. A limit of 0 or less is off. The cancel and its
// resource.cap_reached signal (ADR-0058 E3.7a, the safety signal hook)
// commit together; a second call finds the run cancelled and adds nothing.
func (r *RunWallCapRepository) EnforceWallCap(
	ctx context.Context, executionID string, generation uint64, limit time.Duration,
) (bool, error) {
	if limit <= 0 {
		return false, nil
	}
	if executionID == "" || generation == 0 {
		return false, errors.New("run wall cap: execution identity is required")
	}
	var due bool
	if err := r.pool.QueryRow(ctx, wallCapDueSQL, executionID, int64(generation), limit.Milliseconds()).Scan(&due); err != nil {
		return false, fmt.Errorf("enforce the run wall cap: check: %w", err)
	}
	if !due {
		return false, nil
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("enforce the run wall cap: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var projectID objectids.ProjectID
	err = tx.QueryRow(ctx, enforceWallCapSQL, executionID, int64(generation), limit.Milliseconds()).Scan(&projectID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("enforce the run wall cap: %w", err)
	}
	safety.RunCapStopHook(ctx, tx, safety.CapStop{
		Source: safety.CapStopWallCap, ProjectID: projectID, ExecutionID: executionID,
		Generation: generation, Cap: runcaps.MaxWallSeconds,
	})
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("enforce the run wall cap: commit: %w", err)
	}
	return true, nil
}
