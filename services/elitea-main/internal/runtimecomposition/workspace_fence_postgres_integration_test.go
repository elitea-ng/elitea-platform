package runtimecomposition

// The Local work fence through the composition root (ADR-0034 decision 7):
// New builds its agent start resolver with newCurrentAgentStartRepository,
// which opens the fence for a handed-off CLOUD_IDLE thread ONLY when the
// cloud executor seam is complete. A unit test of the resolver alone cannot
// see that wiring (unit-suite-blind-to-composition-root); this one drives
// the real resolver over a real migrated database with each seam shape.

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workspaceruntime"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

func newWorkspaceFencePool(t *testing.T) *dbtest.Database {
	t.Helper()
	return dbtest.New(t)
}

// fenceSeam is a complete seam; the fence reads only its presence.
type fenceSeam struct{}

func (fenceSeam) FetchPlan(context.Context, workspaceruntime.ClaimRef, uint64) (workspaceruntime.FetchPlan, error) {
	return workspaceruntime.FetchPlan{}, nil
}
func (fenceSeam) OpenSegment(context.Context, workspaceruntime.ClaimRef, string) (io.ReadCloser, error) {
	return nil, errors.New("unused")
}
func (fenceSeam) PutSegment(context.Context, workspaceruntime.ClaimRef, string, uint64, io.Reader) (workspaceruntime.UploadResult, error) {
	return workspaceruntime.UploadResult{}, nil
}
func (fenceSeam) Publish(context.Context, workspaceruntime.ClaimRef, workspaceruntime.PublishRequest) (workspaceruntime.PublishResult, error) {
	return workspaceruntime.PublishResult{}, nil
}
func (fenceSeam) RecordChanges(context.Context, workspaceruntime.ClaimRef, workspaceruntime.TurnChanges) error {
	return nil
}
func (fenceSeam) EnvSecret(context.Context, workspaceruntime.ClaimRef) (map[string]string, error) {
	return nil, nil
}
func (fenceSeam) ResolveCloudTurn(context.Context, workspaceruntime.TurnClaim) (workspaceruntime.Turn, bool, error) {
	return workspaceruntime.Turn{}, false, nil
}
func (fenceSeam) HandedOff(context.Context, workspaceruntime.TurnClaim) (bool, error) {
	return false, nil
}
func (fenceSeam) EffectiveCloudPolicy(context.Context, objectids.ProjectID, string) (workspaceruntime.Policy, error) {
	return workspaceruntime.Policy{}, nil
}
func (fenceSeam) FinishExecution(context.Context, string) error { return nil }
func (fenceSeam) RecordEvent(context.Context, workspaceruntime.ClaimRef, workspaceruntime.ExecutorEvent) error {
	return nil
}
func (fenceSeam) ReconcileFinished(context.Context) (int, error)        { return 0, nil }
func (fenceSeam) WrapUpRequested(context.Context, string) (bool, error) { return false, nil }

func completeSeam() WorkspaceDependencies {
	return WorkspaceDependencies{Store: fenceSeam{}, Turns: fenceSeam{}, Policies: fenceSeam{}, Lifecycle: fenceSeam{}}
}

func TestComposedLocalWorkFenceOpensForCloudIdleOnlyWithTheExecutorSeam(t *testing.T) {
	database := newWorkspaceFencePool(t)
	pool := database.Pool
	ctx := context.Background()
	project := dbtest.DefaultProject
	author := database.SeedUser(t, "local-work@example.test", "Local work")
	chat := database.SeedChat(t, project, dbtest.ChatSeed{Name: "local work", Source: "local_work", AuthorID: author})
	conversation := chat.String()
	var dummy objectids.ParticipantID
	if err := pool.QueryRow(ctx, `
INSERT INTO `+database.Schema(project)+`.chat_participants (uuid, entity_name, entity_meta, meta)
VALUES (gen_random_uuid(), 'dummy', '{}'::jsonb, '{}'::json) RETURNING id`).Scan(&dummy); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO `+database.Schema(project)+`.chat_participant_mapping (conversation_id, participant_id, created_at) VALUES ($1, $2, now() AT TIME ZONE 'UTC')`,
		chat, dummy); err != nil {
		t.Fatal(err)
	}
	setState := func(state, running string) {
		t.Helper()
		var runningValue *string
		if running != "" {
			runningValue = &running
		}
		if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.workspace_handoffs (project_id, conversation_uuid, handoff_id, state, epoch, owner_user_id, running_execution_id)
VALUES ($4, $1::uuid, gen_random_uuid(), $2, 2, $5, $3)
ON CONFLICT (project_id, conversation_uuid) DO UPDATE SET state = EXCLUDED.state, running_execution_id = EXCLUDED.running_execution_id`,
			conversation, state, runningValue, project, author); err != nil {
			t.Fatal(err)
		}
	}
	start := func(workspace WorkspaceDependencies) error {
		t.Helper()
		resolver, err := newCurrentAgentStartRepository(pool, project, workspace)
		if err != nil {
			t.Fatal(err)
		}
		_, err = resolver.ResolveCurrentAdhoc(ctx, agentexecutionapp.CurrentAdhocStartRequest{
			ProjectID: project, ActorUserID: author, ConversationUUID: conversation, TargetParticipantID: dummy,
			QuestionID: uuid.NewString(), UserInput: "continue in the cloud",
			LLMSettings: []byte(`{}`), MCPTokens: []byte(`{}`),
		})
		return err
	}

	setState("CLOUD_IDLE", "")
	// The runtime configured with the executor: the fence opens. The turn is
	// then resolved as any other (here the fixture has no model, so it is
	// refused for that, never as a Local work thread).
	if err := start(completeSeam()); errors.Is(err, agentexecutionapp.ErrLocalWorkThread) || errors.Is(err, agentexecutionapp.ErrInvalidCurrentAgentStart) {
		t.Fatalf("CLOUD_IDLE with the executor = %v, want the fence open", err)
	}
	// No executor: a handed-off thread stays fenced.
	if err := start(WorkspaceDependencies{}); !errors.Is(err, agentexecutionapp.ErrLocalWorkThread) {
		t.Fatalf("CLOUD_IDLE without the executor = %v, want local_work_thread", err)
	}
	// A partial seam is refused at start and never opens the fence.
	partial := WorkspaceDependencies{Store: fenceSeam{}, Turns: fenceSeam{}, Policies: fenceSeam{}}
	if err := partial.validate(); !errors.Is(err, errWorkspaceHalfComposed) {
		t.Fatalf("a partial seam validated: %v", err)
	}
	if err := start(partial); !errors.Is(err, agentexecutionapp.ErrLocalWorkThread) {
		t.Fatalf("CLOUD_IDLE with a partial seam = %v, want local_work_thread", err)
	}
	// A running cloud turn refuses a second one, with the executor.
	setState("CLOUD_RUNNING", "exec-1")
	if err := start(completeSeam()); !errors.Is(err, agentexecutionapp.ErrCloudTurnRunning) {
		t.Fatalf("CLOUD_RUNNING = %v, want cloud_turn_running", err)
	}
	// The settlement hook that ends cloud turns exists only with the seam.
	if len(workspaceSettlementHooks(completeSeam(), nil)) != 1 || len(workspaceSettlementHooks(WorkspaceDependencies{}, nil)) != 0 {
		t.Fatal("the cloud turn settlement hook is not composed with the seam alone")
	}
}
