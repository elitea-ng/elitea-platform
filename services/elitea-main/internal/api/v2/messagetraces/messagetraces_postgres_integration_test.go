package messagetraces_test

// Issue 253 acceptance for the two chat trace reads.
//
// The rows are planted in a real tenant schema and every case asserts WHICH
// rows came back and in WHAT ORDER, because a 200 with the wrong rows is the
// failure this repo keeps shipping (#128). In particular:
//
//   - the listing is checked to EXCLUDE a blank thinking step and a step from
//     another conversation, and to order by (started_at, id) with a null
//     timestamp last — an implementation that returned the table in insertion
//     order passes a status check and fails here;
//   - the listing is checked to omit the heavy columns entirely, which is the
//     reason the endpoint is split in two;
//   - the detail read is checked to 404 when the step id is real but belongs to
//     a DIFFERENT message group, which is the whole of its access scoping;
//   - `total` is checked to be null unless asked for, so "not counted" and
//     "counted zero" stay distinguishable.

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/messagetraces"
)

var (
	traceProjectID = objectids.ProjectIDFromTestNumber(41)
	// The conversation under test; number 2 of the seed must never leak into it.
	traceConversationID = objectids.ConversationIDFromTestNumber(1)
)

var traceBase = time.Date(2026, 8, 12, 9, 0, 0, 0, time.UTC)

/* ── harness ───────────────────────────────────────────────────────────── */

func tracesRouter(pool *pgxpool.Pool) chi.Router {
	traces := handler.NewHandler(pool)
	router := chi.NewRouter()
	router.Get("/message_traces/prompt_lib/{projectID}/{conversationID}", traces.List)
	router.Get("/message_trace/prompt_lib/{projectID}/{stepID}", traces.Get)
	return router
}

func tracesDo(t *testing.T, router chi.Router, target string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, target, nil))
	return recorder
}

func decodeTraces(t *testing.T, recorder *httptest.ResponseRecorder, want int) map[string]any {
	t.Helper()
	if recorder.Code != want {
		t.Fatalf("status = %d, want %d (body %s)", recorder.Code, want, recorder.Body.String())
	}
	decoder := json.NewDecoder(recorder.Body)
	decoder.UseNumber()
	payload := map[string]any{}
	if err := decoder.Decode(&payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return payload
}

// stepIDs is the assertion that carries the ordering: a slice, not a set.
func stepIDs(t *testing.T, payload map[string]any) []string {
	t.Helper()
	rows, ok := payload["rows"].([]any)
	if !ok {
		t.Fatalf("rows missing from %v", payload)
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, fmt.Sprint(row.(map[string]any)["id"]))
	}
	return ids
}

func newTracesPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	const environment = "ELITEA_TEST_DATABASE_URL"
	databaseURL := testpg.DSN(os.Getenv(environment))
	if databaseURL == "" {
		t.Skipf("set %s to run the PostgreSQL service-integration test", environment)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	adminConfig, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatalf("parse %s: %v", environment, err)
	}
	adminConfig.MaxConns = 2
	adminPool, err := pgxpool.NewWithConfig(ctx, adminConfig)
	if err != nil {
		t.Fatalf("open PostgreSQL admin pool: %v", err)
	}
	if err := adminPool.Ping(ctx); err != nil {
		adminPool.Close()
		t.Fatalf("ping PostgreSQL: %v", err)
	}

	databaseName := fmt.Sprintf("elitea_traces_it_%d_%d", os.Getpid(), time.Now().UnixNano())
	quotedDatabase := pgx.Identifier{databaseName}.Sanitize()
	if _, err := adminPool.Exec(ctx, "CREATE DATABASE "+quotedDatabase); err != nil {
		adminPool.Close()
		t.Fatalf("create isolated PostgreSQL integration database: %v", err)
	}

	testConfig := adminConfig.Copy()
	testConfig.ConnConfig.Database = databaseName
	testConfig.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, testConfig)
	if err != nil {
		if _, dropErr := adminPool.Exec(context.Background(), "DROP DATABASE "+quotedDatabase+" WITH (FORCE)"); dropErr != nil {
			t.Errorf("drop database after pool open failure: %v", dropErr)
		}
		adminPool.Close()
		t.Fatalf("open isolated PostgreSQL integration database: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		// 120 s, not the old 20 s to 30 s. This DROP queues behind the
		// CREATE DATABASE calls of every package that `go test ./...` runs at
		// the same time, so the wait is server load and not a hang. Two full
		// runs failed here with "drop isolated ... database: timeout" (#409).
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer dropCancel()
		if _, err := adminPool.Exec(dropCtx, "DROP DATABASE "+quotedDatabase+" WITH (FORCE)"); err != nil {
			t.Errorf("drop isolated PostgreSQL integration database: %v", err)
		}
		adminPool.Close()
	})
	return pool
}

