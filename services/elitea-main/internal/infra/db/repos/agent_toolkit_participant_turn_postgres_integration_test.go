package repos

import (
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"testing"

	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	"github.com/jackc/pgx/v5/pgxpool"
)

// #3535: a toolkit (or MCP) participant of a chat made every agent and
// pipeline turn of that chat refuse with toolkit_participant. The legacy
// runtime ran those turns and gave the agent the chat's toolkits as extra
// tools. These cases start an agent turn in the seeded conversation that holds
// a toolkit participant (conversation 2: user 20, model 23, toolkit 24 on
// toolkit row 51, agent 30 on version 41).

const toolkitTurnConversation = "10000000-0000-4000-8000-000000000032"

func toolkitTurnRequest() agentexecutionapp.CurrentApplicationStartRequest {
	return agentexecutionapp.CurrentApplicationStartRequest{
		ProjectID:           objectids.ProjectIDFromTestNumber(1),
		ActorUserID:         objectids.UserIDFromTestNumber(11),
		ConversationUUID:    toolkitTurnConversation,
		TargetParticipantID: objectids.ParticipantIDFromTestNumber(30),
		QuestionID:          "50000000-0000-4000-8000-000000000351",
		UserInput:           "In one sentence, what does a lighthouse do?",
	}
}

func toolkitTurnResolver(t *testing.T, pool *pgxpool.Pool) *CurrentAgentStartRepository {
	t.Helper()
	repository, err := NewCurrentAgentStartRepository(pool, objectids.ProjectIDFromTestNumber(2))
	if err != nil {
		t.Fatal(err)
	}
	return repository
}

