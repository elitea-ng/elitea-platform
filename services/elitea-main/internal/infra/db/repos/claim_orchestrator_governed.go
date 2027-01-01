package repos

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
)

// claimMayCarryInput reports whether a claim of an agent run in this state can
// hand the run's input to the worker. Every other claim only settles what a
// former worker left, which needs no knowledge of the input.
func claimMayCarryInput(state executiondomain.JobState, invocationState string, recovery bool) bool {
	switch state {
	case executiondomain.JobPending, executiondomain.JobDispatched, executiondomain.JobClaimed:
		return true
	case executiondomain.JobRunning:
		return recovery || invocationState == "PREPARING"
	default:
		return false
	}
}

// hasGovernedOrchestratorInput reads the frozen input of an agent run and
// reports whether only a worker with runtime.orchestrator_governed.v1 can read
// it. It runs for a worker without that opt-in only.
func hasGovernedOrchestratorInput(ctx context.Context, tx sqlExecutor, executionID string, generation uint64) (bool, error) {
	var encoded []byte
	err := tx.QueryRow(ctx, `SELECT entry.content_bytes
FROM elitea_runtime.agent_execution_jobs AS run
JOIN elitea_runtime.input_bundle_entries AS entry
  ON entry.input_bundle_id = run.input_bundle_id AND entry.entry_id = run.request_entry_id
WHERE run.execution_id = $1 AND run.generation = $2 AND entry.semantic_role = $3`,
		executionID, int64(generation), executiondomain.AgentExecutionRequestRole).Scan(&encoded)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("load the orchestrator input of a run: %w", err)
	}
	var input runtimev1.AgentExecutionInputV1
	if err := proto.Unmarshal(encoded, &input); err != nil {
		return false, fmt.Errorf("decode the orchestrator input of a run: %w", err)
	}
	return agentexecutionapp.NeedsGovernedOrchestrator(input.GetOrchestratorConfig()), nil
}