// seedTenantSchema builds the chat tables in the schema of the project with the SAME column set
// internal/infra/db/repos/agent_trace.go writes and the deployed tenant schema
// carries (internal/db/schema/agent_chat_baseline.sql). Only the tables these
// two reads touch are created; the projection's other tables are irrelevant
// here and their absence cannot mask a defect in a query that never names them.
func seedTenantSchema(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	schema := tenantschema.QuoteOrInvalid(traceProjectID.String())
	_, err := pool.Exec(context.Background(), fmt.Sprintf(`
CREATE SCHEMA %[1]s;
CREATE TABLE %[1]s.chat_conversations (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(), name VARCHAR,
    is_private BOOLEAN NOT NULL DEFAULT TRUE, author_id UUID NOT NULL,
    meta JSONB NOT NULL DEFAULT '{}'::jsonb, source VARCHAR NOT NULL DEFAULT 'elitea',
    created_at TIMESTAMP NOT NULL DEFAULT now(), updated_at TIMESTAMP
);
CREATE TABLE %[1]s.chat_participants (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(), entity_name VARCHAR NOT NULL,
    entity_meta JSONB NOT NULL DEFAULT '{}'::jsonb, meta JSON NOT NULL DEFAULT '{}'::json
);
CREATE TABLE %[1]s.chat_message_group (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(), seq BIGSERIAL,
    author_participant_id UUID NOT NULL REFERENCES %[1]s.chat_participants(id),
    conversation_id UUID NOT NULL REFERENCES %[1]s.chat_conversations(id),
    sent_to_id UUID, reply_to_id UUID REFERENCES %[1]s.chat_message_group(id),
    meta JSONB NOT NULL DEFAULT '{}'::jsonb, is_streaming BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMP NOT NULL DEFAULT now(), updated_at TIMESTAMP, task_id VARCHAR(64)
);
CREATE TABLE %[1]s.chat_message_trace_step (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(), seq BIGSERIAL,
    message_group_id UUID NOT NULL REFERENCES %[1]s.chat_message_group(id) ON DELETE CASCADE,
    kind TEXT NOT NULL, run_id TEXT, parent_agent_name TEXT, parent_agent_call_id TEXT,
    started_at TIMESTAMPTZ, finished_at TIMESTAMPTZ, is_error BOOLEAN NOT NULL DEFAULT FALSE,
    has_visible_content BOOLEAN NOT NULL DEFAULT TRUE, tool_name TEXT, tool_inputs JSONB,
    tool_output TEXT, finish_reason TEXT, step_type TEXT, text TEXT, thinking TEXT,
    model_name TEXT, attrs JSONB
);
INSERT INTO %[1]s.chat_participants (id, entity_name)
VALUES ('00000000-0000-0000-0000-000000000001', 'agent');
INSERT INTO %[1]s.chat_conversations (id, author_id, created_at)
VALUES ('00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000007', now() AT TIME ZONE 'UTC'),
       ('00000000-0000-0000-0000-000000000002', '00000000-0000-0000-0000-000000000007', now() AT TIME ZONE 'UTC');
INSERT INTO %[1]s.chat_message_group (id, author_participant_id, conversation_id, created_at)
VALUES ('00000000-0000-0000-0000-000000000011', '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC'),
       ('00000000-0000-0000-0000-000000000012', '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC'),
       ('00000000-0000-0000-0000-000000000021', '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000002', now() AT TIME ZONE 'UTC');`, schema))
	if err != nil {
		t.Fatalf("seed tenant schema: %v", err)
	}
}

