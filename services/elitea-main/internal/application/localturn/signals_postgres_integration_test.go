package localturn_test

// The device signals of a desktop local turn commit (ADR-0058 E9.8b, #2700)
// against a REAL database built from the migration corpus: the use case,
// the production store (repos.LocalTurnsRepo), the device signal hook and
// the approval ledger's audit observer, and the signal ledger. A commit at
// the signal contract gives one device signal per refused step and one
// tool.approval_rejected per rejected exchange, all with origin client; a
// commit below it gives none and is counted; a replay gives no second
// signal; a signal that cannot be stored never fails the commit; no typed
// text or window content reaches a signal. Runs when
// ELITEA_TEST_DATABASE_URL is set; skips otherwise.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/localturn"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// deviceSeedSQL is the minimum legacy schema the ledgered corpus alters
// (the same arrangement as the repos package's integration seed).
const deviceSeedSQL = `
CREATE SCHEMA centry;
CREATE TABLE centry.project (
    id INTEGER PRIMARY KEY,
    create_success BOOLEAN NOT NULL DEFAULT TRUE,
    suspended BOOLEAN NOT NULL DEFAULT FALSE
);
INSERT INTO centry.project (id, create_success, suspended) VALUES (1, TRUE, FALSE);
CREATE TABLE centry.notifications (
    id SERIAL PRIMARY KEY, uuid UUID NOT NULL UNIQUE, is_seen BOOLEAN NOT NULL,
    project_id INTEGER, user_id INTEGER NOT NULL, meta JSONB NOT NULL,
    event_type VARCHAR NOT NULL, created_at TIMESTAMPTZ NOT NULL DEFAULT now(), updated_at TIMESTAMPTZ
);
CREATE SCHEMA p_1;
CREATE TABLE p_1.application_versions (
    id SERIAL PRIMARY KEY,
    llm_settings JSONB NOT NULL DEFAULT '{}'::jsonb
);
CREATE TABLE p_1.skills (
    id SERIAL PRIMARY KEY, name VARCHAR(128) NOT NULL, description VARCHAR(2304) NOT NULL,
    owner_id INTEGER NOT NULL DEFAULT 1, author_id INTEGER NOT NULL DEFAULT 1, meta JSONB DEFAULT '{}'::jsonb
);
CREATE TABLE p_1.skill_versions (
    id SERIAL PRIMARY KEY, skill_id INTEGER NOT NULL REFERENCES p_1.skills(id) ON DELETE CASCADE,
    name VARCHAR(128) NOT NULL DEFAULT 'base', instructions TEXT NOT NULL,
    author_id INTEGER NOT NULL DEFAULT 1, meta JSONB DEFAULT '{}'::jsonb
);
CREATE TABLE p_1.configuration (
    id SERIAL PRIMARY KEY, uuid UUID NOT NULL UNIQUE, project_id INTEGER NOT NULL, label VARCHAR,
    elitea_title VARCHAR NOT NULL UNIQUE, type VARCHAR NOT NULL, section VARCHAR NOT NULL,
    data JSONB NOT NULL, meta JSONB NOT NULL, shared BOOLEAN NOT NULL, status_ok BOOLEAN NOT NULL,
    status_logs TEXT, source VARCHAR NOT NULL, author_id INTEGER,
    created_at TIMESTAMP NOT NULL DEFAULT now(), updated_at TIMESTAMP
);`

// deviceMarker is planted in every free field of every step record and
// tool call (typed text, window title, element name and role, URL host and
// path, screenshot fields, tool arguments and output). No signal may hold
// it.
const deviceMarker = "nc-device-2700-5b8e1d4f"

const deviceUser int64 = 4701

var (
	deviceTemplateOnce sync.Once
	deviceTemplate     string
	deviceTemplateErr  error
	deviceDBSeq        atomic.Uint64
)

