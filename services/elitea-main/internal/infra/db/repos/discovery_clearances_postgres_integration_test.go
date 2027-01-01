package repos

// What a person allowed in one chat for the tools that the model found itself
// (ADR-0080, tenant 0291) against a REAL migrated database. It SKIPS without
// ELITEA_TEST_DATABASE_URL.
//
// Every call goes through JudgeDiscoveryCall, as the worker's does, and every
// answer through the writers of the two decision paths.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	discoveryclearancesapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/discoveryclearances"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/discoveryclearance"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executioninterrupt"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/guardrails"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

var (
	discoveryKit      = objectids.ToolkitIDFromTestNumber(501)
	discoveryAgent    = objectids.ApplicationIDFromTestNumber(601)
	discoveryVersion  = objectids.ApplicationVersionIDFromTestNumber(602)
	discoveryPersonal = objectids.ProjectIDFromTestNumber(801)
	discoveryDigest   = "sha256:" + strings.Repeat("1", 64)
)

// discoveryScope answers the two projects that credentials come from.
type discoveryScope struct{ public objectids.ProjectID }

func (discoveryScope) PersonalProjectID(context.Context, objectids.UserID) (objectids.ProjectID, error) {
	return discoveryPersonal, nil
}

func (s discoveryScope) PublicProjectID(context.Context) (objectids.ProjectID, error) {
	return s.public, nil
}

type discoveryHarness struct {
	*interruptHarness
	store *DiscoveryClearanceStore
	list  *DiscoveryClearanceList
	// The live state of the platform, which a test changes.
	rules     guardrails.PolicyInput
	paused    []safety.Suspension
	forbidden bool
	calls     int
}