type seededStep struct {
	id             objectids.ObjectID
	messageGroupID objectids.MessageID
	kind           string
	visible        bool
	startedAt      *time.Time
	toolName       string
	toolOutput     string
	thinking       string
	attrs          string
}

func plantStep(t *testing.T, pool *pgxpool.Pool, step seededStep) {
	t.Helper()
	schema := tenantschema.QuoteOrInvalid(traceProjectID.String())
	_, err := pool.Exec(context.Background(), fmt.Sprintf(`
INSERT INTO %s.chat_message_trace_step
    (id, message_group_id, kind, has_visible_content, started_at,
     tool_name, tool_inputs, tool_output, thinking, attrs)
VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, $8, $9, $10::jsonb)`, schema),
		step.id, step.messageGroupID, step.kind, step.visible, step.startedAt,
		nullable(step.toolName), `{"query":"select 1"}`, nullable(step.toolOutput),
		nullable(step.thinking), nullable(step.attrs))
	if err != nil {
		t.Fatalf("plant step %d: %v", step.id, err)
	}
}

func nullable(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func at(offset time.Duration) *time.Time {
	moment := traceBase.Add(offset)
	return &moment
}

// newTracesEnvironment plants the fixture the ordering and exclusion cases all
// read. Insertion order is deliberately NOT chronological order: step 101 is
// inserted first but starts last, so a query that forgot its ORDER BY returns a
// different sequence than the one asserted.
func newTracesEnvironment(t *testing.T) (*pgxpool.Pool, chi.Router) {
	t.Helper()
	pool := newTracesPool(t)
	seedTenantSchema(t, pool)

	plantStep(t, pool, seededStep{
		id: objectids.ObjectIDFromTestNumber(101), messageGroupID: objectids.MessageIDFromTestNumber(11), kind: "tool_call", visible: true,
		startedAt: at(30 * time.Second), toolName: "search",
		toolOutput: "forty-two", attrs: `{"icon":"search"}`,
	})
	plantStep(t, pool, seededStep{
		id: objectids.ObjectIDFromTestNumber(102), messageGroupID: objectids.MessageIDFromTestNumber(11), kind: "thinking_step", visible: true,
		startedAt: at(10 * time.Second), thinking: "considering the options",
	})
	// A transition marker: an action with no text. The client draws a pin for
	// every row it receives, so this one must never be handed to it.
	plantStep(t, pool, seededStep{
		id: objectids.ObjectIDFromTestNumber(103), messageGroupID: objectids.MessageIDFromTestNumber(11), kind: "thinking_step", visible: false,
		startedAt: at(20 * time.Second),
	})
	// A step that never started: ordered LAST, not first.
	plantStep(t, pool, seededStep{
		id: objectids.ObjectIDFromTestNumber(104), messageGroupID: objectids.MessageIDFromTestNumber(12), kind: "tool_call", visible: true,
		toolName: "pending",
	})
	// Another conversation entirely.
	plantStep(t, pool, seededStep{
		id: objectids.ObjectIDFromTestNumber(201), messageGroupID: objectids.MessageIDFromTestNumber(21), kind: "tool_call", visible: true,
		startedAt: at(5 * time.Second), toolName: "elsewhere",
	})
	return pool, tracesRouter(pool)
}

/* ── listing: which rows, in which order ───────────────────────────────── */

func TestTraceListingOrdersByStartAndExcludesWhatTheClientMustNotDraw(t *testing.T) {
	_, router := newTracesEnvironment(t)

	body := decodeTraces(t, tracesDo(t, router,
		fmt.Sprintf("/message_traces/prompt_lib/%s/%s", traceProjectID, traceConversationID)),
		http.StatusOK)

	// 102 (t+10s), 101 (t+30s), 104 (never started, last). 103 is the blank
	// marker and 201 belongs to the other conversation; neither appears.
	got := stepIDs(t, body)
	want := []string{"00000000-0000-0000-0000-000000000102", "00000000-0000-0000-0000-000000000101", "00000000-0000-0000-0000-000000000104"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("rows = %v, want %v (chronological, nulls last, blanks and "+
			"other conversations excluded)", got, want)
	}

	// Not asked for, so not counted — and null rather than 0.
	if total, present := body["total"]; !present || total != nil {
		t.Fatalf("total = %#v, want present-and-null when include_total is absent", total)
	}
}

func TestTraceListingCountsOnlyWhenAsked(t *testing.T) {
	_, router := newTracesEnvironment(t)

	body := decodeTraces(t, tracesDo(t, router, fmt.Sprintf(
		"/message_traces/prompt_lib/%s/%s?include_total=true&limit=1",
		traceProjectID, traceConversationID)), http.StatusOK)

	// The page is one row; the count is of the whole filtered set, and it
	// excludes the blank marker exactly as the listing does — a count that
	// disagreed would report a page size no client could reach.
	if fmt.Sprint(body["total"]) != "3" {
		t.Fatalf("total = %v, want 3", body["total"])
	}
	if ids := stepIDs(t, body); len(ids) != 1 || ids[0] != "00000000-0000-0000-0000-000000000102" {
		t.Fatalf("rows = %v, want the first page only", ids)
	}
}

/* ── listing: the light projection ─────────────────────────────────────── */

func TestTraceListingCarriesNoHeavyFields(t *testing.T) {
	_, router := newTracesEnvironment(t)

	body := decodeTraces(t, tracesDo(t, router,
		fmt.Sprintf("/message_traces/prompt_lib/%s/%s", traceProjectID, traceConversationID)),
		http.StatusOK)

	row := body["rows"].([]any)[1].(map[string]any) // step 101, the tool call
	for _, heavy := range []string{"tool_inputs", "tool_output", "text", "thinking"} {
		if _, present := row[heavy]; present {
			t.Fatalf("%s is present in the listing: this is the projection that "+
				"renders every chip in a conversation, and these columns are TOASTed", heavy)
		}
	}
	// The bounded display sidecar IS here, as raw JSON rather than a quoted
	// string: it is what lets a reloaded chip render without a detail fetch.
	attrs, ok := row["attrs"].(map[string]any)
	if !ok || attrs["icon"] != "search" {
		t.Fatalf("attrs = %#v, want the jsonb object passed through", row["attrs"])
	}
}

/* ── listing: filters ──────────────────────────────────────────────────── */

func TestTraceListingFiltersByGroupAndKind(t *testing.T) {
	_, router := newTracesEnvironment(t)

	body := decodeTraces(t, tracesDo(t, router, fmt.Sprintf(
		"/message_traces/prompt_lib/%s/%s?message_group_id=00000000-0000-0000-0000-000000000011",
		traceProjectID, traceConversationID)), http.StatusOK)
	if got := stepIDs(t, body); fmt.Sprint(got) != fmt.Sprint([]string{"00000000-0000-0000-0000-000000000102", "00000000-0000-0000-0000-000000000101"}) {
		t.Fatalf("rows = %v, want group 11 only", got)
	}

	body = decodeTraces(t, tracesDo(t, router, fmt.Sprintf(
		"/message_traces/prompt_lib/%s/%s?kind=tool_call",
		traceProjectID, traceConversationID)), http.StatusOK)
	if got := stepIDs(t, body); fmt.Sprint(got) != fmt.Sprint([]string{"00000000-0000-0000-0000-000000000101", "00000000-0000-0000-0000-000000000104"}) {
		t.Fatalf("rows = %v, want the tool calls only", got)
	}

	body = decodeTraces(t, tracesDo(t, router, fmt.Sprintf(
		"/message_traces/prompt_lib/%s/%s?message_group_ids=00000000-0000-0000-0000-000000000012,00000000-0000-0000-0000-000000000012",
		traceProjectID, traceConversationID)), http.StatusOK)
	if got := stepIDs(t, body); fmt.Sprint(got) != fmt.Sprint([]string{"00000000-0000-0000-0000-000000000104"}) {
		t.Fatalf("rows = %v, want group 12 only (duplicates collapsed)", got)
	}

	// An unknown kind is a 400, not an empty page that reads as "no tool calls".
	recorder := tracesDo(t, router, fmt.Sprintf(
		"/message_traces/prompt_lib/%s/%s?kind=teapot", traceProjectID, traceConversationID))
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d for an unknown kind, want 400", recorder.Code)
	}
}

