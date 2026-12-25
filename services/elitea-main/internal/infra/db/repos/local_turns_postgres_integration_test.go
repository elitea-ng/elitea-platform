package repos

// Desktop local turns (ADR-0029 decision 5c) against a REAL database
// (ELITEA_TEST_DATABASE_URL): the start/commit use case over LocalTurnsRepo,
// the real MemoriesRepo recall, the /llm attribution verifier, and the
// conversation's changes_since delta, which must surface a committed turn to
// every other client.

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/memories"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/localturn"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The audit mirror of a local turn's approval accepts only a version 4 project
// GUID, so these tests run in a version 4 project.
var localTurnProject = objectids.V4FromTestNumber[objectids.ProjectID](1)

func newLocalTurnPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := newMigratedPostgresIntegrationPool(t)
	dbtest.On(pool).CreateProject(t, localTurnProject, "local turns")
	return pool
}

type localTurnPolicy struct{ allowed bool }

func (p *localTurnPolicy) Policy(context.Context) (platformconfig.NativeClientPolicy, error) {
	policy := platformconfig.DefaultNativeClientPolicy()
	policy.LocalWork.Allowed = p.allowed
	return policy, nil
}

type localTurnAudit struct {
	mu     sync.Mutex
	events []audit.Event
}

func (r *localTurnAudit) Record(_ context.Context, event audit.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
}

type localTurnFixture struct {
	conversationUUID string
	conversationID   objectids.ConversationID
	dummyID          objectids.ParticipantID
}

