package repos

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/contextsettings"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/proto"
)

// CurrentAgentContextPolicyRepository uses existing product and input storage.
// The caller resolves and authorizes the conversation before invoking this source.
type CurrentAgentContextPolicyRepository struct {
	pool          *pgxpool.Pool
	conversations *ConversationsRepo
	defaults      *UserContextDefaultsRepo
}

func NewCurrentAgentContextPolicyRepository(pool *pgxpool.Pool) *CurrentAgentContextPolicyRepository {
	return &CurrentAgentContextPolicyRepository{pool: pool, conversations: NewConversationsRepo(pool), defaults: NewUserContextDefaultsRepo(pool)}
}

func (r *CurrentAgentContextPolicyRepository) ContextStrategy(ctx context.Context, projectID objectids.ProjectID, actorID objectids.UserID, conversationID string) (contextsettings.Strategy, error) {
	strategy, _, err := r.ContextStrategyWithUserSummary(ctx, projectID, actorID, conversationID)
	return strategy, err
}

// ContextStrategyWithUserSummary resolves the conversation's context strategy
// alongside the actor's current Settings -> Memory default summarization model in
// one read pair so retired conversation summary models can fall back to the
// user's current preference before the low-tier shared default.
func (r *CurrentAgentContextPolicyRepository) ContextStrategyWithUserSummary(
	ctx context.Context, projectID objectids.ProjectID, actorID objectids.UserID, conversationID string,
) (contextsettings.Strategy, map[string]any, error) {
	if !validContextPolicyIdentity(projectID, actorID, conversationID) {
		return contextsettings.Strategy{}, nil, agentexecutionapp.ErrInvalidCurrentAgentStart
	}
	state, err := r.conversations.GetContextState(ctx, projectID.String(), conversationID)
	if err != nil {
		return contextsettings.Strategy{}, nil, err
	}
	defaults, err := r.defaults.ContextDefaults(ctx, actorID)
	if err != nil {
		return contextsettings.Strategy{}, nil, err
	}
	return contextsettings.Resolve(state.Strategy, defaults), defaults.SummaryLLMSettings(), nil
}

// DefaultSummaryLLMSettings reads only the actor's current Settings -> Memory
// summarization model default for continuation/idle-compaction revalidation.
func (r *CurrentAgentContextPolicyRepository) DefaultSummaryLLMSettings(ctx context.Context, actorID objectids.UserID) (map[string]any, error) {
	if r == nil || !actorID.Valid() {
		return nil, nil
	}
	defaults, err := r.defaults.ContextDefaults(ctx, actorID)
	if err != nil {
		return nil, err
	}
	return defaults.SummaryLLMSettings(), nil
}

const continuationContextPolicySQL = `
SELECT e.content_bytes, e.content_digest
FROM elitea_runtime.execution_jobs j
JOIN elitea_runtime.agent_execution_jobs a
  ON a.execution_id = j.execution_id AND a.generation = j.generation
 AND a.input_bundle_id = j.input_bundle_id
JOIN elitea_runtime.input_bundle_entries e
  ON e.input_bundle_id = j.input_bundle_id AND e.entry_id = a.request_entry_id
WHERE j.tenant_id = $1::uuid::text AND j.resource_project_id = $1::uuid
  AND j.projection_project_id = $1::uuid AND j.actor_id = $2::text
  AND a.client_stream_id = $3::text AND a.client_message_id = $4::text
  AND a.client_execution_generation = $5::text
  AND j.capability_id IN ('agent.execute.application.v1', 'agent.execute.adhoc.v1')
  AND e.semantic_role = '` + executiondomain.AgentExecutionRequestRole + `'
ORDER BY j.admitted_at DESC, j.generation DESC
LIMIT 1`

func (r *CurrentAgentContextPolicyRepository) ContinuationContextPolicy(
	ctx context.Context, projectID objectids.ProjectID, actorID objectids.UserID, conversationID, responseID, generation string,
) (agentexecutionapp.FrozenContextPolicy, error) {
	if !validContextPolicyIdentity(projectID, actorID, conversationID) || uuid.Validate(responseID) != nil || uuid.Validate(generation) != nil {
		return agentexecutionapp.FrozenContextPolicy{}, agentexecutionapp.ErrInvalidCurrentAgentStart
	}
	var encoded, storedDigest []byte
	err := r.pool.QueryRow(ctx, continuationContextPolicySQL, projectID.String(), actorID.String(), conversationID, responseID, generation).Scan(&encoded, &storedDigest)
	if err != nil {
		return agentexecutionapp.FrozenContextPolicy{}, fmt.Errorf("read admitted context policy: %w", err)
	}
	return decodeFrozenContextPolicy(encoded, storedDigest, conversationID, generation)
}

func decodeFrozenContextPolicy(encoded, storedDigest []byte, conversationID, generation string) (agentexecutionapp.FrozenContextPolicy, error) {
	invalid := errors.New("stored execution context policy is invalid")
	if len(encoded) == 0 || len(encoded) > executiondomain.MaxAgentExecutionInputBytes {
		return agentexecutionapp.FrozenContextPolicy{}, invalid
	}
	digest := sha256.Sum256(encoded)
	if !bytes.Equal(storedDigest, digest[:]) {
		return agentexecutionapp.FrozenContextPolicy{}, invalid
	}
	var input runtimev1.AgentExecutionInputV1
	if proto.Unmarshal(encoded, &input) != nil || input.GetSchemaRevision() != "elitea.runtime.agent-execution-input.v1" ||
		input.GetConversationId() != conversationID || input.GetExecutionGeneration() != generation {
		return agentexecutionapp.FrozenContextPolicy{}, invalid
	}
	return agentexecutionapp.FrozenContextPolicy{
		Settings: input.ContextSettings, SummaryModel: input.SummaryModel, TaskLLM: bytes.Clone(input.Llm),
		RunClock:     agentexecutionapp.FrozenRunClock(&input),
		Orchestrator: agentexecutionapp.FrozenOrchestrator(&input),
	}, nil
}

func validContextPolicyIdentity(projectID objectids.ProjectID, actorID objectids.UserID, conversationID string) bool {
	return projectID.Valid() && actorID.Valid() && uuid.Validate(conversationID) == nil
}