// A narrowing filter that cannot be parsed must not be dropped: dropping it
// fails OPEN and hands back the whole conversation.
//
// `undefined` is the literal a client sends when it builds the id from an
// uninitialised variable, and it is the case that makes this more than
// pedantry — the caller believes it asked for one message's steps and renders
// every pin in the conversation. An absent parameter still means "no filter".
func TestTraceListingRejectsAMalformedGroupFilterRatherThanWidening(t *testing.T) {
	_, router := newTracesEnvironment(t)

	for _, raw := range []string{"undefined", "abc", "0", "-1", "1.5"} {
		target := fmt.Sprintf("/message_traces/prompt_lib/%s/%s?message_group_id=%s",
			traceProjectID, traceConversationID, raw)
		recorder := tracesDo(t, router, target)
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("status = %d for message_group_id=%s, want 400 — a dropped filter "+
				"returns the whole conversation, which is the opposite of what was asked",
				recorder.Code, raw)
		}
	}

	// The absent case is untouched: no parameter is still the documented way to
	// ask for every step in the conversation.
	body := decodeTraces(t, tracesDo(t, router,
		fmt.Sprintf("/message_traces/prompt_lib/%s/%s", traceProjectID, traceConversationID)),
		http.StatusOK)
	if got := stepIDs(t, body); len(got) != 3 {
		t.Fatalf("rows = %v, want all three with no filter", got)
	}
}