func newDevicePool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := testpg.DSN(os.Getenv("ELITEA_TEST_DATABASE_URL"))
	if databaseURL == "" {
		t.Skip("set ELITEA_TEST_DATABASE_URL to run the device signal integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	adminConfig, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	adminConfig.MaxConns = 2
	adminPool, err := pgxpool.NewWithConfig(ctx, adminConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(adminPool.Close)
	deviceTemplateOnce.Do(func() {
		buildCtx, buildCancel := dbtest.BuildContext(context.Background())
		defer buildCancel()
		deviceTemplate, deviceTemplateErr = dbtest.EnsureTemplate(buildCtx, adminPool, dbtest.Spec{
			Files: platformmigrations.Files, Seed: deviceSeedSQL, Tenants: []objectids.ProjectID{objectids.ProjectIDFromTestNumber(1)},
		})
	})
	if deviceTemplateErr != nil {
		t.Fatalf("build the template: %v", deviceTemplateErr)
	}
	name := fmt.Sprintf("elitea_device_signals_%d_%d_%d", os.Getpid(), time.Now().UnixNano(), deviceDBSeq.Add(1))
	if err := dbtest.CreateFromTemplate(ctx, adminPool, deviceTemplate, name); err != nil {
		t.Fatal(err)
	}
	config := adminConfig.Copy()
	config.ConnConfig.Database = name
	config.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer dropCancel()
		_, _ = adminPool.Exec(dropCtx, "DROP DATABASE "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
	})
	signaltest.ApplyLedger(t, pool)
	return pool
}

type devicePolicy struct{}

func (devicePolicy) Policy(context.Context) (platformconfig.NativeClientPolicy, error) {
	policy := platformconfig.DefaultNativeClientPolicy()
	policy.LocalWork.Allowed = true
	return policy, nil
}

type deviceAudit struct{}

func (deviceAudit) Record(context.Context, audit.Event) {}

// deviceHarness is one database with a conversation the user's turns run in.
type deviceHarness struct {
	t            *testing.T
	pool         *pgxpool.Pool
	service      *localturn.Service
	conversation string
	questions    int
}

func newDeviceHarness(t *testing.T) *deviceHarness {
	t.Helper()
	pool := newDevicePool(t)
	ctx := context.Background()
	var conversationID int
	var conversation string
	if err := pool.QueryRow(ctx, `
INSERT INTO p_1.chat_conversations (uuid, name, author_id, source, created_at)
VALUES (gen_random_uuid(), 'device signals', $1, 'elitea', now() AT TIME ZONE 'UTC')
RETURNING id, uuid::text`, deviceUser).Scan(&conversationID, &conversation); err != nil {
		t.Fatalf("seed conversation: %v", err)
	}
	for _, participant := range []struct{ entity, meta string }{
		{"user", `{"id": ` + strconv.FormatInt(deviceUser, 10) + `}`}, {"dummy", `{}`},
	} {
		var id int
		if err := pool.QueryRow(ctx, `
INSERT INTO p_1.chat_participants (uuid, entity_name, entity_meta, meta)
VALUES (gen_random_uuid(), $1, $2::jsonb, '{}'::json) RETURNING id`, participant.entity, participant.meta).Scan(&id); err != nil {
			t.Fatalf("seed participant: %v", err)
		}
		if _, err := pool.Exec(ctx, `
INSERT INTO p_1.chat_participant_mapping (conversation_id, participant_id, created_at)
VALUES ($1, $2, now() AT TIME ZONE 'UTC')`, conversationID, id); err != nil {
			t.Fatalf("map participant: %v", err)
		}
	}
	var ids atomic.Uint64
	service, err := localturn.NewService(repos.NewLocalTurnsRepo(pool), devicePolicy{}, repos.NewMemoriesRepo(pool),
		deviceAudit{}, func() (string, error) {
			return fmt.Sprintf("%032x", 0x2700_0000+ids.Add(1)), nil
		}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &deviceHarness{t: t, pool: pool, service: service, conversation: conversation}
}

// installDeviceSignals installs the production producers of this story with
// one keyed ingester: the device hook and the audit observer that derives
// tool.approval_rejected from the approval ledger.
func installDeviceSignals(t *testing.T, ingester *securitysignal.Ingester) {
	t.Helper()
	signaltest.InstallWith(t, ingester)
	t.Cleanup(localturn.InstallDeviceSignalHook(securitysignal.DeviceSignals(ingester)))
}

func keyedIngester() *securitysignal.Ingester {
	return securitysignal.NewIngester(securitysignal.IngesterConfig{Keys: signaltest.Keys(), Now: fixedSignalClock})
}

// fixedSignalClockAt is the one instant every ingester of these tests reads.
var fixedSignalClockAt = time.Date(2026, time.January, 14, 12, 30, 30, 0, time.UTC)

// fixedSignalClock is the ingest clock of these tests: one fixed instant.
// Signals of one type fold into the window of the first (ADR-0058 decision 4),
// and the window is picked from the ingest clock. On the wall clock a commit
// whose signals straddled a window boundary wrote two ledger rows of one type,
// so "one row per type" failed by timing (TestPostgresDeviceSignalTypeTable:
// "ledger rows of device.computer_use_denied = 2, want 1"). With one instant
// every signal of a test lands in the same window of every length. Every
// ingester in this file uses it, so no test reaches the wall clock.
func fixedSignalClock() time.Time { return fixedSignalClockAt }

// commitTurn starts a turn and commits it with the tool calls and
// exchanges, at contract (nil: a desktop from before).
func (h *deviceHarness) commitTurn(
	contract *int64, toolCalls string, exchanges []localturn.HITLExchange,
) (localturn.CommitRequest, localturn.CommittedTurn) {
	h.t.Helper()
	ctx := context.Background()
	h.questions++
	question := fmt.Sprintf("6f1c2d3e-4a5b-4c6d-8e7f-%012d", 2700+h.questions)
	started, err := h.service.Start(ctx, localturn.StartRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(1), ActorUserID: deviceUser, TokenID: "77", NativeClientID: "ai.elitea.desktop",
		ConversationUUID: h.conversation, QuestionID: question, UserInput: "Fill in the form", AuditRoute: "/start",
	})
	if err != nil {
		h.t.Fatalf("start: %v", err)
	}
	commit := localturn.CommitRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(1), ActorUserID: deviceUser, ExecutionID: started.ExecutionID,
		Credential:  localturn.Credential{TokenID: "77", NativeClientID: "ai.elitea.desktop"},
		UserMessage: "Fill in the form", AssistantMessage: "I could not type into the password field.",
		ToolCalls: json.RawMessage(toolCalls), HITLExchanges: exchanges, AuditRoute: "/commit",
		SignalContract: contract,
	}
	committed, err := h.service.Commit(ctx, commit)
	if err != nil {
		h.t.Fatalf("commit: %v", err)
	}
	if !committed.Created {
		h.t.Fatalf("commit = %+v, want created", committed)
	}
	return commit, committed
}

