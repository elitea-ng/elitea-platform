package repos

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// RunOriginReader answers how a run started, from the stored execution (shared
// 0140): the record Main wrote when it admitted the run. Nothing a sender
// controls is read.
type RunOriginReader struct {
	pool *pgxpool.Pool
}

// NewRunOriginReader reads through pool.
func NewRunOriginReader(pool *pgxpool.Pool) (*RunOriginReader, error) {
	if pool == nil {
		return nil, errors.New("run origin database is required")
	}
	return &RunOriginReader{pool: pool}, nil
}

// WebhookRun reports whether the execution, or the root execution of its run,
// was started by an inbound webhook. An execution with no job row is not.
func (r *RunOriginReader) WebhookRun(ctx context.Context, executionID, rootExecutionID string) (bool, error) {
	ids := []string{executionID}
	if rootExecutionID != "" && rootExecutionID != executionID {
		ids = append(ids, rootExecutionID)
	}
	var webhook bool
	err := r.pool.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM elitea_runtime.execution_jobs
                WHERE execution_id = ANY($1::text[]) AND trigger_origin = 'webhook')`, ids).Scan(&webhook)
	if err != nil {
		return false, fmt.Errorf("read the run's trigger origin: %w", err)
	}
	return webhook, nil
}