// A message group from ANOTHER conversation, named explicitly, still yields
// nothing: the conversation join is the scope, and the group filter narrows
// within it rather than reaching outside it.
func TestTraceListingCannotReachAnotherConversationsGroup(t *testing.T) {
	_, router := newTracesEnvironment(t)

	body := decodeTraces(t, tracesDo(t, router, fmt.Sprintf(
		"/message_traces/prompt_lib/%s/%s?message_group_id=00000000-0000-0000-0000-000000000021",
		traceProjectID, traceConversationID)), http.StatusOK)
	if got := stepIDs(t, body); len(got) != 0 {
		t.Fatalf("rows = %v, want none: group 21 belongs to conversation 2", got)
	}
}

/* ── detail ────────────────────────────────────────────────────────────── */

func TestTraceDetailReturnsTheHeavyFields(t *testing.T) {
	_, router := newTracesEnvironment(t)

	body := decodeTraces(t, tracesDo(t, router, fmt.Sprintf(
		"/message_trace/prompt_lib/%s/00000000-0000-0000-0000-000000000101?message_group_id=00000000-0000-0000-0000-000000000011", traceProjectID)),
		http.StatusOK)

	if fmt.Sprint(body["id"]) != "00000000-0000-0000-0000-000000000101" || body["tool_name"] != "search" {
		t.Fatalf("wrong step returned: %v", body)
	}
	if body["tool_output"] != "forty-two" {
		t.Fatalf("tool_output = %v, want the heavy column", body["tool_output"])
	}
	inputs, ok := body["tool_inputs"].(map[string]any)
	if !ok || inputs["query"] != "select 1" {
		t.Fatalf("tool_inputs = %#v, want the jsonb object passed through", body["tool_inputs"])
	}
}