// deviceStep is one tool call of a commit: its toolkit kind, outcome kind
// and a tool name that names the step in the stored signal.
type deviceStep struct{ toolkit, outcomeKind, tool string }

// deviceToolCalls renders the steps as a commit's tool calls, with the
// marker in every free field of the step record and the call.
func deviceToolCalls(steps []deviceStep) string {
	calls := map[string]any{}
	for i, step := range steps {
		text := map[string]any{"chars": 6, "digest": "sha256:ab", "value": deviceMarker}
		screenshot := map[string]any{"taken": true, "mime": deviceMarker, "artifact": deviceMarker}
		var key string
		var record map[string]any
		switch step.toolkit {
		case "computer":
			key = "computer_step"
			record = map[string]any{
				"v": 1, "tool": step.tool, "outcome": deviceMarker, "outcome_kind": step.outcomeKind,
				"bundle_id": "com.example.notes", "window_title": deviceMarker, "action": "type",
				"ref": deviceMarker, "text": text, "screenshot": screenshot, "typed": deviceMarker,
			}
		case "browser":
			key = "browser_step"
			record = map[string]any{
				"v": 1, "tool": step.tool, "outcome": deviceMarker, "outcome_kind": step.outcomeKind,
				"host": deviceMarker + ".example", "path": "/" + deviceMarker + "/reset", "ref": "e1",
				"role": deviceMarker, "name": deviceMarker, "text": text, "screenshot": screenshot,
			}
		default:
			key = "local_step"
			record = map[string]any{"v": 1, "tool": step.tool, "outcome_kind": step.outcomeKind}
		}
		run := fmt.Sprintf("run-%d", i+1)
		calls[run] = map[string]any{
			"run_id": run, "tool_name": step.tool, "tool_inputs": map[string]any{"text": deviceMarker},
			"tool_output":     deviceMarker,
			"timestamp_start": "2026-12-07T10:00:00Z", "timestamp_finish": "2026-12-07T10:00:01Z",
			key: record,
		}
	}
	raw, err := json.Marshal(calls)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

// storedDeviceSignals answers every stored signal of the types.
func storedDeviceSignals(t *testing.T, pool *pgxpool.Pool, types ...string) []securitysignal.Canonical {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT canonical FROM elitea_runtime.security_signals WHERE signal_type = ANY($1) ORDER BY id`, types)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatal(err)
	}
	out := make([]securitysignal.Canonical, 0, len(raw))
	for _, b := range raw {
		var c securitysignal.Canonical
		if err := json.Unmarshal(b, &c); err != nil {
			t.Fatal(err)
		}
		out = append(out, c)
	}
	return out
}

var deviceTypes = []string{
	securitysignal.TypeDeviceSecureFieldRefused, securitysignal.TypeDeviceComputerUseDenied,
	securitysignal.TypeDeviceBrowserActionRejected, securitysignal.TypeDeviceLocalToolRejected,
}

func signalLabel(c securitysignal.Canonical, prefix string) string {
	for _, l := range c.Signal.Labels {
		if v, ok := strings.CutPrefix(l, prefix); ok {
			return v
		}
	}
	return ""
}

// assertNoDeviceMarker searches every row of every security_signal* table,
// the audit export outbox included where present, for the marker.
func assertNoDeviceMarker(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	rows, err := pool.Query(ctx, `
SELECT table_name FROM information_schema.tables
WHERE table_schema = 'elitea_runtime' AND table_name LIKE 'security_signal%'`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(tables) == 0 {
		t.Fatal("no security_signal table to search")
	}
	for _, table := range tables {
		var dump []byte
		if err := pool.QueryRow(ctx, fmt.Sprintf(
			`SELECT convert_to(COALESCE(jsonb_agg(to_jsonb(r))::text, ''), 'UTF8') FROM elitea_runtime.%s AS r`,
			pgx.Identifier{table}.Sanitize()),
		).Scan(&dump); err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(dump, []byte(deviceMarker)) {
			t.Fatalf("the planted marker reached %s", table)
		}
	}
}

func contractAt(v int64) *int64 { return &v }

// derivedDeviceSignals answers the device signals the commit's tool calls
// give, read the way the store reads them (localturn.DeviceStepOf in tool
// call order) and derived by the production producer.
func derivedDeviceSignals(t *testing.T, executionID, toolCalls string) []securitysignal.Input {
	t.Helper()
	var calls map[string]map[string]any
	if err := json.Unmarshal([]byte(toolCalls), &calls); err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 0, len(calls))
	for key := range calls {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	commit := localturn.DeviceCommit{
		ProjectID: objectids.ProjectIDFromTestNumber(1), ActorUserID: deviceUser, ExecutionID: executionID,
		SignalContract: localturn.SignalContractOutcomeKinds,
	}
	for _, key := range keys {
		if step, ok := localturn.DeviceStepOf(key, calls[key]); ok {
			commit.Steps = append(commit.Steps, step)
		}
	}
	return securitysignal.DeriveDeviceSignals(commit)
}

// ingestedEventIDs answers every signal event id ingest took: the ledger
// rows and the ids its coalescing windows folded. Signals of one type, one
// project and one person fold into the window of the first (ADR-0058
// decision 4): only the first writes a ledger row.
func ingestedEventIDs(t *testing.T, pool *pgxpool.Pool) map[string]bool {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT event_id::text FROM elitea_runtime.security_signals
UNION SELECT first_event_id::text FROM elitea_runtime.security_signal_windows
UNION SELECT unnest(folded_event_ids)::text FROM elitea_runtime.security_signal_windows`)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out
}