func newDiscoveryHarness(t *testing.T) *discoveryHarness {
	t.Helper()
	h := &discoveryHarness{interruptHarness: newInterruptHarnessIn(t, auditedProject)}
	dbtest.On(h.pool).CreateProject(t, discoveryPersonal, "personal")
	store, err := NewDiscoveryClearanceStore(h.pool, DiscoveryClearanceWorld{
		Guardrails:  func(context.Context) (guardrails.Policy, error) { return guardrails.NewPolicy(h.rules), nil },
		Suspensions: func(context.Context) ([]safety.Suspension, error) { return h.paused, nil },
		MayUse: func(context.Context, objectids.ProjectID, objectids.UserID) (bool, error) {
			return !h.forbidden, nil
		},
		Scope: discoveryScope{public: objectids.ProjectIDFromTestNumber(2)},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.store, h.list = store, NewDiscoveryClearanceList(h.pool)
	h.credential(h.project, "team-git")
	h.toolkit(discoveryKit, "github", "git", `{"github_configuration":{"elitea_title":"team-git","private":false}}`)
	return h
}

func (h *discoveryHarness) credential(project objectids.ProjectID, title string) {
	h.t.Helper()
	if _, err := h.pool.Exec(h.t.Context(), fmt.Sprintf(`
INSERT INTO %s.configuration (id, project_id, label, elitea_title, type, section, data, meta, shared, status_ok, source, author_id, created_at, updated_at)
VALUES (gen_random_uuid(), $1, $2, $2, 'github', 'credentials', '{}'::jsonb, '{}'::jsonb, false, true, 'user', $3, now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC')`,
		projectSchemaName(h.t, project)), project, title, interruptAsker); err != nil {
		h.t.Fatal(err)
	}
}

// toolkit stores a toolkit and attaches it to the conversation.
func (h *discoveryHarness) toolkit(id objectids.ToolkitID, kind, name, settings string) {
	h.t.Helper()
	h.exec(`
INSERT INTO p_00000000000000000000000000000001.elitea_tools (id, type, name, description, settings, owner_id, author_id, meta, created_at)
VALUES ($1, $2, $3, '', $4::jsonb, '00000000-0000-0000-0000-000000000001', $5, '{}'::jsonb, now() AT TIME ZONE 'UTC')`,
		id, kind, name, settings, interruptAsker)
	h.exec(`
WITH participant AS (
  INSERT INTO p_00000000000000000000000000000001.chat_participants (id, entity_name, entity_meta)
  VALUES (gen_random_uuid(), 'toolkit', jsonb_build_object('id', $2::text, 'project_id', $3::text)) RETURNING id)
INSERT INTO p_00000000000000000000000000000001.chat_participant_mapping (conversation_id, participant_id, created_at)
SELECT $1, id, now() AT TIME ZONE 'UTC' FROM participant`, h.conversationID, id.String(), h.project.String())
}

// agent stores an agent version that has the toolkit.
func (h *discoveryHarness) agent() {
	h.t.Helper()
	h.exec(`
INSERT INTO p_00000000000000000000000000000001.applications (id, name, owner_id, created_at, updated_at)
VALUES ($1, 'Releases', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC')`, discoveryAgent)
	h.exec(`
INSERT INTO p_00000000000000000000000000000001.application_versions (id, application_id, name, status, author_id, llm_settings, instructions,
    conversation_starters, welcome_message, agent_type, meta, pipeline_settings, created_at)
VALUES ($1, $2, 'base', 'draft', $3, '{}'::jsonb, 'do it', '[]'::json, '', 'agent', '{}'::jsonb, '{}'::jsonb, now() AT TIME ZONE 'UTC')`,
		discoveryVersion, discoveryAgent, interruptAsker)
	h.exec(`
INSERT INTO p_00000000000000000000000000000001.entity_tool_mapping (tool_id, entity_id, entity_version_id, entity_type, selected_tools, created_at)
VALUES ($1, $2, $3, 'agent', '[]'::jsonb, now() AT TIME ZONE 'UTC')`, discoveryKit, discoveryAgent, discoveryVersion)
}

// turn starts a turn of the person in the conversation and returns its response.
func (h *discoveryHarness) turn(person objectids.UserID) string {
	h.t.Helper()
	response := h.newResponse()
	h.exec(`UPDATE p_00000000000000000000000000000001.chat_message_group SET task_id = $2 WHERE id = $1::uuid`,
		response, h.executions[response])
	h.exec(`
UPDATE p_00000000000000000000000000000001.chat_message_group AS question SET author_participant_id = (
    SELECT participant.id FROM p_00000000000000000000000000000001.chat_participants AS participant
    JOIN p_00000000000000000000000000000001.chat_participant_mapping AS mapping ON mapping.participant_id = participant.id
    WHERE mapping.conversation_id = question.conversation_id AND participant.entity_name = 'user' AND participant.entity_meta ->> 'id' = $2)
WHERE question.id = (SELECT reply_to_id FROM p_00000000000000000000000000000001.chat_message_group WHERE id = $1::uuid)`,
		response, person.String())
	h.exec(`UPDATE elitea_runtime.agent_execution_jobs SET client_stream_id = $2 WHERE execution_id = $1`,
		h.executions[response], h.conversationID.String())
	return response
}

// call is a new call of a tool in the turn.
func (h *discoveryHarness) call(response, toolkit, kind, tool string) storage.DiscoveryClearanceCall {
	h.calls++
	return storage.DiscoveryClearanceCall{
		ExecutionID: h.executions[response], Generation: 1,
		RuntimeDiscoveryClearanceRequest: storage.RuntimeDiscoveryClearanceRequest{
			Phase: storage.DiscoveryPhaseJudge, CallID: fmt.Sprintf("call-%d", h.calls), ToolkitName: toolkit,
			ToolkitType: kind, ToolName: tool, CallName: tool, ArgumentDigest: discoveryDigest,
		},
	}
}

func (h *discoveryHarness) write(response string) storage.DiscoveryClearanceCall {
	return h.call(response, "git", "github", "create_issue")
}

func (h *discoveryHarness) judge(call storage.DiscoveryClearanceCall) discoveryclearance.Answer {
	h.t.Helper()
	answer, err := h.store.JudgeDiscoveryCall(h.t.Context(), call)
	if err != nil {
		h.t.Fatalf("judge %s: %v", call.ToolName, err)
	}
	return answer
}

func (h *discoveryHarness) expect(call storage.DiscoveryClearanceCall, want discoveryclearance.Verdict, when string) discoveryclearance.Answer {
	h.t.Helper()
	answer := h.judge(call)
	if answer.Verdict != want {
		h.t.Fatalf("%s: %s is %+v, want %s", when, call.ToolName, answer, want)
	}
	return answer
}

func (h *discoveryHarness) refused(call storage.DiscoveryClearanceCall, want discoveryclearance.Refusal) {
	h.t.Helper()
	if answer := h.expect(call, discoveryclearance.Refuse, string(want)); answer.Refusal != want {
		h.t.Fatalf("refusal = %q, want %q", answer.Refusal, want)
	}
}

// answerCard records a person's decision on the card of the call, as the
// continuation of a paused turn does.
func (h *discoveryHarness) answerCard(
	person objectids.UserID, response string, call storage.DiscoveryClearanceCall, action string, inChat bool,
) error {
	h.t.Helper()
	interrupt := "interrupt-" + call.CallID
	metadata, err := json.Marshal(map[string]any{"hitl_interrupts": []any{map[string]any{
		"interrupt_id": interrupt, "guardrail_type": "sensitive_tool", "tool_call_id": call.CallID,
		"tool_name": call.CallName, "toolkit_name": call.ToolkitName, "toolkit_type": call.ToolkitType,
		"argument_digest": call.ArgumentDigest,
	}}})
	if err != nil {
		h.t.Fatal(err)
	}
	decisions, err := json.Marshal([]agentexecutionapp.CurrentHITLDecision{{InterruptID: interrupt, Action: action, InThisChat: inChat}})
	if err != nil {
		h.t.Fatal(err)
	}
	return pgx.BeginFunc(h.t.Context(), h.pool, func(tx pgx.Tx) error {
		return recordRootApprovalDecisions(h.t.Context(), pgxExecutor{queryer: tx}, agentexecutionapp.CurrentContinueTurn{
			ProjectID: h.project, ActorUserID: person, ResponseMessageID: response,
			ConversationUUID: h.conversationID.String(), HITLDecisions: decisions,
		}, sqlcgen.ResumeCurrentAgentHITLRow{PreviousMetadataJson: string(metadata), PreviousTaskID: &call.ExecutionID}, "manual")
	})
}

// allow asks for the call and lets the person allow it for the chat.
func (h *discoveryHarness) allow(person objectids.UserID, response string, call storage.DiscoveryClearanceCall) {
	h.t.Helper()
	h.expect(call, discoveryclearance.Ask, "before the answer")
	if err := h.answerCard(person, response, call, "approve", true); err != nil {
		h.t.Fatalf("allow in this chat: %v", err)
	}
}

func (h *discoveryHarness) listOf(person objectids.UserID) discoveryclearancesapi.List {
	h.t.Helper()
	list, err := h.list.List(discoveryContext(h.t.Context(), person), h.project.String(), h.conversationID.String())
	if err != nil {
		h.t.Fatal(err)
	}
	return list
}

func discoveryContext(ctx context.Context, person objectids.UserID) context.Context {
	return auth.ContextWithUser(ctx, auth.User{ID: person.String(), UserID: person.String()})
}

func (h *discoveryHarness) count(query string, args ...any) int {
	h.t.Helper()
	var count int
	if err := h.pool.QueryRow(h.t.Context(), h.sql(query), args...).Scan(&count); err != nil {
		h.t.Fatal(err)
	}
	return count
}

func TestPostgresAnAllowedToolRunsInThisChatAndEveryCallHasItsLedgerRow(t *testing.T) {
	h := newDiscoveryHarness(t)
	response := h.turn(interruptAsker)
	first := h.write(response)
	if answer := h.judge(first); answer.Verdict != discoveryclearance.Ask || !answer.MayAllow {
		t.Fatalf("the first call = %+v, want a question that offers the chat", answer)
	}
	if questions := h.listOf(interruptAsker).Questions; len(questions) != 1 || questions[0].ToolCallID != first.CallID ||
		!questions[0].AllowInChat || questions[0].OfferStop || questions[0].ResponseMessageID.String() != response {
		t.Fatalf("questions = %+v", questions)
	}
	h.allow(interruptAsker, response, first)

	// The worker asks again before it continues: the person's answer decides, and
	// an approved call may run.
	h.expect(first, discoveryclearance.Ask, "an answered call")
	dispatch := first
	dispatch.Phase = storage.DiscoveryPhaseDispatch
	h.expect(dispatch, discoveryclearance.Run, "an approved call")

	second := h.write(h.turn(interruptAsker))
	for range 2 { // a repeated check is one call
		if answer := h.expect(second, discoveryclearance.Run, "after the answer"); !answer.Cleared {
			t.Fatalf("answer = %+v", answer)
		}
	}
	if rows := h.count(`SELECT count(*) FROM elitea_runtime.approval_ledger
WHERE execution_id = $1 AND reason = 'discovery_clearance' AND outcome = 'approved' AND tool_name = 'create_issue' AND toolkit_name = 'git'
  AND actor_user_guid = $2 AND argument_digest = $3`, second.ExecutionID, interruptAsker, discoveryDigest); rows != 1 {
		t.Fatalf("ledger rows of the cleared call = %d, want 1", rows)
	}
	// Another tool, and the same tool in a turn of another person, still ask.
	h.expect(h.call(response, "git", "github", "create_branch"), discoveryclearance.Ask, "another tool")
	other := h.turn(interruptOwner)
	h.expect(h.write(other), discoveryclearance.Ask, "another person")

	list := h.listOf(interruptAsker)
	if len(list.Answers) != 1 || list.Answers[0].Decision != "allow_tool" || list.Answers[0].ToolName != "create_issue" ||
		list.Answers[0].Name != "git" || *list.Answers[0].ToolkitID != discoveryKit {
		t.Fatalf("answers = %+v", list.Answers)
	}
	if kept := h.count(`SELECT count(*) FROM p_00000000000000000000000000000001.conversation_discovery_clearances AS kept
JOIN elitea_runtime.approval_ledger AS ledger ON ledger.id = kept.ledger_row_id AND ledger.interrupt_id = $1`, "interrupt-"+first.CallID); kept != 1 {
		t.Fatal("the answer does not name the ledger row of its decision")
	}
	if others := h.listOf(interruptOwner); len(others.Answers) != 0 || len(others.Questions) != 1 {
		t.Fatalf("the other person sees %+v", others)
	}
	remove := func(person objectids.UserID) error {
		return h.list.Delete(discoveryContext(t.Context(), person), h.project.String(), h.conversationID.String(), list.Answers[0].ID)
	}
	if err := remove(interruptOwner); err == nil {
		t.Fatal("another person deleted the answer")
	}
	if err := remove(interruptAsker); err != nil {
		t.Fatal(err)
	}
	h.expect(h.write(response), discoveryclearance.Ask, "after the delete")
}

func TestPostgresOnlyADeclaredWriteCanBeAllowedForTheChat(t *testing.T) {
	h := newDiscoveryHarness(t)
	h.rules.SensitiveTools = map[string][]string{"gitlab": {"create_issue"}}
	response := h.turn(interruptAsker)
	for number, sample := range []struct{ name, kind, tool string }{
		{"external_send", "jira", "add_comments"},
		{"delete", "artifact", "delete_file"},
		{"code_execution", "sql", "execute_sql"},
		{"undeclared", "mcp", "create_issue"},
		{"marked by an administrator", "gitlab", "create_issue"},
	} {
		h.toolkit(objectids.ToolkitIDFromTestNumber(uint64(510+number)), sample.kind, sample.name, `{}`)
		call := h.call(response, sample.name, sample.kind, sample.tool)
		if answer := h.expect(call, discoveryclearance.Ask, sample.name); answer.MayAllow {
			t.Fatalf("%s offers the chat", sample.name)
		}
		// A client that sends the answer all the same is refused, and nothing of
		// the decision is kept.
		if err := h.answerCard(interruptAsker, response, call, "approve", true); !errors.Is(err, agentexecutionapp.ErrDiscoveryAnswerNotOffered) {
			t.Fatalf("%s: err = %v", sample.name, err)
		}
		if err := h.answerCard(interruptAsker, response, call, "approve", false); err != nil {
			t.Fatalf("%s: approve this call: %v", sample.name, err)
		}
		h.expect(h.call(response, sample.name, sample.kind, sample.tool), discoveryclearance.Ask, sample.name+" again")
	}
	// A card without a question of a found tool has no answer for the chat either.
	if err := h.answerCard(interruptAsker, response, h.write(response), "approve", true); !errors.Is(err, agentexecutionapp.ErrDiscoveryAnswerNotOffered) {
		t.Fatalf("a card Main did not ask for: err = %v", err)
	}
	// A platform tool and a name that no toolkit has are asked every time.
	platform := h.call(response, "agent_memory", "agent_memory", "remember")
	platform.PlatformTool = true
	for _, call := range []storage.DiscoveryClearanceCall{platform, h.call(response, "nobody", "github", "create_issue")} {
		if answer := h.expect(call, discoveryclearance.Ask, call.ToolkitName); answer.MayAllow {
			t.Fatalf("%s offers the chat", call.ToolkitName)
		}
	}
	if kept := h.count(`SELECT count(*) FROM p_00000000000000000000000000000001.conversation_discovery_clearances`); kept != 0 {
		t.Fatalf("%d answers are kept, want none", kept)
	}
}

// A mail is asked for each time, whatever the worker says, and the Access
// setting of a mailbox holds for every call.
func TestPostgresAMailboxKeepsItsOwnRules(t *testing.T) {
	h := newDiscoveryHarness(t)
	mailbox := objectids.ToolkitIDFromTestNumber(520)
	h.toolkit(mailbox, "outlook", "mail", `{"access":"read_write"}`)
	response := h.turn(interruptAsker)
	send := h.call(response, "mail", "outlook", "send_mail")
	if answer := h.expect(send, discoveryclearance.Ask, "a mail"); answer.MayAllow {
		t.Fatal("a mail offers the chat")
	}
	if err := h.answerCard(interruptAsker, response, send, "approve", true); !errors.Is(err, agentexecutionapp.ErrDiscoveryAnswerNotOffered) {
		t.Fatalf("a mail for the whole chat: err = %v", err)
	}
	h.allow(interruptAsker, response, h.call(response, "mail", "outlook", "mark_as_read"))
	h.expect(h.call(response, "mail", "outlook", "mark_as_read"), discoveryclearance.Run, "an allowed change")
	h.expect(h.call(response, "mail", "outlook", "send_mail"), discoveryclearance.Ask, "a mail after it")
	h.exec(`UPDATE p_00000000000000000000000000000001.elitea_tools SET settings = '{}'::jsonb WHERE id = $1`, mailbox)
	h.refused(h.call(response, "mail", "outlook", "mark_as_read"), discoveryclearance.RefusedNotOffered)
	h.expect(h.call(response, "mail", "outlook", "list_messages"), discoveryclearance.Run, "a read")
}

func TestPostgresAChangeOfTheToolkitAsksAgain(t *testing.T) {
	h := newDiscoveryHarness(t)
	h.credential(h.project, "other-git")
	response := h.turn(interruptAsker)
	set := func(settings string) {
		h.exec(`UPDATE p_00000000000000000000000000000001.elitea_tools SET settings = $2::jsonb WHERE id = $1`, discoveryKit, settings)
	}
	for _, change := range []struct {
		name  string
		apply func()
	}{
		{"a setting", func() {
			set(`{"github_configuration":{"elitea_title":"team-git","private":false},"repository":"acme/other"}`)
		}},
		{"the selected tools", func() {
			set(`{"github_configuration":{"elitea_title":"team-git","private":false},"selected_tools":["create_issue","get_issue"]}`)
		}},
		{"the access", func() {
			set(`{"github_configuration":{"elitea_title":"team-git","private":false},"access":"all"}`)
		}},
		{"another account", func() {
			set(`{"github_configuration":{"elitea_title":"other-git","private":false}}`)
		}},
		{"an edit of the account", func() {
			h.exec(`UPDATE p_00000000000000000000000000000001.configuration SET updated_at = updated_at + interval '1 minute' WHERE elitea_title = 'other-git'`)
		}},
		{"the blocked tools", func() {
			h.rules.BlockedTools = map[string][]string{"github": {"delete_file"}}
		}},
	} {
		h.allow(interruptAsker, response, h.write(response))
		h.expect(h.write(response), discoveryclearance.Run, "before "+change.name)
		change.apply()
		h.expect(h.write(response), discoveryclearance.Ask, "after "+change.name)
	}
}

func TestPostgresAnAllowedAgentRunsItsWritesUntilItIsEdited(t *testing.T) {
	h := newDiscoveryHarness(t)
	h.agent()
	response := h.turn(interruptAsker)
	in := func(tool string) storage.DiscoveryClearanceCall {
		call := h.call(response, "git", "github", tool)
		call.AgentVersionID = discoveryVersion.String()
		return call
	}
	for _, change := range []struct{ name, statement string }{
		{"the instructions", `UPDATE p_00000000000000000000000000000001.application_versions SET instructions = 'do more' WHERE id = '` + discoveryVersion.String() + `'`},
		{"a variable", `INSERT INTO p_00000000000000000000000000000001.application_variables (application_version_id, name, value, created_at) VALUES ('` + discoveryVersion.String() + `', 'k', 'v', now() AT TIME ZONE 'UTC')`},
		{"its toolkit", `UPDATE p_00000000000000000000000000000001.elitea_tools SET settings = '{}'::jsonb WHERE id = '` + discoveryKit.String() + `'`},
		{"its selected tools", `UPDATE p_00000000000000000000000000000001.entity_tool_mapping SET selected_tools = '["create_issue","create_branch"]'::jsonb WHERE entity_version_id = '` + discoveryVersion.String() + `'`},
	} {
		h.allow(interruptAsker, response, in("create_issue"))
		// One answer covers the declared write tools of the agent together.
		h.expect(in("create_branch"), discoveryclearance.Run, "before "+change.name)
		// The same toolkit in the chat itself is another item.
		h.expect(h.write(response), discoveryclearance.Ask, "the toolkit of the chat")
		h.exec(change.statement)
		h.expect(in("create_issue"), discoveryclearance.Ask, "after "+change.name)
	}
	if answers := h.listOf(interruptAsker).Answers; len(answers) != 1 || answers[0].Decision != "allow_agent" ||
		*answers[0].VersionID != discoveryVersion || answers[0].Name != "Releases" {
		t.Fatalf("answers = %+v", answers)
	}
	// Without the permission no call of an agent runs, also not a read.
	h.forbidden = true
	h.refused(in("get_issue"), discoveryclearance.RefusedPermission)
}

func TestPostgresAnAnswerForTheChatLiftsNoOtherRule(t *testing.T) {
	h := newDiscoveryHarness(t)
	response := h.turn(interruptAsker)
	h.allow(interruptAsker, response, h.write(response))
	read := func() storage.DiscoveryClearanceCall { return h.call(response, "git", "github", "get_issue") }
	dispatch := func() storage.DiscoveryClearanceCall {
		call := h.write(response)
		call.Phase = storage.DiscoveryPhaseDispatch
		return call
	}

	h.forbidden = true
	h.refused(h.write(response), discoveryclearance.RefusedPermission)
	h.refused(dispatch(), discoveryclearance.RefusedPermission)
	h.expect(read(), discoveryclearance.Run, "a read without the permission")
	h.forbidden = false

	h.paused = []safety.Suspension{{Target: safety.Target{Scope: safety.ScopeToolkitType, ToolkitType: "github"}}}
	h.refused(h.write(response), discoveryclearance.RefusedSuspended)
	h.refused(dispatch(), discoveryclearance.RefusedSuspended)
	h.refused(read(), discoveryclearance.RefusedSuspended)
	h.paused = nil

	h.rules.BlockedTools = map[string][]string{"github": {"create_issue"}}
	h.refused(h.write(response), discoveryclearance.RefusedBlocked)
	h.rules = guardrails.PolicyInput{}

	h.exec(`UPDATE p_00000000000000000000000000000001.elitea_tools SET settings = '{"selected_tools":["get_issue"]}'::jsonb WHERE id = $1`, discoveryKit)
	h.refused(h.write(response), discoveryclearance.RefusedNotOffered)
	h.refused(dispatch(), discoveryclearance.RefusedNotOffered)
}

func TestPostgresAPersonalSignInNeedsOneConsentPerPersonAndToolkit(t *testing.T) {
	h := newDiscoveryHarness(t)
	h.credential(discoveryPersonal, "my-git")
	h.exec(`UPDATE p_00000000000000000000000000000001.elitea_tools SET settings = '{"github_configuration":{"elitea_title":"my-git","private":true}}'::jsonb WHERE id = $1`, discoveryKit)
	response := h.turn(interruptAsker)
	read := func(response string) storage.DiscoveryClearanceCall {
		return h.call(response, "git", "github", "get_issue")
	}

	// The first call of any tool of the toolkit asks, also a read.
	first := h.write(response)
	if answer := h.expect(first, discoveryclearance.Ask, "the first call"); !answer.NeedsConsent || !answer.MayAllow {
		t.Fatalf("answer = %+v", answer)
	}
	if questions := h.listOf(interruptAsker).Questions; len(questions) != 1 || questions[0].SignIn != "my-git" {
		t.Fatalf("questions = %+v", questions)
	}
	h.expect(read(response), discoveryclearance.Ask, "a read before the consent")
	// One card: the approval of the call is the consent, and no answer for the tool.
	if err := h.answerCard(interruptAsker, response, first, "approve", false); err != nil {
		t.Fatal(err)
	}
	h.expect(read(response), discoveryclearance.Run, "a read after the consent")
	if answer := h.expect(h.write(response), discoveryclearance.Ask, "a write after the consent"); answer.NeedsConsent {
		t.Fatal("the sign-in is asked for twice")
	}
	other := h.turn(interruptOwner)
	if answer := h.expect(read(other), discoveryclearance.Ask, "another person"); !answer.NeedsConsent {
		t.Fatal("the consent of one person covers another")
	}
	// Another sign-in under the same name is another consent.
	if _, err := h.pool.Exec(t.Context(), fmt.Sprintf(`UPDATE %s.configuration SET updated_at = updated_at + interval '1 minute' WHERE elitea_title = 'my-git'`,
		projectSchemaName(t, discoveryPersonal))); err != nil {
		t.Fatal(err)
	}
	h.expect(read(response), discoveryclearance.Ask, "a changed sign-in")
}

func TestPostgresANoForTheChatStopsTheToolAlsoAfterAChange(t *testing.T) {
	h := newDiscoveryHarness(t)
	response := h.turn(interruptAsker)
	call := h.write(response)
	h.expect(call, discoveryclearance.Ask, "before the answer")
	if err := h.answerCard(interruptAsker, response, call, "reject", true); err != nil {
		t.Fatal(err)
	}
	h.refused(h.write(response), discoveryclearance.RefusedByThePerson)
	h.exec(`UPDATE p_00000000000000000000000000000001.elitea_tools SET settings = '{}'::jsonb WHERE id = $1`, discoveryKit)
	h.refused(h.write(response), discoveryclearance.RefusedByThePerson)
	h.expect(h.call(response, "git", "github", "create_branch"), discoveryclearance.Ask, "another tool")
	h.expect(h.write(h.turn(interruptOwner)), discoveryclearance.Ask, "another person")
}

func TestPostgresOnlyThePersonOfTheTurnAnswersItsQuestions(t *testing.T) {
	h := newDiscoveryHarness(t)
	response := h.turn(interruptAsker)
	call := h.write(response)
	h.expect(call, discoveryclearance.Ask, "before the answer")
	for _, inChat := range []bool{false, true} {
		if err := h.answerCard(interruptOwner, response, call, "approve", inChat); !errors.Is(err, agentexecutionapp.ErrDiscoveryAnswerOfAnotherPerson) {
			t.Fatalf("in chat %v: err = %v", inChat, err)
		}
	}
	if err := h.answerCard(interruptAsker, response, call, "approve", true); err != nil {
		t.Fatalf("the refused answer used the question up: %v", err)
	}
}

func TestPostgresTheThirdQuestionOfATurnOffersToStop(t *testing.T) {
	h := newDiscoveryHarness(t)
	response := h.turn(interruptAsker)
	for number := 1; number <= 4; number++ {
		call := h.write(response)
		h.expect(call, discoveryclearance.Ask, "a question")
		questions := h.listOf(interruptAsker).Questions
		if len(questions) != 1 || questions[0].OfferStop != (number >= 3) {
			t.Fatalf("question %d = %+v", number, questions)
		}
		if err := h.answerCard(interruptAsker, response, call, "approve", false); err != nil {
			t.Fatal(err)
		}
	}
	h.expect(h.write(h.turn(interruptAsker)), discoveryclearance.Ask, "the next turn")
	if questions := h.listOf(interruptAsker).Questions; len(questions) != 1 || questions[0].OfferStop {
		t.Fatalf("the next turn counts the questions of the one before: %+v", questions)
	}
}

// The card of a parallel branch is answered on its own route.
func TestPostgresAnAnswerOnACardOfItsOwnIsKeptToo(t *testing.T) {
	h := newDiscoveryHarness(t)
	response := h.turn(interruptAsker)
	call := h.write(response)
	h.expect(call, discoveryclearance.Ask, "before the answer")
	key, raw := h.card("fanout-interrupt-card-v1.json", func(card map[string]any) {
		display := card["display"].(map[string]any)
		display["argument_digest"], display["tool_call_id"] = call.ArgumentDigest, call.CallID
		display["tool_name"], display["toolkit_name"], display["toolkit_type"] = call.CallName, call.ToolkitName, call.ToolkitType
	})
	if _, err := h.repo.Raise(t.Context(), h.raiseInput(response, raw)); err != nil {
		t.Fatal(err)
	}
	_, canonical := decisionBody(t, "allow", "approve", "", "")
	decide := func(person objectids.UserID) error {
		_, err := h.repo.Decide(t.Context(), domain.DecideInput{
			Selector:     domain.Selector{ProjectID: h.project, ActorUserID: person, ResponseMessageID: response},
			InterruptKey: key, Canonical: canonical, InThisChat: true,
		})
		return err
	}
	if err := decide(interruptOwner); !errors.Is(err, agentexecutionapp.ErrDiscoveryAnswerOfAnotherPerson) {
		t.Fatalf("another person: err = %v", err)
	}
	if err := decide(interruptAsker); err != nil {
		t.Fatal(err)
	}
	h.expect(h.write(response), discoveryclearance.Run, "after the answer")
}

func TestPostgresAToolkitThatDiscoveryAttachedIsMarkedInThisChatOnly(t *testing.T) {
	h := newDiscoveryHarness(t)
	h.toolkit(objectids.ToolkitIDFromTestNumber(502), "jira", "tickets", `{}`)
	second := h.seedConversation()
	marked := func(conversation objectids.ConversationID) []objectids.ToolkitID {
		ids, err := h.store.ToolkitsAttachedByDiscovery(t.Context(), h.project, conversation)
		if err != nil {
			t.Fatal(err)
		}
		return ids
	}
	if ids := marked(h.conversationID); len(ids) != 0 {
		t.Fatalf("toolkits that a person attached are marked: %v", ids)
	}
	mark := func(toolkit objectids.ToolkitID) (found bool) {
		if err := pgx.BeginFunc(t.Context(), h.pool, func(tx pgx.Tx) (err error) {
			found, err = MarkAttachedByDiscovery(t.Context(), tx, h.project, h.conversationID, toolkit)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return found
	}
	if mark(objectids.ToolkitIDFromTestNumber(999)) {
		t.Fatal("a toolkit that is not attached was marked")
	}
	if !mark(discoveryKit) {
		t.Fatal("the attached toolkit was not found")
	}
	if ids := marked(h.conversationID); len(ids) != 1 || ids[0] != discoveryKit {
		t.Fatalf("marked = %v", ids)
	}
	if ids := marked(second); len(ids) != 0 {
		t.Fatalf("the mark is in another chat too: %v", ids)
	}
}

func TestPostgresTheAnswersGoWithThePersonAndWithTheChat(t *testing.T) {
	h := newDiscoveryHarness(t)
	rows := func(person objectids.UserID) int {
		return h.count(`SELECT (SELECT count(*) FROM p_00000000000000000000000000000001.conversation_discovery_clearances WHERE person_id = $1)
     + (SELECT count(*) FROM p_00000000000000000000000000000001.conversation_discovery_asks WHERE person_id = $1)`, person)
	}
	for _, person := range []objectids.UserID{interruptAsker, interruptOwner} {
		response := h.turn(person)
		h.allow(person, response, h.write(response))
		if rows(person) != 2 {
			t.Fatalf("rows of %s = %d, want an answer and its question", person, rows(person))
		}
	}
	if err := pgx.BeginFunc(t.Context(), h.pool, func(tx pgx.Tx) error {
		erased, err := EraseDiscoveryClearances(t.Context(), h.pool, tx, []objectids.UserID{interruptAsker})
		if err == nil && erased != 2 {
			t.Errorf("erased = %d, want 2", erased)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if rows(interruptAsker) != 0 || rows(interruptOwner) != 2 {
		t.Fatalf("after the erasure: %d and %d", rows(interruptAsker), rows(interruptOwner))
	}
	h.exec(`UPDATE p_00000000000000000000000000000001.chat_message_group SET reply_to_id = NULL WHERE conversation_id = $1`, h.conversationID)
	h.exec(`DELETE FROM p_00000000000000000000000000000001.chat_message_group WHERE conversation_id = $1`, h.conversationID)
	h.exec(`DELETE FROM p_00000000000000000000000000000001.chat_participant_mapping WHERE conversation_id = $1`, h.conversationID)
	h.exec(`DELETE FROM p_00000000000000000000000000000001.chat_conversations WHERE id = $1`, h.conversationID)
	if rows(interruptOwner) != 0 {
		t.Fatal("the answers outlive the chat")
	}
}

// A run that is no turn of a chat has nothing to check.
func TestPostgresACallOutsideATurnIsRejected(t *testing.T) {
	h := newDiscoveryHarness(t)
	call := h.write(h.turn(interruptAsker))
	call.ExecutionID = "nobody"
	if _, err := h.store.JudgeDiscoveryCall(t.Context(), call); !errors.Is(err, storage.ErrContentRejected) {
		t.Fatalf("err = %v", err)
	}
}