// The pairing IS the access control: a real step id with the wrong owning group
// must not answer, or a step id alone would address every trace in the project.
func TestTraceDetailRefusesAStepFromAnotherMessageGroup(t *testing.T) {
	_, router := newTracesEnvironment(t)

	recorder := tracesDo(t, router, fmt.Sprintf(
		"/message_trace/prompt_lib/%s/00000000-0000-0000-0000-000000000101?message_group_id=00000000-0000-0000-0000-000000000021", traceProjectID))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404: step 101 does not belong to group 21", recorder.Code)
	}

	// And the same id with its own group still works, so the 404 above was the
	// pairing and not a broken read.
	decodeTraces(t, tracesDo(t, router, fmt.Sprintf(
		"/message_trace/prompt_lib/%s/00000000-0000-0000-0000-000000000101?message_group_id=00000000-0000-0000-0000-000000000011", traceProjectID)),
		http.StatusOK)
}

func TestTraceDetailRequiresTheOwningGroup(t *testing.T) {
	_, router := newTracesEnvironment(t)

	for _, target := range []string{
		fmt.Sprintf("/message_trace/prompt_lib/%s/101", traceProjectID),
		fmt.Sprintf("/message_trace/prompt_lib/%s/00000000-0000-0000-0000-000000000101?message_group_id=0", traceProjectID),
		fmt.Sprintf("/message_trace/prompt_lib/%s/00000000-0000-0000-0000-000000000101?message_group_id=abc", traceProjectID),
	} {
		if recorder := tracesDo(t, router, target); recorder.Code != http.StatusBadRequest {
			t.Fatalf("status = %d for %q, want 400", recorder.Code, target)
		}
	}
}