// assertAllIngested fails unless every derived signal was ingested (as a
// ledger row or folded into a window) and every stored device row is one of
// them.
func assertAllIngested(t *testing.T, pool *pgxpool.Pool, derived []securitysignal.Input) {
	t.Helper()
	ingested := ingestedEventIDs(t, pool)
	want := map[string]bool{}
	for _, in := range derived {
		want[in.EventID] = true
		if !ingested[in.EventID] {
			t.Errorf("%s of %v was not ingested", in.Type, in.Labels)
		}
	}
	for _, s := range storedDeviceSignals(t, pool, deviceTypes...) {
		if !want[s.EventID] {
			t.Errorf("stored %s %v was not derived from the commit", s.Signal.Type, s.Signal.Labels)
		}
	}
}

// A refused secure field in a computer step and in a browser step each give
// one device.secure_field_refused, severity medium, origin client, after
// the commit; with the person, the run and the labels. The two are the same
// type for the same person, so the second folds into the first's window.
func TestPostgresDeviceSecureFieldRefusedAfterTheCommit(t *testing.T) {
	h := newDeviceHarness(t)
	installDeviceSignals(t, keyedIngester())
	calls := deviceToolCalls([]deviceStep{
		{"computer", "refused_secure_field", "computer_type"},
		{"browser", "refused_secure_field", "browser_type"},
		{"computer", "ok", "computer_click"},
	})
	_, committed := h.commitTurn(contractAt(1), calls, nil)
	derived := derivedDeviceSignals(t, committed.ExecutionID, calls)
	toolkits := map[string]string{}
	for _, in := range derived {
		if in.Type != securitysignal.TypeDeviceSecureFieldRefused {
			t.Fatalf("derived %s, want only device.secure_field_refused", in.Type)
		}
		for _, l := range in.Labels {
			if v, ok := strings.CutPrefix(l, securitysignal.LabelToolkit); ok {
				toolkits[v] = strings.Join(in.Labels, ",")
			}
		}
	}
	if len(derived) != 2 || toolkits["computer"] == "" || toolkits["browser"] == "" {
		t.Fatalf("derived %d signals over toolkits %v, want one per refused step (computer and browser)", len(derived), toolkits)
	}
	if !strings.Contains(toolkits["computer"], securitysignal.LabelBundle+"com.example.notes") ||
		strings.Contains(toolkits["browser"], securitysignal.LabelBundle) {
		t.Fatalf("bundle labels %v: want the computer step's only", toolkits)
	}
	assertAllIngested(t, h.pool, derived)
	signals := storedDeviceSignals(t, h.pool, deviceTypes...)
	if len(signals) == 0 {
		t.Fatal("no ledger row")
	}
	for _, s := range signals {
		if s.Signal.Type != securitysignal.TypeDeviceSecureFieldRefused || s.Signal.Severity != securitysignal.SeverityMedium ||
			s.Signal.Origin != securitysignal.OriginClient || s.Signal.Disposition != securitysignal.DispositionBlocked ||
			s.ProjectGUID != objectids.ProjectIDFromTestNumber(1).String() {
			t.Fatalf("signal = %+v", s)
		}
		if s.Actor.Type != "user" || s.Actor.ID == "" || s.Actor.ID == strconv.FormatInt(deviceUser, 10) || s.Actor.Role != "subject" {
			t.Fatalf("actor %+v: want the person's surrogate", s.Actor)
		}
		if s.Correlation == nil || s.Correlation.CorrelationID != committed.ExecutionID {
			t.Fatalf("correlation %+v, want the run %s", s.Correlation, committed.ExecutionID)
		}
		if signalLabel(s, securitysignal.LabelOutcomeKind) != "refused_secure_field" {
			t.Fatalf("labels %v", s.Signal.Labels)
		}
	}
}