// versionToolIDs lists the toolkit ids of a resolved version's tools, in order.
func versionToolIDs(t *testing.T, details json.RawMessage) []string {
	t.Helper()
	var version struct {
		Tools []struct {
			ID   string `json:"id"`
			Type string `json:"type"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(details, &version); err != nil {
		t.Fatalf("the resolved version details are not a version document: %v", err)
	}
	ids := make([]string, 0, len(version.Tools))
	for _, tool := range version.Tools {
		ids = append(ids, tool.ID)
	}
	return ids
}

func TestPostgresCurrentApplicationTurnRunsWithAToolkitParticipant(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)

	target, err := toolkitTurnResolver(t, pool).ResolveCurrentApplication(t.Context(), toolkitTurnRequest())
	if err != nil {
		t.Fatalf("an agent turn in a chat with a toolkit participant was refused: %v", err)
	}
	if ids := versionToolIDs(t, target.VersionDetails); len(ids) != 1 || ids[0] != "00000000-0000-0000-0000-000000000051" {
		t.Fatalf("the turn's tools = %v, want the chat's toolkit 51", ids)
	}
	// The captured source carries it too, so a continuation restores the same
	// toolkits the turn ran with.
	if ids := versionToolIDs(t, target.SourceVersionDetails); len(ids) != 1 || ids[0] != "00000000-0000-0000-0000-000000000051" {
		t.Fatalf("the captured source tools = %v, want the chat's toolkit 51", ids)
	}
}

func TestPostgresCurrentApplicationTurnDoesNotRepeatAToolkitTheAgentAttaches(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)
	if _, err := pool.Exec(t.Context(), `
INSERT INTO p_00000000000000000000000000000001.entity_tool_mapping (tool_id, entity_id, entity_version_id, entity_type, selected_tools, created_at) VALUES ('00000000-0000-0000-0000-000000000051', '00000000-0000-0000-0000-000000000031', '00000000-0000-0000-0000-000000000041', 'agent', '["list_products"]'::jsonb, now() AT TIME ZONE 'UTC');`); err != nil {
		t.Fatal(err)
	}

	target, err := toolkitTurnResolver(t, pool).ResolveCurrentApplication(t.Context(), toolkitTurnRequest())
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if ids := versionToolIDs(t, target.VersionDetails); len(ids) != 1 || ids[0] != "00000000-0000-0000-0000-000000000051" {
		t.Fatalf("the turn's tools = %v, want toolkit 51 once (the agent's own entry)", ids)
	}
}

// #4081: a toolkit deleted after it joined the chat refused every agent turn
// there. The turn runs without it; the conversation read names it to the person
// (enrichToolkitParticipantDeletion).
func TestPostgresCurrentApplicationTurnSkipsADeletedToolkitParticipant(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)
	if _, err := pool.Exec(t.Context(), `DELETE FROM p_00000000000000000000000000000001.elitea_tools WHERE id = '00000000-0000-0000-0000-000000000051'`); err != nil {
		t.Fatal(err)
	}

	target, err := toolkitTurnResolver(t, pool).ResolveCurrentApplication(t.Context(), toolkitTurnRequest())
	if err != nil {
		t.Fatalf("a deleted toolkit stopped the agent turn: %v", err)
	}
	if ids := versionToolIDs(t, target.VersionDetails); len(ids) != 0 {
		t.Fatalf("the turn's tools = %v, want none", ids)
	}
}

func TestPostgresCurrentApplicationTurnRefusesAnInvalidToolkitParticipant(t *testing.T) {
	cases := []struct {
		name   string
		mutate string
	}{
		{name: "toolkit without an id", mutate: `UPDATE p_00000000000000000000000000000001.chat_participants SET entity_meta = '{"project_id":"00000000-0000-0000-0000-000000000001"}'::jsonb WHERE id = '00000000-0000-0000-0000-000000000024'`},
		// The two conditions together: a deleted toolkit of another project is
		// still a toolkit of another project.
		{name: "deleted toolkit of another project", mutate: `UPDATE p_00000000000000000000000000000001.chat_participants SET entity_meta = '{"id":"00000000-0000-0000-0000-000000000999","project_id":"00000000-0000-0000-0000-000000000007"}'::jsonb WHERE id = '00000000-0000-0000-0000-000000000024'`},
		{name: "toolkit without a project", mutate: `UPDATE p_00000000000000000000000000000001.chat_participants SET entity_meta = '{"id":"00000000-0000-0000-0000-000000000999"}'::jsonb WHERE id = '00000000-0000-0000-0000-000000000024'`},
		{name: "toolkit of another project", mutate: `UPDATE p_00000000000000000000000000000001.chat_participants SET entity_meta = '{"id":"00000000-0000-0000-0000-000000000051","project_id":"00000000-0000-0000-0000-000000000007"}'::jsonb WHERE id = '00000000-0000-0000-0000-000000000024'`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pool := newMigratedPostgresIntegrationPool(t)
			seedCurrentAgentContinuationSchema(t, pool)
			if _, err := pool.Exec(t.Context(), tc.mutate); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(t.Context(), `UPDATE p_00000000000000000000000000000001.chat_participants SET meta = '{"name":"Product catalogue"}'::jsonb WHERE id = '00000000-0000-0000-0000-000000000024'`); err != nil {
				t.Fatal(err)
			}
			_, err := toolkitTurnResolver(t, pool).ResolveCurrentApplication(t.Context(), toolkitTurnRequest())
			if !errors.Is(err, agentexecutionapp.ErrUnsupportedCurrentAgentStart) {
				t.Fatalf("err = %v, want a refusal, not a silent drop", err)
			}
			reasons := agentexecutionapp.UnsupportedReasons(err)
			if len(reasons) != 1 || !strings.Contains(reasons[0], "a toolkit participant in this conversation is not a toolkit of this project") {
				t.Fatalf("reasons = %q, want toolkit_invalid", reasons)
			}
			// #4081: the sender is told which toolkit to remove.
			if !strings.Contains(reasons[0], `("Product catalogue"); remove it from the conversation`) {
				t.Fatalf("reasons = %q, want the toolkit's name and what to do", reasons)
			}
		})
	}
}

// The model of the chat answers without a deleted toolkit too, and still
// refuses a toolkit of another project.
func TestPostgresCurrentAdhocTurnSkipsOnlyADeletedToolkitParticipant(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)
	request := agentexecutionapp.CurrentAdhocStartRequest{
		ProjectID:           objectids.ProjectIDFromTestNumber(1),
		ActorUserID:         objectids.UserIDFromTestNumber(11),
		ConversationUUID:    toolkitTurnConversation,
		TargetParticipantID: objectids.ParticipantIDFromTestNumber(23),
		QuestionID:          "50000000-0000-4000-8000-000000000352",
		UserInput:           "In one sentence, what does a lighthouse do?",
		LLMSettings:         []byte(`{}`),
		TriggerOrigin:       executiondomain.TriggerOriginManual,
	}
	if _, err := pool.Exec(t.Context(), `DELETE FROM p_00000000000000000000000000000001.elitea_tools WHERE id = '00000000-0000-0000-0000-000000000051'`); err != nil {
		t.Fatal(err)
	}
	if _, err := toolkitTurnResolver(t, pool).ResolveCurrentAdhoc(t.Context(), request); err != nil {
		t.Fatalf("a deleted toolkit stopped the model turn: %v", err)
	}

	if _, err := pool.Exec(t.Context(), `UPDATE p_00000000000000000000000000000001.chat_participants SET entity_meta = '{"id":"00000000-0000-0000-0000-000000000051","project_id":"00000000-0000-0000-0000-000000000007"}'::jsonb WHERE id = '00000000-0000-0000-0000-000000000024'`); err != nil {
		t.Fatal(err)
	}
	_, err := toolkitTurnResolver(t, pool).ResolveCurrentAdhoc(t.Context(), request)
	if !errors.Is(err, agentexecutionapp.ErrUnsupportedCurrentAgentStart) {
		t.Fatalf("err = %v, want a refusal of the other project's toolkit", err)
	}
}