func TestTraceListingLegacyDisplayTargetFallbackAndNoDetoast(t *testing.T) {
	pool, router := newTracesEnvironment(t)
	schema := tenantschema.QuoteOrInvalid(traceProjectID.String())

	_, err := pool.Exec(context.Background(), fmt.Sprintf(`
INSERT INTO %s.chat_message_trace_step
    (id, message_group_id, kind, has_visible_content, started_at, tool_name, tool_inputs, attrs)
VALUES
    ('00000000-0000-0000-0000-000000009201', '00000000-0000-0000-0000-000000000011', 'tool_call', TRUE, $1, '  Load_Skill ', '{"skill":"w3a-multi-artifact-skill"}'::jsonb, NULL),
    ('00000000-0000-0000-0000-000000009202', '00000000-0000-0000-0000-000000000011', 'tool_call', TRUE, $2, 'LAUNCH_CAPABILITY', '{"kind":"Pipeline","id":"0042"}'::jsonb, '{"tool_meta":{"name":"launch_capability"}}'::jsonb),
    ('00000000-0000-0000-0000-000000009203', '00000000-0000-0000-0000-000000000011', 'tool_call', TRUE, $3, 'read_skill_file', '"not-an-object"'::jsonb, '{}'::jsonb),
    ('00000000-0000-0000-0000-000000009204', '00000000-0000-0000-0000-000000000011', 'tool_call', TRUE, $4, 'launch_capability', '{"kind":"agent","id":"abc"}'::jsonb, '{}'::jsonb),
    ('00000000-0000-0000-0000-000000009205', '00000000-0000-0000-0000-000000000011', 'tool_call', TRUE, $5, 'load_skill', '{"skill":"should-not-detoast"}'::jsonb, '{"tool_meta":{"display_target":""}}'::jsonb),
    ('00000000-0000-0000-0000-000000009209', '00000000-0000-0000-0000-000000000011', 'tool_call', TRUE, $6, 'launch_capability', '{"kind":"Agent","id":"01900000-0000-7000-8000-000000000042"}'::jsonb, '{}'::jsonb),
    ('00000000-0000-0000-0000-000000009210', '00000000-0000-0000-0000-000000000011', 'tool_call', TRUE, $7, 'launch_capability', '{"kind":"Agent","id":"00000000-0000-0000-0000-000000000000"}'::jsonb, '{}'::jsonb),
    ('00000000-0000-0000-0000-000000009211', '00000000-0000-0000-0000-000000000011', 'tool_call', TRUE, $8, 'launch_capability', '{"kind":"Agent","id":"ABCDEF00-0000-4000-8000-000000000042"}'::jsonb, '{}'::jsonb)`, schema),
		at(40*time.Second), at(41*time.Second), at(42*time.Second), at(43*time.Second), at(44*time.Second),
		at(44*time.Second+100*time.Millisecond), at(44*time.Second+200*time.Millisecond), at(44*time.Second+300*time.Millisecond))
	if err != nil {
		t.Fatalf("insert fallback fixtures: %v", err)
	}

	body := decodeTraces(t, tracesDo(t, router,
		fmt.Sprintf("/message_traces/prompt_lib/%s/%s?message_group_id=00000000-0000-0000-0000-000000000011", traceProjectID, traceConversationID)),
		http.StatusOK)

	byID := map[string]map[string]any{}
	for _, raw := range body["rows"].([]any) {
		row := raw.(map[string]any)
		byID[fmt.Sprint(row["id"])] = row
	}

	readMeta := func(id string) map[string]any {
		row, ok := byID[id]
		if !ok {
			t.Fatalf("missing row %s", id)
		}
		attrs, _ := row["attrs"].(map[string]any)
		tm, _ := attrs["tool_meta"].(map[string]any)
		return tm
	}

	if got := readMeta("00000000-0000-0000-0000-000000009201")["display_target"]; got != "w3a-multi-artifact-skill" {
		t.Fatalf("row 9201 display_target = %v, want w3a-multi-artifact-skill", got)
	}
	if tm9202 := readMeta("00000000-0000-0000-0000-000000009202"); tm9202["display_target"] != "pipeline #42" || tm9202["agent_type"] != "pipeline" {
		t.Fatalf("row 9202 tool_meta = %#v, want display_target=pipeline #42 and agent_type=pipeline", tm9202)
	}
	if got := readMeta("00000000-0000-0000-0000-000000009203")["display_target"]; got != nil && got != "" {
		t.Fatalf("row 9203 (non-object tool_inputs) display_target = %v, want empty", got)
	}
	if got := readMeta("00000000-0000-0000-0000-000000009204")["display_target"]; got != nil && got != "" {
		t.Fatalf("row 9204 (non-numeric id) display_target = %v, want empty", got)
	}
	if tm9205 := readMeta("00000000-0000-0000-0000-000000009205"); tm9205["display_target"] != "" {
		t.Fatalf("row 9205 (explicit empty sentinel) display_target = %#v, want empty string", tm9205["display_target"])
	}
	if tm9209 := readMeta("00000000-0000-0000-0000-000000009209"); tm9209["display_target"] != "agent 01900000-0000-7000-8000-000000000042" || tm9209["agent_type"] != "application" {
		t.Fatalf("row 9209 (GUID id) tool_meta = %#v, want display_target=agent 01900000-0000-7000-8000-000000000042 and agent_type=application", tm9209)
	}
	if got := readMeta("00000000-0000-0000-0000-000000009210")["display_target"]; got != nil && got != "" {
		t.Fatalf("row 9210 (nil GUID) display_target = %v, want empty", got)
	}
	if got := readMeta("00000000-0000-0000-0000-000000009211")["display_target"]; got != nil && got != "" {
		t.Fatalf("row 9211 (uppercase GUID) display_target = %v, want empty", got)
	}

	_, err = pool.Exec(context.Background(), fmt.Sprintf(`
INSERT INTO %s.chat_message_trace_step
    (id, message_group_id, kind, has_visible_content, started_at, text, thinking, attrs)
VALUES
    ('00000000-0000-0000-0000-000000009206', '00000000-0000-0000-0000-000000000011', 'thinking_step', TRUE, $1, 'Final answer text', '', NULL),
    ('00000000-0000-0000-0000-000000009207', '00000000-0000-0000-0000-000000000011', 'thinking_step', TRUE, $2, '', 'Intermediate reasoning', '{}'::jsonb),
    ('00000000-0000-0000-0000-000000009208', '00000000-0000-0000-0000-000000000011', 'thinking_step', TRUE, $3, 'Ignored sentinel', 'should-not-detoast', '{"has_thinking":false}'::jsonb)`, schema),
		at(45*time.Second), at(46*time.Second), at(47*time.Second))
	if err != nil {
		t.Fatalf("insert thinking fallback fixtures: %v", err)
	}

	body = decodeTraces(t, tracesDo(t, router,
		fmt.Sprintf("/message_traces/prompt_lib/%s/%s?message_group_id=00000000-0000-0000-0000-000000000011", traceProjectID, traceConversationID)),
		http.StatusOK)
	byID = map[string]map[string]any{}
	for _, raw := range body["rows"].([]any) {
		row := raw.(map[string]any)
		byID[fmt.Sprint(row["id"])] = row
	}
	readHasThinking := func(id string) bool {
		row, ok := byID[id]
		if !ok {
			t.Fatalf("missing thinking row %s", id)
		}
		attrs, _ := row["attrs"].(map[string]any)
		flag, ok := attrs["has_thinking"].(bool)
		if !ok {
			t.Fatalf("row %s missing boolean has_thinking in attrs: %#v", id, attrs)
		}
		return flag
	}
	if readHasThinking("00000000-0000-0000-0000-000000009206") {
		t.Fatalf("row 9206 (empty thinking) expected has_thinking=false")
	}
	if !readHasThinking("00000000-0000-0000-0000-000000009207") {
		t.Fatalf("row 9207 (non-empty thinking) expected has_thinking=true")
	}
	if readHasThinking("00000000-0000-0000-0000-000000009208") {
		t.Fatalf("row 9208 (explicit sentinel has_thinking=false) expected has_thinking=false")
	}
}

// A number, an upper-case GUID, the nil GUID and other text in the address are
// not a project or a chat: the answer is 404, never a separate 400.
func TestTraceRoutesAnswerAMalformedIDLikeAnUnknownGUID(t *testing.T) {
	_, router := newTracesEnvironment(t)
	nilGUID := objectids.ProjectID{}.String()
	conversation := traceConversationID.String()
	for _, project := range []string{"41", "ABCDEF00-0000-4000-8000-000000000041", nilGUID, "x"} {
		got := tracesDo(t, router, fmt.Sprintf("/message_traces/prompt_lib/%s/%s", project, conversation))
		if got.Code != http.StatusNotFound {
			t.Fatalf("project %q: status = %d, want 404", project, got.Code)
		}
	}
	for _, chat := range []string{"1", "ABCDEF00-0000-4000-8000-000000000001", objectids.ConversationID{}.String(), "x"} {
		got := tracesDo(t, router, fmt.Sprintf("/message_traces/prompt_lib/%s/%s", traceProjectID, chat))
		if got.Code != http.StatusNotFound {
			t.Fatalf("conversation %q: status = %d, want 404", chat, got.Code)
		}
	}
}