// Each device type is derived from its outcome kind and step kind; every
// other pair gives none. Same-type signals fold into one window, so the
// table reads the derived signals and checks each was ingested.
func TestPostgresDeviceSignalTypeTable(t *testing.T) {
	h := newDeviceHarness(t)
	installDeviceSignals(t, keyedIngester())
	cases := []struct {
		step deviceStep
		want string
	}{
		{deviceStep{"computer", "refused_policy", "c_policy"}, securitysignal.TypeDeviceComputerUseDenied},
		{deviceStep{"computer", "refused_scheme", "c_scheme"}, securitysignal.TypeDeviceComputerUseDenied},
		{deviceStep{"computer", "refused_egress", "c_egress"}, securitysignal.TypeDeviceComputerUseDenied},
		{deviceStep{"computer", "refused_secure_field", "c_secure"}, securitysignal.TypeDeviceSecureFieldRefused},
		{deviceStep{"computer", "declined", "c_declined"}, ""},
		{deviceStep{"computer", "rejected", "c_rejected"}, ""},
		{deviceStep{"computer", "failed", "c_failed"}, ""},
		{deviceStep{"computer", "ok", "c_ok"}, ""},
		{deviceStep{"browser", "refused_policy", "b_policy"}, securitysignal.TypeDeviceBrowserActionRejected},
		{deviceStep{"browser", "refused_scheme", "b_scheme"}, securitysignal.TypeDeviceBrowserActionRejected},
		{deviceStep{"browser", "refused_egress", "b_egress"}, securitysignal.TypeDeviceBrowserActionRejected},
		{deviceStep{"browser", "refused_secure_field", "b_secure"}, securitysignal.TypeDeviceSecureFieldRefused},
		{deviceStep{"browser", "declined", "b_declined"}, ""},
		{deviceStep{"browser", "ok", "b_ok"}, ""},
		{deviceStep{"local", "refused_policy", "l_policy"}, securitysignal.TypeDeviceLocalToolRejected},
		{deviceStep{"local", "refused_egress", "l_egress"}, securitysignal.TypeDeviceLocalToolRejected},
		{deviceStep{"local", "rejected", "l_rejected"}, ""},
		{deviceStep{"local", "failed", "l_failed"}, ""},
	}
	steps := make([]deviceStep, 0, len(cases))
	for _, c := range cases {
		steps = append(steps, c.step)
	}
	calls := deviceToolCalls(steps)
	_, committed := h.commitTurn(contractAt(1), calls, nil)
	derived := derivedDeviceSignals(t, committed.ExecutionID, calls)
	byTool := map[string][]string{}
	for _, in := range derived {
		var tool string
		for _, l := range in.Labels {
			if v, ok := strings.CutPrefix(l, securitysignal.LabelTool); ok {
				tool = v
			}
		}
		byTool[tool] = append(byTool[tool], in.Type)
		if in.Origin != securitysignal.OriginClient {
			t.Errorf("%s: origin %q, want client", tool, in.Origin)
		}
	}
	for _, c := range cases {
		got := byTool[c.step.tool]
		switch {
		case c.want == "" && len(got) != 0:
			t.Errorf("%s/%s gave %v, want none", c.step.toolkit, c.step.outcomeKind, got)
		case c.want != "" && (len(got) != 1 || got[0] != c.want):
			t.Errorf("%s/%s gave %v, want one %s", c.step.toolkit, c.step.outcomeKind, got, c.want)
		}
	}
	assertAllIngested(t, h.pool, derived)
	// One ledger row per type: the first of each folds the rest.
	stored := map[string]int{}
	for _, s := range storedDeviceSignals(t, h.pool, deviceTypes...) {
		stored[s.Signal.Type]++
		if s.Signal.Origin != securitysignal.OriginClient {
			t.Errorf("stored %s: origin %q, want client", s.Signal.Type, s.Signal.Origin)
		}
	}
	for _, typ := range deviceTypes {
		if stored[typ] != 1 {
			t.Errorf("ledger rows of %s = %d, want 1", typ, stored[typ])
		}
	}
}