func TestPostgresLocalTurnStartCommitAndDelta(t *testing.T) {
	pool := newLocalTurnPool(t)
	ctx := context.Background()
	var user = objectids.UserIDFromTestNumber(4501)
	var stranger = objectids.UserIDFromTestNumber(4502)

	var fixture localTurnFixture
	if err := pool.QueryRow(ctx, `
INSERT INTO p_00000000000040008000000000000001.chat_conversations (id, name, author_id, source, created_at)
VALUES (gen_random_uuid(), 'local turn', $1, 'elitea', now() AT TIME ZONE 'UTC')
RETURNING id, id::text`, user).Scan(&fixture.conversationID, &fixture.conversationUUID); err != nil {
		t.Fatalf("seed conversation: %v", err)
	}
	for _, participant := range []struct {
		entity string
		meta   string
	}{{"user", `{"id": "` + user.String() + `"}`}, {"dummy", `{}`}} {
		var id objectids.ParticipantID
		if err := pool.QueryRow(ctx, `
INSERT INTO p_00000000000040008000000000000001.chat_participants (id, entity_name, entity_meta, meta)
VALUES (gen_random_uuid(), $1, $2::jsonb, '{}'::json) RETURNING id`, participant.entity, participant.meta).Scan(&id); err != nil {
			t.Fatalf("seed participant: %v", err)
		}
		if _, err := pool.Exec(ctx, `
INSERT INTO p_00000000000040008000000000000001.chat_participant_mapping (conversation_id, participant_id, created_at) VALUES ($1, $2, now() AT TIME ZONE 'UTC')`,
			fixture.conversationID, id); err != nil {
			t.Fatalf("map participant: %v", err)
		}
		if participant.entity == "dummy" {
			fixture.dummyID = id
		}
	}

	memoriesRepo := NewMemoriesRepo(pool)
	if _, err := memoriesRepo.Create(ctx, localTurnProject.String(), user.String(), memories.MemoryEntry{
		Content: "Prefers tabs over spaces.", Enabled: true,
	}); err != nil {
		t.Fatalf("seed memory: %v", err)
	}

	policy := &localTurnPolicy{}
	recorder := &localTurnAudit{}
	ids := 0
	service, err := localturn.NewService(NewLocalTurnsRepo(pool), policy, memoriesRepo, recorder,
		func() (string, error) {
			ids++
			return strings.Repeat("0", 31) + strconv.Itoa(ids%10), nil
		}, nil)
	if err != nil {
		t.Fatal(err)
	}
	const questionID = "6f1c2d3e-4a5b-4c6d-8e7f-901234567890"
	start := localturn.StartRequest{
		ProjectID: localTurnProject, ActorUserID: user, TokenID: "00000000-0000-0000-0000-000000000077", NativeClientID: "ai.elitea.desktop",
		ConversationUUID: fixture.conversationUUID,
		QuestionID:       questionID, UserInput: "Fix the failing test", AuditRoute: "/start",
	}
	desktop := localturn.Credential{TokenID: "00000000-0000-0000-0000-000000000077", NativeClientID: "ai.elitea.desktop"}

	// local_work.allowed false (the default) refuses the start.
	if _, err := service.Start(ctx, start); !errors.Is(err, localturn.ErrLocalWorkDisabled) {
		t.Fatalf("start with local work off = %v, want ErrLocalWorkDisabled", err)
	}
	policy.allowed = true

	started, err := service.Start(ctx, start)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if !started.Created || started.ParticipantID != fixture.dummyID {
		t.Fatalf("start = %+v, want created, answered by the dummy participant %d", started, fixture.dummyID)
	}
	// Computer use screenshots (ADR-0047 decision 9): off with no setting
	// row, on with the opt-in; only the starting credential's open turn
	// takes an upload.
	repo := NewLocalTurnsRepo(pool)
	if on, err := repo.UploadScreenshots(ctx, localTurnProject); err != nil || on {
		t.Fatalf("upload without a setting row = %v, %v; want off", on, err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO p_00000000000040008000000000000001.configuration (id, project_id, label, elitea_title, type, section, data, meta, shared, status_ok, source, author_id, created_at)
VALUES ('6b0f9e4c-2a1d-4c3b-9e8f-1585a0470009'::uuid, '00000000-0000-4000-8000-000000000001', 'Computer use', 'computer_use', 'computer_use', 'project_settings',
        '{"upload_screenshots": true}'::jsonb, '{}'::jsonb, false, true, 'user', $1::uuid, now() AT TIME ZONE 'UTC')`, user); err != nil {
		t.Fatal(err)
	}
	if on, err := repo.UploadScreenshots(ctx, localTurnProject); err != nil || !on {
		t.Fatalf("upload with the opt-in = %v, %v; want on", on, err)
	}
	if conversation, err := repo.ScreenshotTurn(ctx, localTurnProject, user, started.ExecutionID, desktop); err != nil || conversation != fixture.conversationUUID {
		t.Fatalf("screenshot turn = %q, %v", conversation, err)
	}
	if _, err := repo.ScreenshotTurn(ctx, localTurnProject, user, started.ExecutionID, localturn.Credential{TokenID: "00000000-0000-0000-0000-000000000099"}); !errors.Is(err, localturn.ErrNotFound) {
		t.Fatalf("another credential's screenshot turn = %v, want ErrNotFound", err)
	}
	// A turn's uploads are counted from the conversation's attachment rows
	// named after it: another turn's, and another bucket type's, are not.
	var bucket objectids.ObjectID
	if err := pool.QueryRow(ctx, `
INSERT INTO elitea_storage.buckets (project_id, name, display_name, bucket_type)
VALUES ('00000000-0000-4000-8000-000000000001', 'chat-attachments', 'chat-attachments', 'system') RETURNING id`).Scan(&bucket); err != nil {
		t.Fatal(err)
	}
	prefix := fixture.conversationUUID + "/computer-screenshot-" + started.ExecutionID + "-"
	for key, size := range map[string]int64{
		prefix + "a.png": 100, prefix + "b.jpg": 50,
		fixture.conversationUUID + "/computer-screenshot-" + strings.Repeat("f", 32) + "-c.png": 7,
		fixture.conversationUUID + "/notes.txt":                                                 9,
	} {
		if _, err := pool.Exec(ctx, `
INSERT INTO elitea_storage.objects (bucket_id, key, byte_length) VALUES ($1::uuid, $2::text, $3::bigint)`,
			bucket, key, size); err != nil {
			t.Fatal(err)
		}
	}
	if count, size, err := repo.CountConversationAttachments(ctx, localTurnProject, prefix); err != nil || count != 2 || size != 150 {
		t.Fatalf("turn screenshots = %d, %d bytes, %v; want 2 and 150", count, size, err)
	}

	// The recall is the cloud resolver's: the memory saved before the user's
	// first turn in the project is reserved and recalled.
	if started.Recall.Count != 1 || !strings.Contains(started.Recall.Text, "Prefers tabs over spaces.") {
		t.Fatalf("start recall = %+v, want the saved memory", started.Recall)
	}

	// The /llm edge keeps the id for the caller only.
	verifier := NewExecutionAttributionVerifier(pool).WithLocalWorkPolicy(policy)
	verifyWith := func(project, userID, tokenID, clientID string, want bool) {
		t.Helper()
		got, err := verifier.VerifyExecution(ctx, project, userID, tokenID, clientID, started.ExecutionID)
		if err != nil || got != want {
			t.Fatalf("VerifyExecution(%s, %s, %s, %q) = %v, %v; want %v", project, userID, tokenID, clientID, got, err, want)
		}
	}
	assertVerified := func(project, userID string, want bool) {
		t.Helper()
		verifyWith(project, userID, "00000000-0000-0000-0000-000000000077", "ai.elitea.desktop", want)
	}
	assertVerified(localTurnProject.String(), user.String(), true)
	assertVerified(localTurnProject.String(), stranger.String(), false)
	// Only the credential family that started the turn: not another device
	// of the same user, not one of their PATs, not a principal without one.
	verifyWith(localTurnProject.String(), user.String(), "78", "ai.elitea.desktop", false)
	verifyWith(localTurnProject.String(), user.String(), "00000000-0000-0000-0000-000000000077", "", false)
	verifyWith(localTurnProject.String(), user.String(), "", "", false)

	// Turning local work off stops a turn already started: /llm no longer
	// attributes it, and the commit is refused until the policy is back.
	policy.allowed = false
	assertVerified(localTurnProject.String(), user.String(), false)
	if _, err := service.Commit(ctx, localturn.CommitRequest{
		ProjectID: localTurnProject, ActorUserID: user, Credential: desktop, ExecutionID: started.ExecutionID,
		UserMessage: "Fix the failing test", AssistantMessage: "x",
	}); !errors.Is(err, localturn.ErrLocalWorkDisabled) {
		t.Fatalf("commit with local work off = %v, want ErrLocalWorkDisabled", err)
	}
	// A verifier built without a policy never attributes a local turn.
	if got, err := NewExecutionAttributionVerifier(pool).VerifyExecution(ctx, localTurnProject.String(), user.String(), "00000000-0000-0000-0000-000000000077", "ai.elitea.desktop", started.ExecutionID); err != nil || got {
		t.Fatalf("policy-less verifier = %v, %v; want false", got, err)
	}
	policy.allowed = true
	assertVerified(localTurnProject.String(), user.String(), true)

	// The same question from another device of the user is a conflict, not a
	// replay of this device's turn.
	otherDevice := start
	otherDevice.TokenID = "78"
	if _, err := service.Start(ctx, otherDevice); !errors.Is(err, localturn.ErrConflict) {
		t.Fatalf("a start from another device = %v, want ErrConflict", err)
	}
	// A retried start replays the same execution, with a fresh recall.
	replayed, err := service.Start(ctx, start)
	if err != nil || replayed.Created || replayed.ExecutionID != started.ExecutionID ||
		replayed.ResponseMessageID != started.ResponseMessageID {
		t.Fatalf("replayed start = %+v, %v; want the same execution, not created", replayed, err)
	}

	// A web client's delta cursor, taken before the commit.
	conversations := NewConversationsRepo(pool)
	before, err := conversations.ListMessageChanges(ctx, localTurnProject.String(), fixture.conversationUUID, "", 100)
	if err != nil {
		t.Fatalf("full sync: %v", err)
	}
	if len(before.Items) != 0 {
		t.Fatalf("a started turn wrote %d messages; the start writes none", len(before.Items))
	}

	exitCode := 1
	commit := localturn.CommitRequest{
		ProjectID: localTurnProject, ActorUserID: user, Credential: desktop, ExecutionID: started.ExecutionID,
		UserMessage:      "Fix the failing test",
		AssistantMessage: "Fixed: the assertion compared the wrong field.",
		ToolCalls: json.RawMessage(`{"run-1": {"run_id": "run-1", "tool_name": "shell",
			"tool_inputs": {"command": "cargo test"}, "tool_output": "1 failed",
			"timestamp_start": "2026-10-08T10:00:00Z", "timestamp_finish": "2026-10-08T10:00:05Z"},
			"run-2": {"run_id": "run-2", "tool_name": "computer_type",
			"tool_inputs": {"bundle_id": "com.apple.TextEdit", "text_chars": 6, "text_digest": "sha256:ab"},
			"tool_output": "{\"status\":\"ok\"}",
			"timestamp_start": "2026-10-08T10:00:06Z", "timestamp_finish": "2026-10-08T10:00:07Z",
			"computer_step": {"v": 1, "tool": "computer_type", "outcome": "ok", "bundle_id": "com.apple.textedit",
				"window_title": "Notes", "action": "type", "ref": "e4",
				"text": {"chars": 6, "digest": "sha256:ab", "value": "secret"}, "typed": "secret"}}}`),
		ThinkingSteps: []json.RawMessage{json.RawMessage(`{"type": "thinking", "thinking": "look at the test",
			"timestamp_start": "2026-10-08T09:59:59Z"}`)},
		HITLExchanges: []localturn.HITLExchange{{
			InterruptID: "approve-1", Kind: "command_approval", ToolRunID: "run-1",
			Prompt: "Run cargo test?", Decision: "approve",
		}},
		Report: localturn.LocalWorkReport{
			SandboxMode: "workspace-write", Enforcement: "full",
			Commands: []localturn.CommandRecord{{Command: "cargo test", ExitCode: &exitCode}},
			Paths:    []string{"src/lib.rs"},
		},
		AuditRoute: "/commit",
	}
	// Only the owner may commit.
	stolen := commit
	stolen.ActorUserID = stranger
	if _, err := service.Commit(ctx, stolen); !errors.Is(err, localturn.ErrNotFound) {
		t.Fatalf("a stranger's commit = %v, want ErrNotFound", err)
	}
	// Only the credential family that started it: the same user's other
	// device or PAT is refused like a stranger.
	for _, other := range []localturn.Credential{
		{TokenID: "00000000-0000-0000-0000-000000000078", NativeClientID: "ai.elitea.desktop"}, {TokenID: "00000000-0000-0000-0000-000000000077"}, {TokenID: "00000000-0000-0000-0000-000000000099"},
	} {
		foreign := commit
		foreign.Credential = other
		if _, err := service.Commit(ctx, foreign); !errors.Is(err, localturn.ErrNotFound) {
			t.Fatalf("a commit with credential %+v = %v, want ErrNotFound", other, err)
		}
	}

	committed, err := service.Commit(ctx, commit)
	if err != nil {
		t.Fatalf("commit: %v", err)
	}
	if !committed.Created || committed.QuestionMessageID != questionID ||
		committed.ResponseMessageID != started.ResponseMessageID || committed.MemoriesUsed != 1 {
		t.Fatalf("commit = %+v", committed)
	}

	// Idempotent: the same body replays; a different body is refused.
	again, err := service.Commit(ctx, commit)
	if err != nil || again.Created || again.ResponseMessageID != committed.ResponseMessageID {
		t.Fatalf("retried commit = %+v, %v; want a replay", again, err)
	}
	changed := commit
	changed.AssistantMessage = "Something else."
	if _, err := service.Commit(ctx, changed); !errors.Is(err, localturn.ErrAlreadyCommitted) {
		t.Fatalf("a different second commit = %v, want ErrAlreadyCommitted", err)
	}
	if _, err := service.Start(ctx, start); !errors.Is(err, localturn.ErrAlreadyCommitted) {
		t.Fatalf("a start after the commit = %v, want ErrAlreadyCommitted", err)
	}
	if _, err := repo.ScreenshotTurn(ctx, localTurnProject, user, started.ExecutionID, desktop); !errors.Is(err, localturn.ErrAlreadyCommitted) {
		t.Fatalf("a screenshot after the commit = %v, want ErrAlreadyCommitted", err)
	}

	// The delta surfaces both messages to another client.
	after, err := conversations.ListMessageChanges(ctx, localTurnProject.String(), fixture.conversationUUID, before.NextCursor, 100)
	if err != nil {
		t.Fatalf("delta after commit: %v", err)
	}
	byUUID := map[string]map[string]any{}
	contents := map[string]string{}
	for _, item := range after.Items {
		byUUID[item.UUID] = item.Metadata
		contents[item.UUID] = item.Content
	}
	if len(byUUID) != 2 || contents[questionID] != "Fix the failing test" ||
		contents[started.ResponseMessageID] != "Fixed: the assertion compared the wrong field." {
		t.Fatalf("delta after commit = %+v, want the question and the answer", after.Items)
	}

	var questionMeta, responseMeta []byte
	if err := pool.QueryRow(ctx, `SELECT meta FROM p_00000000000040008000000000000001.chat_message_group WHERE id = $1::uuid`, questionID).Scan(&questionMeta); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT meta FROM p_00000000000040008000000000000001.chat_message_group WHERE id = $1::uuid`, started.ResponseMessageID).Scan(&responseMeta); err != nil {
		t.Fatal(err)
	}
	var response map[string]any
	_ = json.Unmarshal(responseMeta, &response)
	if !strings.Contains(string(questionMeta), `"executed_by": "desktop"`) || response["executed_by"] != "desktop" {
		t.Fatalf("executed_by missing: question %s, answer %s", questionMeta, responseMeta)
	}
	if response["memories_used"] != float64(1) {
		t.Fatalf("answer meta memories_used = %v, want 1 (%s)", response["memories_used"], responseMeta)
	}
	if ids, _ := response["resolved_hitl_interrupt_ids"].([]any); len(ids) != 1 || ids[0] != "approve-1" {
		t.Fatalf("answer meta resolved_hitl_interrupt_ids = %v", response["resolved_hitl_interrupt_ids"])
	}
	var toolSteps, thinkingSteps int
	if err := pool.QueryRow(ctx, `
SELECT count(*) FILTER (WHERE s.kind = 'tool_call' AND s.tool_name = 'shell' AND s.tool_output = '1 failed'),
       count(*) FILTER (WHERE s.kind = 'thinking_step')
FROM p_00000000000040008000000000000001.chat_message_trace_step s JOIN p_00000000000040008000000000000001.chat_message_group g ON g.id = s.message_group_id
WHERE g.id = $1::uuid`, started.ResponseMessageID).Scan(&toolSteps, &thinkingSteps); err != nil {
		t.Fatal(err)
	}
	if toolSteps != 1 || thinkingSteps != 1 {
		t.Fatalf("trace rows = %d tool, %d thinking; want 1 and 1", toolSteps, thinkingSteps)
	}

	// The computer call is an ADR-0042 step record of the turn (ADR-0047
	// decision 9), written once although the commit was retried; no typed
	// text reaches it, even when a client sends some.
	var (
		stepCount int
		summary   string
		name      string
	)
	if err := pool.QueryRow(ctx, `
SELECT count(*), max(summary::text), max(name)
FROM elitea_runtime.run_steps WHERE run_id = $1::text AND kind = 'tool_call'`, started.ExecutionID).Scan(&stepCount, &summary, &name); err != nil {
		t.Fatal(err)
	}
	if stepCount != 1 || name != "computer_type" || !strings.Contains(summary, `"window_title": "Notes"`) ||
		!strings.Contains(summary, `"chars": 6`) || strings.Contains(summary, "secret") {
		t.Fatalf("computer step records = %d (%s %s), want one without the typed text", stepCount, name, summary)
	}

	// The commit's audit names what the client reported.
	if len(recorder.events) != 2 || !strings.Contains(recorder.events[1].Action, "cargo test") ||
		!strings.Contains(recorder.events[1].Action, "src/lib.rs") || recorder.events[1].EntityName != started.ExecutionID {
		t.Fatalf("audit events = %+v, want start + commit with the report", recorder.events)
	}
}

// TestPostgresLocalTurnExpiresLikeAnAbandonedRun: a turn past its deadline is
// no longer live for /llm and cannot be committed.
func TestPostgresLocalTurnExpiresLikeAnAbandonedRun(t *testing.T) {
	pool := newLocalTurnPool(t)
	ctx := context.Background()
	var user = objectids.UserIDFromTestNumber(4511)
	var conversationID objectids.ConversationID
	var conversationUUID string
	if err := pool.QueryRow(ctx, `
INSERT INTO p_00000000000040008000000000000001.chat_conversations (id, name, author_id, source, created_at)
VALUES (gen_random_uuid(), 'expiring', $1, 'elitea', now() AT TIME ZONE 'UTC') RETURNING id, id::text`, user).
		Scan(&conversationID, &conversationUUID); err != nil {
		t.Fatal(err)
	}
	for _, seed := range []string{`('user', '{"id": "00000000-0000-0000-0000-000000004511"}')`, `('dummy', '{}')`} {
		if _, err := pool.Exec(ctx, `
WITH p AS (
    INSERT INTO p_00000000000040008000000000000001.chat_participants (id, entity_name, entity_meta, meta)
    SELECT gen_random_uuid(), v.name, v.meta::jsonb, '{}'::json FROM (VALUES `+seed+`) AS v(name, meta)
    RETURNING id
)
INSERT INTO p_00000000000040008000000000000001.chat_participant_mapping (conversation_id, participant_id, created_at) SELECT $1, id, now() AT TIME ZONE 'UTC' FROM p`, conversationID); err != nil {
			t.Fatal(err)
		}
	}
	service, err := localturn.NewService(NewLocalTurnsRepo(pool), &localTurnPolicy{allowed: true},
		NewMemoriesRepo(pool), &localTurnAudit{},
		func() (string, error) { return "abcdefabcdefabcdefabcdefabcdef01", nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	started, err := service.Start(ctx, localturn.StartRequest{
		ProjectID: localTurnProject, ActorUserID: user, TokenID: "00000000-0000-0000-0000-000000000078", ConversationUUID: conversationUUID,
		QuestionID: "11111111-2222-4333-8444-555555555555", UserInput: "hello",
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if time.Until(started.ExpiresAt) < 23*time.Hour {
		t.Fatalf("expires_at = %v, want the 24 h cloud agent deadline", started.ExpiresAt)
	}
	if _, err := pool.Exec(ctx, `
UPDATE elitea_runtime.local_turn_executions
SET started_at = now() - interval '25 hours', expires_at = now() - interval '1 hour'
WHERE execution_id = $1`, started.ExecutionID); err != nil {
		t.Fatal(err)
	}
	live, err := NewExecutionAttributionVerifier(pool).WithLocalWorkPolicy(&localTurnPolicy{allowed: true}).VerifyExecution(ctx, localTurnProject.String(), "4511", "78", "", started.ExecutionID)
	if err != nil || live {
		t.Fatalf("an expired local turn verified as live (%v, %v)", live, err)
	}
	if _, err := service.Commit(ctx, localturn.CommitRequest{
		ProjectID: localTurnProject, ActorUserID: user, Credential: localturn.Credential{TokenID: "00000000-0000-0000-0000-000000000078"}, ExecutionID: started.ExecutionID,
		UserMessage: "hello", AssistantMessage: "hi",
	}); !errors.Is(err, localturn.ErrExpired) {
		t.Fatalf("commit after the deadline = %v, want ErrExpired", err)
	}
	var messages int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM p_00000000000040008000000000000001.chat_message_group WHERE conversation_id = $1`, conversationID).Scan(&messages); err != nil || messages != 0 {
		t.Fatalf("an expired commit wrote %d messages (%v)", messages, err)
	}
}

// TestPostgresLocalTurnMemorySavedDuringTurnIsRecalledNextTurn: the next-turn
// guarantee holds across a local turn. A memory saved (through the cloud
// memory API) while turn N runs is newer than turn N's START, which is the
// recall's previous-turn boundary for a local turn, so turn N+1 reserves it
// even though it shares no word with the input and eight older memories
// outrank it. The commit itself dates turn N's messages after everything the
// conversation held when it was written, so they are not misordered.
func TestPostgresLocalTurnMemorySavedDuringTurnIsRecalledNextTurn(t *testing.T) {
	pool := newLocalTurnPool(t)
	ctx := context.Background()
	var user = objectids.UserIDFromTestNumber(4521)
	var conversationID objectids.ConversationID
	var conversationUUID string
	if err := pool.QueryRow(ctx, `
INSERT INTO p_00000000000040008000000000000001.chat_conversations (id, name, author_id, source, created_at)
VALUES (gen_random_uuid(), 'memory across turns', $1, 'elitea', now() AT TIME ZONE 'UTC') RETURNING id, id::text`, user).
		Scan(&conversationID, &conversationUUID); err != nil {
		t.Fatal(err)
	}
	for _, seed := range []string{`('user', '{"id": "00000000-0000-0000-0000-000000004521"}')`, `('dummy', '{}')`} {
		if _, err := pool.Exec(ctx, `
WITH p AS (
    INSERT INTO p_00000000000040008000000000000001.chat_participants (id, entity_name, entity_meta, meta)
    SELECT gen_random_uuid(), v.name, v.meta::jsonb, '{}'::json FROM (VALUES `+seed+`) AS v(name, meta)
    RETURNING id
)
INSERT INTO p_00000000000040008000000000000001.chat_participant_mapping (conversation_id, participant_id, created_at) SELECT $1, id, now() AT TIME ZONE 'UTC' FROM p`, conversationID); err != nil {
			t.Fatal(err)
		}
	}
	memoriesRepo := NewMemoriesRepo(pool)
	long := strings.Repeat("restaurant dinner booking preference detail ", 7)
	for i := 0; i < 8; i++ {
		created, err := memoriesRepo.Create(ctx, localTurnProject.String(), user.String(), memories.MemoryEntry{
			Content: strconv.Itoa(i) + " " + long, Enabled: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `
UPDATE p_00000000000040008000000000000001.personal_memory_entries SET created_at = now() - make_interval(mins => $2) WHERE id = $1::uuid`,
			created.ID, 120-i); err != nil {
			t.Fatal(err)
		}
	}
	ids := 0
	service, err := localturn.NewService(NewLocalTurnsRepo(pool), &localTurnPolicy{allowed: true},
		memoriesRepo, &localTurnAudit{},
		func() (string, error) {
			ids++
			return strings.Repeat("0", 31) + strconv.Itoa(ids), nil
		}, nil)
	if err != nil {
		t.Fatal(err)
	}
	const input = "Book a restaurant for dinner, same preference as before."
	first, err := service.Start(ctx, localturn.StartRequest{
		ProjectID: localTurnProject, ActorUserID: user, TokenID: "00000000-0000-0000-0000-000000000079", ConversationUUID: conversationUUID,
		QuestionID: "21111111-2222-4333-8444-555555555555", UserInput: input,
	})
	if err != nil {
		t.Fatalf("start turn N: %v", err)
	}
	// Saved while turn N runs, from the web; no word in common with the input.
	fresh, err := memoriesRepo.Create(ctx, localTurnProject.String(), user.String(), memories.MemoryEntry{
		Content: "Prefers dark mode in every editor.", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Another message lands in the conversation while turn N runs (another
	// participant, or a cloud turn on the web).
	var dummyID objectids.ParticipantID
	if err := pool.QueryRow(ctx, `
SELECT p.id FROM p_00000000000040008000000000000001.chat_participants p JOIN p_00000000000040008000000000000001.chat_participant_mapping m ON m.participant_id = p.id
WHERE m.conversation_id = $1 AND p.entity_name = 'dummy'`, conversationID).Scan(&dummyID); err != nil {
		t.Fatal(err)
	}
	var during time.Time
	if err := pool.QueryRow(ctx, `
INSERT INTO p_00000000000040008000000000000001.chat_message_group (id, author_participant_id, conversation_id, meta, is_streaming, created_at)
VALUES (gen_random_uuid(), $1, $2, '{}'::jsonb, FALSE, (clock_timestamp() AT TIME ZONE 'UTC') + interval '2 seconds')
RETURNING created_at`, dummyID, conversationID).Scan(&during); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Commit(ctx, localturn.CommitRequest{
		ProjectID: localTurnProject, ActorUserID: user, Credential: localturn.Credential{TokenID: "00000000-0000-0000-0000-000000000079"}, ExecutionID: first.ExecutionID,
		UserMessage: input, AssistantMessage: "Booked.",
	}); err != nil {
		t.Fatalf("commit turn N: %v", err)
	}
	// The committed turn is ordered AFTER everything the conversation held,
	// the message written while it ran included: question, then answer.
	var questionAt, answerAt time.Time
	if err := pool.QueryRow(ctx, `
SELECT q.created_at, a.created_at FROM p_00000000000040008000000000000001.chat_message_group q, p_00000000000040008000000000000001.chat_message_group a
WHERE q.id = $1::uuid AND a.id = $2::uuid`, "21111111-2222-4333-8444-555555555555", first.ResponseMessageID).
		Scan(&questionAt, &answerAt); err != nil {
		t.Fatal(err)
	}
	if !questionAt.After(during) || !answerAt.After(questionAt) {
		t.Fatalf("order: message during the turn %v, question %v, answer %v; want during < question < answer",
			during, questionAt, answerAt)
	}
	second, err := service.Start(ctx, localturn.StartRequest{
		ProjectID: localTurnProject, ActorUserID: user, TokenID: "00000000-0000-0000-0000-000000000079", ConversationUUID: conversationUUID,
		QuestionID: "31111111-2222-4333-8444-555555555555", UserInput: input,
	})
	if err != nil {
		t.Fatalf("start turn N+1: %v", err)
	}
	if !strings.Contains(second.Recall.Text, "Prefers dark mode in every editor.") ||
		!containsRecallID(second.Recall.IDs, fresh.ID) {
		t.Fatalf("turn N+1 recall = %+v, want the memory saved during turn N", second.Recall)
	}
}

// ReadLocalTurnBinding names the agent version a remote toolkit call borrows
// its authority from: the answering participant's application and mapped
// version, only for the caller, and 0/0 for a model turn.
func TestPostgresLocalTurnBindingNamesTheTurnsAgent(t *testing.T) {
	pool := newLocalTurnPool(t)
	ctx := context.Background()
	var user = objectids.UserIDFromTestNumber(4511)
	repo := NewLocalTurnsRepo(pool)

	var conversationID objectids.ConversationID
	var conversationUUID string
	if err := pool.QueryRow(ctx, `
INSERT INTO p_00000000000040008000000000000001.chat_conversations (id, name, author_id, source, created_at)
VALUES (gen_random_uuid(), 'binding', $1, 'elitea', now() AT TIME ZONE 'UTC')
RETURNING id, id::text`, user).Scan(&conversationID, &conversationUUID); err != nil {
		t.Fatalf("seed conversation: %v", err)
	}
	participants := map[string]objectids.ParticipantID{}
	for _, participant := range []struct {
		key, entity, meta, settings string
	}{
		{"user", "user", `{"id": "00000000-0000-0000-0000-000000004511"}`, `{}`},
		{"agent", "application", `{"id": "00000000-0000-0000-0000-000000000005", "project_id": "00000000-0000-4000-8000-000000000001"}`, `{"version_id": "00000000-0000-0000-0000-000000000006"}`},
		{"foreign", "application", `{"id": "00000000-0000-0000-0000-000000000005", "project_id": "00000000-0000-0000-0000-000000000002"}`, `{"version_id": "00000000-0000-0000-0000-000000000006"}`},
		{"dummy", "dummy", `{}`, `{}`},
	} {
		var id objectids.ParticipantID
		if err := pool.QueryRow(ctx, `
INSERT INTO p_00000000000040008000000000000001.chat_participants (id, entity_name, entity_meta, meta)
VALUES (gen_random_uuid(), $1, $2::jsonb, '{}'::json) RETURNING id`, participant.entity, participant.meta).Scan(&id); err != nil {
			t.Fatalf("seed participant: %v", err)
		}
		if _, err := pool.Exec(ctx, `
INSERT INTO p_00000000000040008000000000000001.chat_participant_mapping (conversation_id, participant_id, entity_settings, created_at) VALUES ($1, $2, $3::jsonb, now() AT TIME ZONE 'UTC')`,
			conversationID, id, participant.settings); err != nil {
			t.Fatalf("map participant: %v", err)
		}
		participants[participant.key] = id
	}

	start := func(executionID, questionID string, participant objectids.ParticipantID) {
		t.Helper()
		if _, err := repo.StartLocalTurn(ctx, localturn.StartRecord{
			ExecutionID: executionID, ProjectID: localTurnProject, ActorUserID: user, TokenID: "00000000-0000-0000-0000-000000000077",
			ConversationUUID: conversationUUID, QuestionID: questionID,
			ResponseMessageID: localturn.ResponseMessageID(questionID), ParticipantID: participant,
			TTL: time.Hour,
		}); err != nil {
			t.Fatalf("start %s: %v", executionID, err)
		}
	}
	agentTurn := strings.Repeat("1", 32)
	foreignTurn := strings.Repeat("2", 32)
	modelTurn := strings.Repeat("3", 32)
	start(agentTurn, "11111111-1111-4111-8111-111111111111", participants["agent"])
	start(foreignTurn, "22222222-2222-4222-8222-222222222222", participants["foreign"])
	start(modelTurn, "33333333-3333-4333-8333-333333333333", objectids.ParticipantID{})

	binding, err := repo.ReadLocalTurnBinding(ctx, localTurnProject, user, agentTurn)
	if err != nil || binding != (localturn.StoredBinding{ApplicationID: objectids.ApplicationIDFromTestNumber(5), VersionID: objectids.ApplicationVersionIDFromTestNumber(6), Credential: localturn.Credential{TokenID: "00000000-0000-0000-0000-000000000077"}, Executor: localturn.ExecutorLocal}) {
		t.Fatalf("agent turn binding = %+v, %v", binding, err)
	}
	// The version is PINNED at start: switching the participant to another
	// version mid-turn does not change what the running turn is bound to.
	if _, err := pool.Exec(ctx, `
UPDATE p_00000000000040008000000000000001.chat_participant_mapping SET entity_settings = '{"version_id": "00000000-0000-0000-0000-000000000009"}'::jsonb
WHERE conversation_id = $1 AND participant_id = $2`, conversationID, participants["agent"]); err != nil {
		t.Fatal(err)
	}
	if binding, err := repo.ReadLocalTurnBinding(ctx, localTurnProject, user, agentTurn); err != nil ||
		binding != (localturn.StoredBinding{ApplicationID: objectids.ApplicationIDFromTestNumber(5), VersionID: objectids.ApplicationVersionIDFromTestNumber(6), Credential: localturn.Credential{TokenID: "00000000-0000-0000-0000-000000000077"}, Executor: localturn.ExecutorLocal}) {
		t.Fatalf("binding after a mid-turn version switch = %+v, %v; want the pinned version 6", binding, err)
	}
	// A turn started after the switch runs the new version.
	switched := strings.Repeat("4", 32)
	start(switched, "44444444-4444-4444-8444-444444444444", participants["agent"])
	if binding, err := repo.ReadLocalTurnBinding(ctx, localTurnProject, user, switched); err != nil ||
		binding != (localturn.StoredBinding{ApplicationID: objectids.ApplicationIDFromTestNumber(5), VersionID: objectids.ApplicationVersionIDFromTestNumber(9), Credential: localturn.Credential{TokenID: "00000000-0000-0000-0000-000000000077"}, Executor: localturn.ExecutorLocal}) {
		t.Fatalf("binding of a turn started after the switch = %+v, %v", binding, err)
	}
	for name, id := range map[string]string{"catalogue agent": foreignTurn, "model": modelTurn} {
		binding, err := repo.ReadLocalTurnBinding(ctx, localTurnProject, user, id)
		if err != nil || binding != (localturn.StoredBinding{Credential: localturn.Credential{TokenID: "00000000-0000-0000-0000-000000000077"}, Executor: localturn.ExecutorLocal}) {
			t.Fatalf("%s turn binding = %+v, %v; want no agent", name, binding, err)
		}
	}
	if _, err := repo.ReadLocalTurnBinding(ctx, localTurnProject, objectids.UserIDFromTestNumber(987651), agentTurn); !errors.Is(err, localturn.ErrNotFound) {
		t.Fatalf("another caller's turn = %v, want ErrNotFound", err)
	}
	if _, err := repo.ReadLocalTurnBinding(ctx, objectids.ProjectIDFromTestNumber(2), user, agentTurn); err == nil {
		t.Fatal("the turn read from another project must not be found")
	}
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.local_turn_executions SET committed_at = now(), commit_digest = sha256(''::bytea) WHERE execution_id = $1`, agentTurn); err != nil {
		t.Fatal(err)
	}
	if binding, err := repo.ReadLocalTurnBinding(ctx, localTurnProject, user, agentTurn); err != nil || !binding.Committed {
		t.Fatalf("committed binding = %+v, %v", binding, err)
	}
}

// A sensitive call's confirmation is consumed once per call: the ledger
// accepts only the call's next interrupt id, accepts a repeat of the request
// that consumed it, refuses it to any other request, and goes with its turn.
func TestPostgresLocalTurnConfirmationIsSingleUse(t *testing.T) {
	pool := newLocalTurnPool(t)
	ctx := context.Background()
	var user = objectids.UserIDFromTestNumber(4531)
	repo := NewLocalTurnsRepo(pool)
	var conversationID objectids.ConversationID
	var conversationUUID string
	if err := pool.QueryRow(ctx, `
INSERT INTO p_00000000000040008000000000000001.chat_conversations (id, name, author_id, source, created_at)
VALUES (gen_random_uuid(), 'confirmations', $1, 'elitea', now() AT TIME ZONE 'UTC') RETURNING id, id::text`, user).
		Scan(&conversationID, &conversationUUID); err != nil {
		t.Fatal(err)
	}
	for _, seed := range []string{`('user', '{"id": "00000000-0000-0000-0000-000000004531"}')`, `('dummy', '{}')`} {
		if _, err := pool.Exec(ctx, `
WITH p AS (
    INSERT INTO p_00000000000040008000000000000001.chat_participants (id, entity_name, entity_meta, meta)
    SELECT gen_random_uuid(), v.name, v.meta::jsonb, '{}'::json FROM (VALUES `+seed+`) AS v(name, meta)
    RETURNING id
)
INSERT INTO p_00000000000040008000000000000001.chat_participant_mapping (conversation_id, participant_id, created_at) SELECT $1, id, now() AT TIME ZONE 'UTC' FROM p`, conversationID); err != nil {
			t.Fatal(err)
		}
	}
	execution := strings.Repeat("5", 32)
	if _, err := repo.StartLocalTurn(ctx, localturn.StartRecord{
		ExecutionID: execution, ProjectID: localTurnProject, ActorUserID: user, TokenID: "00000000-0000-0000-0000-000000000090",
		ConversationUUID: conversationUUID, QuestionID: "55555555-5555-4555-8555-555555555555",
		ResponseMessageID: localturn.ResponseMessageID("55555555-5555-4555-8555-555555555555"), TTL: time.Hour,
	}); err != nil {
		t.Fatal(err)
	}
	call := localturn.ConfirmationCall{ExecutionID: execution, ToolkitID: objectids.ToolkitIDFromTestNumber(61), ApplicationID: objectids.ApplicationIDFromTestNumber(11), VersionID: objectids.ApplicationVersionIDFromTestNumber(12),
		ToolName: "delete_file", ArgumentsSHA256: strings.Repeat("a", 64)}.Digest()
	other := localturn.ConfirmationCall{ExecutionID: execution, ToolkitID: objectids.ToolkitIDFromTestNumber(61), ApplicationID: objectids.ApplicationIDFromTestNumber(11), VersionID: objectids.ApplicationVersionIDFromTestNumber(12),
		ToolName: "delete_file", ArgumentsSHA256: strings.Repeat("b", 64)}.Digest()

	first, err := repo.NextConfirmationInterruptID(ctx, execution, call)
	if err != nil || first != localturn.ConfirmationInterruptID(call, 0) {
		t.Fatalf("first interrupt = %q, %v", first, err)
	}
	// The 409 confirmation_required is the pause row of the approval
	// ledger (ADR-0041 decision 5); a repeat is a no-op.
	ledgerCall := localturn.ConfirmationLedgerCall{ToolName: "delete_file", ToolkitName: "files",
		ToolkitType: "filesystem", ArgumentsSHA256: strings.Repeat("a", 64)}
	for range 2 {
		if err := repo.RecordConfirmationPause(ctx, execution, first, ledgerCall); err != nil {
			t.Fatal(err)
		}
	}
	consume := func(digest, interrupt, key string) localturn.ConfirmationOutcome {
		t.Helper()
		outcome, err := repo.ConsumeConfirmation(ctx, localturn.ConfirmationClaim{
			ExecutionID: execution, CallDigest: digest, InterruptID: interrupt, IdempotencyKey: key, Fresh: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		return outcome
	}
	// Another call's arguments cannot use this call's id.
	if outcome := consume(other, first, "k1"); outcome.Accepted || outcome.NextInterruptID != localturn.ConfirmationInterruptID(other, 0) {
		t.Fatalf("another call with this id = %+v", outcome)
	}
	if outcome := consume(call, first, "k1"); !outcome.Accepted {
		t.Fatalf("the bound confirmation = %+v", outcome)
	}
	// The consuming request repeated is accepted; another request is not.
	if outcome := consume(call, first, "k1"); !outcome.Accepted {
		t.Fatalf("the consuming request retried = %+v", outcome)
	}
	second := localturn.ConfirmationInterruptID(call, 1)
	if outcome := consume(call, first, "k2"); outcome.Accepted || outcome.NextInterruptID != second {
		t.Fatalf("a reused confirmation = %+v, want the next id", outcome)
	}
	if next, err := repo.NextConfirmationInterruptID(ctx, execution, call); err != nil || next != second {
		t.Fatalf("next interrupt after one use = %q, %v", next, err)
	}
	// A stale approval is not consumed; the consuming request repeated is
	// accepted even once its approval is stale.
	stale, err := repo.ConsumeConfirmation(ctx, localturn.ConfirmationClaim{
		ExecutionID: execution, CallDigest: call, InterruptID: second, IdempotencyKey: "k2"})
	if err != nil || stale.Accepted || stale.NextInterruptID != second {
		t.Fatalf("a stale confirmation = %+v, %v", stale, err)
	}
	if outcome := consume(call, second, "k2"); !outcome.Accepted {
		t.Fatalf("the next confirmation = %+v", outcome)
	}
	if repeat, err := repo.ConsumeConfirmation(ctx, localturn.ConfirmationClaim{
		ExecutionID: execution, CallDigest: call, InterruptID: second, IdempotencyKey: "k2"}); err != nil || !repeat.Accepted {
		t.Fatalf("the consuming request repeated with a stale approval = %+v, %v", repeat, err)
	}
	if _, err := repo.ConsumeConfirmation(ctx, localturn.ConfirmationClaim{
		ExecutionID: strings.Repeat("6", 32), CallDigest: call, InterruptID: first, IdempotencyKey: "k1",
	}); !errors.Is(err, localturn.ErrNotFound) {
		t.Fatalf("a confirmation for no turn = %v, want ErrNotFound", err)
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.local_turn_confirmations WHERE execution_id = $1`, execution).Scan(&rows); err != nil || rows != 2 {
		t.Fatalf("consumed rows = %d (%v), want 2", rows, err)
	}
	// Each consumed confirmation is one approved decision row of the
	// desktop path, by the turn's user, with the arguments' digest only (the
	// first answers the recorded pause and takes its call).
	ledger := readApprovalLedger(t, pool, execution)
	if got := ledgerOutcomes(ledger); !slices.Equal(got, []string{"pause:paused", "decision:approved", "decision:approved"}) {
		t.Fatalf("ledger = %v", got)
	}
	for _, row := range ledger[:2] {
		if row.Path != "desktop" || row.ToolName != "delete_file" || row.Digest != "sha256:"+strings.Repeat("a", 64) {
			t.Fatalf("ledger row = %+v", row)
		}
	}
	for _, row := range ledger[1:] {
		if row.Path != "desktop" || row.ActorUserID == nil || *row.ActorUserID != user {
			t.Fatalf("decision actor = %+v", row)
		}
	}
	assertApprovalAuditOf(t, pool, localTurnProject.String(), ledger)
}