// A commit below the contract gives no device signal and no
// tool.approval_rejected, and moves the skipped counter by one.
func TestPostgresOldContractCommitGivesNoSignal(t *testing.T) {
	h := newDeviceHarness(t)
	installDeviceSignals(t, keyedIngester())
	before := localturn.SignalsSkipped()
	h.commitTurn(nil, deviceToolCalls([]deviceStep{
		{"computer", "refused_secure_field", "computer_type"},
		{"browser", "refused_scheme", "browser_open"},
		{"local", "refused_policy", "shell"},
	}), []localturn.HITLExchange{{
		InterruptID: "approve-old", Kind: "command_approval", ToolRunID: "run-3", Prompt: "Run it?", Decision: "reject",
	}})
	if got := storedDeviceSignals(t, h.pool, slices.Concat(deviceTypes, []string{securitysignal.TypeApprovalRejected})...); len(got) != 0 {
		t.Fatalf("signals = %+v, want none below the contract", got)
	}
	if skipped := localturn.SignalsSkipped() - before; skipped != 1 {
		t.Fatalf("skipped commits = %d, want 1", skipped)
	}
	// The rejection is still in the approval ledger: only the signal is
	// gated.
	var rows int
	if err := h.pool.QueryRow(context.Background(), `
SELECT count(*) FROM elitea_runtime.approval_ledger WHERE interrupt_id = 'approve-old' AND outcome = 'rejected'`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("ledger rows = %d, want the rejection recorded", rows)
	}
}

// A desktop approval rejected in a commit at the contract gives one
// tool.approval_rejected with origin client.
func TestPostgresDesktopRejectionAtTheContract(t *testing.T) {
	h := newDeviceHarness(t)
	installDeviceSignals(t, keyedIngester())
	h.commitTurn(contractAt(1), deviceToolCalls([]deviceStep{{"local", "rejected", "shell"}}),
		[]localturn.HITLExchange{{
			InterruptID: "approve-new", Kind: "command_approval", ToolRunID: "run-1", Prompt: "Run it?", Decision: "reject",
		}})
	signals := storedDeviceSignals(t, h.pool, securitysignal.TypeApprovalRejected)
	if len(signals) != 1 || signals[0].Signal.Origin != securitysignal.OriginClient ||
		signalLabel(signals[0], securitysignal.LabelPath) != "desktop" {
		t.Fatalf("signals = %+v, want one on path desktop with origin client", signals)
	}
	// A rejected local step is the approval's signal, not a device signal.
	if got := storedDeviceSignals(t, h.pool, deviceTypes...); len(got) != 0 {
		t.Fatalf("device signals = %+v, want none for a rejected step", got)
	}
}

// No typed text, window title, element name, URL host or path, or
// screenshot field reaches a signal: the marker planted in all of them is in
// no stored row of any signal table.
func TestPostgresDeviceSignalsHoldNoContent(t *testing.T) {
	h := newDeviceHarness(t)
	installDeviceSignals(t, keyedIngester())
	h.commitTurn(contractAt(1), deviceToolCalls([]deviceStep{
		{"computer", "refused_secure_field", "computer_type"},
		{"computer", "refused_policy", "computer_click"},
		{"browser", "refused_egress", "browser_type"},
		{"local", "refused_policy", "shell"},
	}), nil)
	signals := storedDeviceSignals(t, h.pool, deviceTypes...)
	if len(signals) != 4 {
		t.Fatalf("signals = %d, want 4 (the search must not pass on an empty set)", len(signals))
	}
	for _, s := range signals {
		raw, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(raw, []byte(deviceMarker)) {
			t.Fatalf("the marker reached a signal: %s", raw)
		}
	}
	assertNoDeviceMarker(t, h.pool)
}

// A replayed commit (the same body again) gives no second signal.
func TestPostgresReplayedCommitGivesNoSecondSignal(t *testing.T) {
	h := newDeviceHarness(t)
	installDeviceSignals(t, keyedIngester())
	commit, _ := h.commitTurn(contractAt(1), deviceToolCalls([]deviceStep{
		{"computer", "refused_secure_field", "computer_type"},
		{"local", "refused_policy", "shell"},
	}), []localturn.HITLExchange{{
		InterruptID: "approve-replay", Kind: "command_approval", ToolRunID: "run-2", Prompt: "Run it?", Decision: "reject",
	}})
	types := slices.Concat(deviceTypes, []string{securitysignal.TypeApprovalRejected})
	first := storedDeviceSignals(t, h.pool, types...)
	if len(first) != 3 {
		t.Fatalf("signals = %d, want 3 (two device signals and the rejection)", len(first))
	}
	again, err := h.service.Commit(context.Background(), commit)
	if err != nil || again.Created {
		t.Fatalf("replayed commit = %+v, %v; want a replay", again, err)
	}
	if got := storedDeviceSignals(t, h.pool, types...); len(got) != len(first) {
		t.Fatalf("signals after the replay = %d, want %d", len(got), len(first))
	}
}

// A failure to store a signal does not fail the commit: an ingester that
// refuses (no deployment key), a hook whose statement fails and a hook that
// panics each leave the turn committed, with its messages and step records.
func TestPostgresDeviceSignalFailureKeepsTheCommit(t *testing.T) {
	steps := deviceToolCalls([]deviceStep{{"computer", "refused_secure_field", "computer_type"}})
	for name, install := range map[string]func(t *testing.T){
		"ingest refused": func(t *testing.T) {
			installDeviceSignals(t, securitysignal.NewIngester(securitysignal.IngesterConfig{Now: fixedSignalClock}))
		},
		"statement fails": func(t *testing.T) {
			t.Cleanup(localturn.InstallDeviceSignalHook(func(ctx context.Context, tx pgx.Tx, _ localturn.DeviceCommit) error {
				_, err := tx.Exec(ctx, `SELECT 1/0`)
				return err
			}))
		},
		"hook panics": func(t *testing.T) {
			t.Cleanup(localturn.InstallDeviceSignalHook(func(context.Context, pgx.Tx, localturn.DeviceCommit) error {
				panic("hook bug")
			}))
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newDeviceHarness(t)
			install(t)
			_, committed := h.commitTurn(contractAt(1), steps, nil)
			var messages, records int
			if err := h.pool.QueryRow(context.Background(), `
SELECT count(*) FROM p_1.chat_message_group WHERE uuid = $1::uuid`, committed.ResponseMessageID).Scan(&messages); err != nil {
				t.Fatal(err)
			}
			if err := h.pool.QueryRow(context.Background(), `
SELECT count(*) FROM elitea_runtime.run_steps WHERE run_id = $1::text AND kind = 'tool_call'`, committed.ExecutionID).Scan(&records); err != nil {
				t.Fatal(err)
			}
			if messages != 1 || records != 1 {
				t.Fatalf("answer rows = %d, step records = %d; want the commit kept", messages, records)
			}
			if got := storedDeviceSignals(t, h.pool, deviceTypes...); len(got) != 0 {
				t.Fatalf("signals = %+v, want none", got)
			}
		})
	}
}
