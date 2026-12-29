package pipelinetriggers_test

// Acceptance for both unattended entry points, against a real PostgreSQL.
//
// What a unit test cannot reach and this does:
//
//   - a credential really is scoped to ONE pipeline in ONE project. The
//     refusals below are the ones issue 192 says are the whole risk, and each
//     is driven through the HTTP route with a real row behind it rather than
//     asserted about a helper;
//   - the run this admits is the run the chat composer would have admitted. The
//     dispatch request is compared FIELD BY FIELD against a chat-started one,
//     and the rows it wrote are read back through the joins
//     ResolveCurrentApplicationTurn performs — which is the difference between
//     "rows were written" and "a turn can be admitted against them";
//   - the schedule tick's four outcomes each leave the row in the state the
//     settings tab reads, and only a DISPATCH moves `last_run`.
//
// The start use case is faked. Admitting a turn for real needs the whole
// runtime plane — outbox, command bus, a worker — which is not what this file
// is about: the seam under test is everything on THIS side of
// `StartCurrentApplication`.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/google/uuid"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/pipelinetriggers"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

const (
	homeProject  = "00000000-0000-0000-0000-000000000001"
	homeSchema   = "p_00000000000000000000000000000001"
	otherProject = "00000000-0000-0000-0000-000000000002"
	otherSchema  = "p_00000000000000000000000000000002"
)

var ownerUserID = objectids.UserIDFromTestNumber(41)

/* ── doubles ───────────────────────────────────────────────────────────── */

// fakeStart records the admission request and answers with a canned outcome.
type fakeStart struct {
	mu       sync.Mutex
	requests []agentexecutionapp.CurrentApplicationStartRequest
	outcome  agentexecutionapp.CurrentApplicationStartOutcome
	err      error
	// errFirst answers the first start only (a refusal at the start that the
	// handler answers by starting again).
	errFirst error
}

func (s *fakeStart) StartCurrentApplication(
	_ context.Context, request agentexecutionapp.CurrentApplicationStartRequest,
) (agentexecutionapp.CurrentApplicationStartOutcome, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// The real use case validates the request before anything else, and the
	// double does too. Without this a body the real start refuses — an empty
	// webhook before UI-PD-3 — passed here and 503'd in production.
	if err := request.Validate(); err != nil {
		return agentexecutionapp.CurrentApplicationStartOutcome{}, err
	}
	s.requests = append(s.requests, request)
	if s.errFirst != nil {
		err := s.errFirst
		s.errFirst = nil
		return agentexecutionapp.CurrentApplicationStartOutcome{}, err
	}
	return s.outcome, s.err
}

func (s *fakeStart) last() (agentexecutionapp.CurrentApplicationStartRequest, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.requests) == 0 {
		return agentexecutionapp.CurrentApplicationStartRequest{}, false
	}
	return s.requests[len(s.requests)-1], true
}

func (s *fakeStart) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.requests)
}

// memoryVault is the hidden bucket, in a map.
type memoryVault struct {
	mu      sync.Mutex
	entries map[string]string
	fail    bool
	// failDelete makes every delete fail, as a vault that is down does.
	failDelete bool
	// failDeleteOf makes the delete of the names it answers true for fail.
	failDeleteOf func(name string) bool
	// deletes counts the deletes asked of the vault.
	deletes int
}

func newMemoryVault() *memoryVault { return &memoryVault{entries: map[string]string{}} }

func (v *memoryVault) StoreAdminHiddenSecret(_ context.Context, name, value string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.fail {
		return fmt.Errorf("vault is closed")
	}
	v.entries[name] = value
	return nil
}

func (v *memoryVault) LookupAdminHiddenSecret(_ context.Context, name string) (string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	value, ok := v.entries[name]
	if !ok {
		return "", fmt.Errorf("no such secret")
	}
	return value, nil
}

func (v *memoryVault) DeleteAdminHiddenSecret(_ context.Context, name string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.deletes++
	if v.failDelete || (v.failDeleteOf != nil && v.failDeleteOf(name)) {
		return fmt.Errorf("vault is closed")
	}
	delete(v.entries, name)
	return nil
}

func (v *memoryVault) size() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.entries)
}

// fixedPermissions grants one permission to one user in one project.
type fixedPermissions struct {
	userID      objectids.UserID
	projectID   string
	permissions []string
}

func (p fixedPermissions) ResolvePermissions(
	_ context.Context, principal auth.User, _ string, projectID string,
) (auth.PermissionResolution, error) {
	if principal.UserID != p.userID.String() || projectID != p.projectID {
		return auth.PermissionResolution{}, nil
	}
	id, _ := objectids.Param[objectids.UserID](principal.UserID)
	return auth.PermissionResolution{UserID: id, Permissions: p.permissions}, nil
}

// recordingRecorder keeps every audit event.
type recordingRecorder struct {
	mu     sync.Mutex
	events []audit.Event
}

func (r *recordingRecorder) Record(_ context.Context, event audit.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
}

func (r *recordingRecorder) all() []audit.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]audit.Event(nil), r.events...)
}

/* ── harness ───────────────────────────────────────────────────────────── */

type harness struct {
	pool     *pgxpool.Pool
	start    *fakeStart
	vault    *memoryVault
	recorder *recordingRecorder
	handler  *pipelinetriggers.Handler
	router   chi.Router
	// versions counts the extra versions a test added, for unique names.
	versions int
}

// newHarness builds the handler with the run permission granted to ownerUserID
// in the HOME project only. That single fact is what most of the refusals
// below turn on.
func newHarness(t *testing.T) *harness {
	t.Helper()
	pool := newPool(t)
	start := &fakeStart{outcome: agentexecutionapp.CurrentApplicationStartOutcome{
		ExecutionID:       "execution-1",
		CommandID:         "command-1",
		ResponseMessageID: "11111111-1111-4111-8111-111111111111",
		Created:           true,
	}}
	vault := newMemoryVault()
	recorder := &recordingRecorder{}
	handler := pipelinetriggers.NewPlatformHandler(
		pool, start, vault,
		fixedPermissions{
			userID:      ownerUserID,
			projectID:   homeProject,
			permissions: []string{pipelinetriggers.RunPermission},
		},
		recorder, nil, nil, nil,
	)
	return &harness{pool: pool, start: start, vault: vault, recorder: recorder, handler: handler, router: mountRoutes(handler)}
}

// mountRoutes mounts every route this package serves.
//
// The SETTINGS routes are mounted WITHOUT the project permission gate the
// production router puts above them: those gates are pinned in
// internal/api/router_elitea_core_project_scope_test.go, and repeating them
// here would test the middleware twice and the handler not at all.
//
// The authenticated caller is injected the way the Auth middleware does it,
// because `created_by` and `author_id` come from the CONTEXT and never from a
// body, and a handler that read them from a body would pass a test that
// supplied one.
func mountRoutes(handler *pipelinetriggers.Handler) *chi.Mux {
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user := auth.User{
				ID:     ownerUserID.String(),
				UserID: ownerUserID.String(),
				Email:  "owner@example.com",
			}
			next.ServeHTTP(w, r.WithContext(auth.ContextWithUser(r.Context(), user)))
		})
	})
	router.Get("/api/v2/pipeline_schedules/prompt_lib/{projectID}/{versionID}", handler.GetSchedule)
	router.Put("/api/v2/pipeline_schedules/prompt_lib/{projectID}/{versionID}", handler.SaveSchedule)
	router.Delete("/api/v2/pipeline_schedules/prompt_lib/{projectID}/{versionID}", handler.DeleteSchedule)
	// The hooks route and its provider-suffixed twin, as router.go mounts them.
	router.Post(pipelinetriggers.WebhookPath, handler.Webhook)
	router.Post(pipelinetriggers.WebhookProviderPath, handler.Webhook)
	mountWebhookRoutes(router, handler)
	return router
}

func (h *harness) do(t *testing.T, method, target, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *strings.Reader
	if body == "" {
		reader = strings.NewReader("")
	} else {
		reader = strings.NewReader(body)
	}
	request := httptest.NewRequest(method, target, reader)
	request.Header.Set("Content-Type", "application/json")
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	recorder := httptest.NewRecorder()
	h.router.ServeHTTP(recorder, request)
	return recorder
}

func decode(t *testing.T, recorder *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %q: %v", recorder.Body.String(), err)
	}
	return body
}

// mintTrigger writes the row an old per-version trigger left behind, and its
// vault entry, the way the old route did before it was removed (issue 4561).
// Nothing creates such a row any more; the tests of the old address and of the
// clean-up need one to show that it is never served and that its secret goes.
// It returns the version id, the token id and the secret.
func (h *harness) mintTrigger(t *testing.T, project, schema, name string, owner objectids.UserID) (objectids.ApplicationVersionID, string, string) {
	t.Helper()
	versionID := seedPipeline(t, h.pool, schema, name, owner)
	var application objectids.ApplicationID
	if err := h.pool.QueryRow(context.Background(), fmt.Sprintf(
		`SELECT application_id FROM %s.application_versions WHERE id = $1`, schema), versionID).Scan(&application); err != nil {
		t.Fatalf("read the application of the version: %v", err)
	}
	tokenID := strings.ReplaceAll(uuid.NewString(), "-", "")
	secret := "old-secret-" + uuid.NewString()
	digest := sha256.Sum256([]byte(secret))
	secretName := pipelinetriggers.LegacyVaultSecretNameForTest(tokenID)
	if _, err := h.pool.Exec(context.Background(), fmt.Sprintf(`
INSERT INTO %s.pipeline_triggers (application_id, version_id, token_id, token_hash, secret_name, created_by)
VALUES ($1, $2, $3, $4, $5, $6)`, schema), application, versionID, tokenID, digest[:], secretName, owner); err != nil {
		t.Fatalf("seed the old trigger row: %v", err)
	}
	if err := h.vault.StoreAdminHiddenSecret(context.Background(), secretName, secret); err != nil {
		t.Fatalf("seed the old trigger secret: %v", err)
	}
	return versionID, tokenID, secret
}

func inboundTarget(project, tokenID string) string {
	return "/api/v2/pipeline_trigger/" + project + "/" + tokenID
}

/* ── the inbound trigger ───────────────────────────────────────────────── */

/* ── the settings routes ───────────────────────────────────────────────── */

// TestScheduleWriteRefusesAnExpressionTheRunnerCannotParse. An accepted
// unparseable cron would not error at run time — it would silently never fire.
func TestScheduleWriteRefusesAnExpressionTheRunnerCannotParse(t *testing.T) {
	h := newHarness(t)
	versionID := seedPipeline(t, h.pool, homeSchema, "Nightly report", ownerUserID)
	target := fmt.Sprintf("/api/v2/pipeline_schedules/prompt_lib/%s/%s", homeProject, versionID)

	for _, expression := range []string{"", "@daily", "* * *", "not a cron", "99 * * * *"} {
		body, _ := json.Marshal(map[string]any{"cron": expression, "active": true})
		response := h.do(t, http.MethodPut, target, string(body), nil)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("cron %q: status = %d, want 400; body = %s",
				expression, response.Code, response.Body.String())
		}
	}

	body, _ := json.Marshal(map[string]any{"cron": "0 3 * * *", "active": true, "input": "go"})
	response := h.do(t, http.MethodPut, target, string(body), nil)
	if response.Code != http.StatusOK {
		t.Fatalf("a five-field expression: status = %d, body = %s", response.Code, response.Body.String())
	}
	saved := decode(t, response)
	if saved["next_run"] == nil {
		t.Fatal("no next_run preview — a cron expression does not tell a person when it fires")
	}
	if saved["author_id"] != ownerUserID.String() {
		t.Fatalf("author_id = %v, want the authenticated caller %s", saved["author_id"], ownerUserID)
	}
}

/* ── the schedule tick ─────────────────────────────────────────────────── */

func (h *harness) saveSchedule(t *testing.T, versionID objectids.ApplicationVersionID, cron string, active bool) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"cron": cron, "active": active, "input": "scheduled"})
	response := h.do(t, http.MethodPut,
		fmt.Sprintf("/api/v2/pipeline_schedules/prompt_lib/%s/%s", homeProject, versionID),
		string(body), nil)
	if response.Code != http.StatusOK {
		t.Fatalf("save schedule: status = %d, body = %s", response.Code, response.Body.String())
	}
}

func (h *harness) readSchedule(t *testing.T, versionID objectids.ApplicationVersionID) map[string]any {
	t.Helper()
	return decode(t, h.do(t, http.MethodGet,
		fmt.Sprintf("/api/v2/pipeline_schedules/prompt_lib/%s/%s", homeProject, versionID), "", nil))
}

// TestScheduleTickDispatchesAndStampsOnlyOnDispatch covers three of the four
// outcomes in one pass, because they are the same claim from three sides: only
// a real dispatch may move `last_run`.
func TestScheduleTickDispatchesAndStampsOnlyOnDispatch(t *testing.T) {
	h := newHarness(t)
	versionID := seedPipeline(t, h.pool, homeSchema, "Nightly report", ownerUserID)
	h.saveSchedule(t, versionID, "*/5 * * * *", true)

	// FIVE SECONDS PAST A MINUTE BOUNDARY, not `time.Now()`.
	//
	// The "not due" step below asks one second later, and `next(last_run)` for
	// a per-minute cron is the NEXT minute boundary. A run started at
	// HH:MM:59.5 would therefore be due again one second later, and this test
	// would fail about once every sixty runs — on the clock, not on the code.
	now := time.Now().UTC().Truncate(time.Minute).Add(5 * time.Second)
	result, err := h.handler.RunDueSchedules(context.Background(), now)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.Dispatched != 1 {
		t.Fatalf("dispatched = %d, want 1 (%+v)", result.Dispatched, result)
	}
	request, ok := h.start.last()
	if !ok {
		t.Fatal("the tick dispatched nothing")
	}
	if request.ActorUserID != ownerUserID {
		t.Fatalf("ActorUserID = %s, want the schedule's author %s", request.ActorUserID, ownerUserID)
	}
	if request.UserInput != "scheduled" {
		t.Fatalf("UserInput = %q, want the schedule's stored input", request.UserInput)
	}
	after := h.readSchedule(t, versionID)
	if after["last_result"] != "dispatched" {
		t.Fatalf("last_result = %v, want dispatched", after["last_result"])
	}
	if after["last_run"] == nil {
		t.Fatal("a dispatch did not stamp last_run")
	}
	if after["last_execution_id"] != "execution-1" {
		t.Fatalf("last_execution_id = %v — a tenant must be able to find the run", after["last_execution_id"])
	}
	stamped := after["last_run"]

	// NOT DUE. `next(last_run) <= now` is false one second later, so nothing
	// happens and nothing is written.
	second, err := h.handler.RunDueSchedules(context.Background(), now.Add(time.Second))
	if err != nil {
		t.Fatalf("second tick: %v", err)
	}
	if second.Dispatched != 0 || second.Considered != 0 {
		t.Fatalf("a schedule that is not due was considered: %+v", second)
	}
	if h.readSchedule(t, versionID)["last_run"] != stamped {
		t.Fatal("a tick that dispatched nothing moved last_run")
	}

	// NO CATCH-UP STORM. Six hours later the row is due exactly ONCE, not once
	// per missed minute.
	third, err := h.handler.RunDueSchedules(context.Background(), now.Add(6*time.Hour))
	if err != nil {
		t.Fatalf("third tick: %v", err)
	}
	if third.Dispatched != 1 {
		t.Fatalf("dispatched = %d after a six-hour gap, want exactly 1 — a catch-up storm would land "+
			"the whole backlog on a platform that has just come back", third.Dispatched)
	}
}

// TestAScheduleWithNoInputDispatches is UI-PD-3 for the schedule origin. The
// settings dialog lets a person save a schedule with no input, and every tick
// of it used to fail with "the run could not be started".
func TestAScheduleWithNoInputDispatches(t *testing.T) {
	h := newHarness(t)
	versionID := seedPipeline(t, h.pool, homeSchema, "Nightly report", ownerUserID)
	body, _ := json.Marshal(map[string]any{"cron": "*/5 * * * *", "active": true, "input": ""})
	response := h.do(t, http.MethodPut,
		fmt.Sprintf("/api/v2/pipeline_schedules/prompt_lib/%s/%s", homeProject, versionID), string(body), nil)
	if response.Code != http.StatusOK {
		t.Fatalf("save schedule: status = %d, body = %s", response.Code, response.Body.String())
	}

	now := time.Now().UTC().Truncate(time.Minute).Add(5 * time.Second)
	result, err := h.handler.RunDueSchedules(context.Background(), now)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.Dispatched != 1 || result.Failed != 0 {
		t.Fatalf("result = %+v, want one dispatch and no failure", result)
	}
	request, ok := h.start.last()
	// Issue 3782: with no input the run starts with the fixed label, the
	// counterpart of `[Webhook triggered: ...]`.
	if !ok || request.UserInput != "[Scheduled execution triggered]" || !request.AllowEmptyUserInput {
		t.Fatalf("dispatch = %+v (present=%v), want the scheduled label, unattended", request, ok)
	}
	// Legacy issue 6802: a scheduled run is stamped as one, so the analytics
	// active-user reads do not count the schedule's author.
	if request.TriggerOrigin != executiondomain.TriggerOriginSchedule {
		t.Fatalf("TriggerOrigin = %q, want schedule", request.TriggerOrigin)
	}
	if after := h.readSchedule(t, versionID); after["last_result"] != "dispatched" {
		t.Fatalf("last_result = %v, want dispatched", after["last_result"])
	}
}

// TestAScheduledRunIsToldTheDateInTheScheduleZone: issue 4932. A schedule's
// own zone is the zone of the date its agents are told, and a schedule with
// none runs on UTC.
func TestAScheduledRunIsToldTheDateInTheScheduleZone(t *testing.T) {
	for _, tc := range []struct {
		name     string
		timezone any
		want     string
	}{
		{"a zone of its own", "Asia/Tokyo", "Asia/Tokyo"},
		{"no zone", nil, "UTC"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			versionID := seedPipeline(t, h.pool, homeSchema, "Nightly report", ownerUserID)
			payload := map[string]any{"cron": "*/5 * * * *", "active": true, "input": "go"}
			if tc.timezone != nil {
				payload["timezone"] = tc.timezone
			}
			body, _ := json.Marshal(payload)
			response := h.do(t, http.MethodPut,
				fmt.Sprintf("/api/v2/pipeline_schedules/prompt_lib/%s/%s", homeProject, versionID), string(body), nil)
			if response.Code != http.StatusOK {
				t.Fatalf("save schedule: status = %d, body = %s", response.Code, response.Body.String())
			}
			now := time.Now().UTC().Truncate(time.Minute).Add(5 * time.Second)
			if result, err := h.handler.RunDueSchedules(context.Background(), now); err != nil || result.Dispatched != 1 {
				t.Fatalf("tick: %+v, %v", result, err)
			}
			request, ok := h.start.last()
			if !ok || request.TimeZone != tc.want {
				t.Fatalf("time zone of the dispatch = %q (present=%v), want %q", request.TimeZone, ok, tc.want)
			}
		})
	}
}

// TestMaintenanceSuppressesDispatchAndStampsNothing. This is the rule that
// makes a maintenance window recoverable.
func TestMaintenanceSuppressesDispatchAndStampsNothing(t *testing.T) {
	h := newHarness(t)
	versionID := seedPipeline(t, h.pool, homeSchema, "Nightly report", ownerUserID)
	h.saveSchedule(t, versionID, "*/5 * * * *", true)
	setMaintenance(t, h.pool, true)

	now := time.Now().UTC().Truncate(time.Minute).Add(5 * time.Second)
	result, err := h.handler.RunDueSchedules(context.Background(), now)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if !result.Suppressed || result.Dispatched != 0 {
		t.Fatalf("maintenance did not suppress the pass: %+v", result)
	}
	if h.start.count() != 0 {
		t.Fatal("a run started while the platform was closed")
	}
	during := h.readSchedule(t, versionID)
	if during["last_run"] != nil {
		t.Fatal("a suppressed tick stamped last_run — the schedule's slot was silently consumed")
	}
	if during["last_result"] != nil {
		t.Fatalf("a suppressed tick wrote last_result = %v; the row's own state did not change",
			during["last_result"])
	}

	// The window closes and the schedule runs ONCE, promptly.
	setMaintenance(t, h.pool, false)
	after, err := h.handler.RunDueSchedules(context.Background(), now.Add(time.Minute))
	if err != nil {
		t.Fatalf("tick after the window: %v", err)
	}
	if after.Dispatched != 1 {
		t.Fatalf("dispatched = %d after the window closed, want 1", after.Dispatched)
	}
}

// TestOverlapIsSkippedAndReported. A pipeline slower than its own cron must not
// build a backlog behind a schedule nobody is watching.
func TestOverlapIsSkippedAndReported(t *testing.T) {
	h := newHarness(t)
	versionID := seedPipeline(t, h.pool, homeSchema, "Nightly report", ownerUserID)
	h.saveSchedule(t, versionID, "*/5 * * * *", true)

	now := time.Now().UTC().Truncate(5 * time.Minute).Add(5 * time.Second)
	if _, err := h.handler.RunDueSchedules(context.Background(), now); err != nil {
		t.Fatalf("first tick: %v", err)
	}
	request, _ := h.start.last()
	// The runtime's own projection: a response group that is still streaming is
	// what "the previous run has not finished" means.
	seedStreamingResponse(t, h.pool, homeSchema, request.ConversationUUID)
	before := h.start.count()
	firstRun := h.readSchedule(t, versionID)["last_run"]

	result, err := h.handler.RunDueSchedules(context.Background(), now.Add(5*time.Minute))
	if err != nil {
		t.Fatalf("second tick: %v", err)
	}
	if result.Dispatched != 0 || result.Skipped != 1 {
		t.Fatalf("an overlapping run was started: %+v", result)
	}
	if h.start.count() != before {
		t.Fatal("a second run was dispatched while the first was still streaming")
	}
	after := h.readSchedule(t, versionID)
	if after["last_result"] != "skipped_overlap" {
		t.Fatalf("last_result = %v, want skipped_overlap — a tenant must be able to see why "+
			"nothing ran", after["last_result"])
	}
	if after["last_run"] != firstRun {
		t.Fatal("a skipped tick moved last_run")
	}
	if after["last_result_detail"] == nil {
		t.Fatal("no reason was recorded for the skip")
	}
}

// TestAnAuthorWhoLostAccessStopsTheSchedule is the schedule half of rule 4, and
// the answer to "who does a scheduled run execute as".
func TestAnAuthorWhoLostAccessStopsTheSchedule(t *testing.T) {
	h := newHarness(t)
	versionID := seedPipeline(t, h.pool, homeSchema, "Nightly report", ownerUserID)
	h.saveSchedule(t, versionID, "*/5 * * * *", true)

	stripped := pipelinetriggers.NewPlatformHandler(
		h.pool, h.start, h.vault,
		fixedPermissions{userID: ownerUserID, projectID: homeProject, permissions: nil},
		h.recorder, nil, nil, nil,
	)
	result, err := stripped.RunDueSchedules(context.Background(), time.Now().UTC())
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.Dispatched != 0 || result.Skipped != 1 {
		t.Fatalf("a schedule fired for an author with no run permission: %+v", result)
	}
	if h.start.count() != 0 {
		t.Fatal("a run was dispatched for an author with no run permission")
	}
	after := h.readSchedule(t, versionID)
	if after["last_result"] != "skipped_unauthorized" {
		t.Fatalf("last_result = %v, want skipped_unauthorized", after["last_result"])
	}
	if after["last_run"] != nil {
		t.Fatal("a skipped tick stamped last_run")
	}
	// The operator-facing half. `schedule` is the event type the admin Audit
	// Trail files on its SYSTEM tab, which is where an unattended run belongs.
	var found bool
	for _, event := range h.recorder.all() {
		if event.EventType == "schedule" && strings.Contains(event.Action, "skipped_unauthorized") {
			found = true
		}
	}
	if !found {
		t.Fatal("no audit event for a schedule that stopped firing")
	}
}

// TestAnInactiveScheduleNeverFires.
func TestAnInactiveScheduleNeverFires(t *testing.T) {
	h := newHarness(t)
	versionID := seedPipeline(t, h.pool, homeSchema, "Nightly report", ownerUserID)
	h.saveSchedule(t, versionID, "*/5 * * * *", false)

	result, err := h.handler.RunDueSchedules(context.Background(), time.Now().UTC())
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if result.Considered != 0 || result.Dispatched != 0 {
		t.Fatalf("a disabled schedule was considered: %+v", result)
	}
}

/* ── database bootstrap ────────────────────────────────────────────────── */

func newPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	// A converted database: every migration, then the conversion of a fresh
	// install, so the tables hold GUIDs as a running deployment does (the shipped
	// tenant files alone would make number columns).
	database := dbtest.New(t)
	database.CreateProject(t, objectids.ProjectIDFromTestNumber(2), "Other")
	return database.Pool
}

// projectOfSchema is the project that a tenant schema belongs to: the owner of
// its applications and toolkits is the project.
func projectOfSchema(t *testing.T, schema string) objectids.ProjectID {
	t.Helper()
	text, ok := tenantschema.ProjectID(schema)
	if !ok {
		t.Fatalf("%q is not a tenant schema", schema)
	}
	project, err := objectids.ParseProjectID(text)
	if err != nil {
		t.Fatal(err)
	}
	return project
}

// seedPipeline writes one application and one PIPELINE version, and returns the
// version id. The `agent_type` matters: both entry points refuse a version that
// is not a pipeline.
func seedPipeline(t *testing.T, pool *pgxpool.Pool, schema, name string, owner objectids.UserID) objectids.ApplicationVersionID {
	t.Helper()
	ctx := context.Background()
	var applicationID objectids.ApplicationID
	if err := pool.QueryRow(ctx, fmt.Sprintf(
		`INSERT INTO %s.applications (name, description, owner_id, created_at, updated_at) VALUES ($1, '', $2, now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC') RETURNING id`, schema),
		name, projectOfSchema(t, schema)).Scan(&applicationID); err != nil {
		t.Fatalf("seed application: %v", err)
	}
	var versionID objectids.ApplicationVersionID
	if err := pool.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %s.application_versions (application_id, name, status, author_id, agent_type, llm_settings, created_at)
VALUES ($1, 'latest', 'published', $2, 'pipeline', '{}'::jsonb, now() AT TIME ZONE 'UTC')
RETURNING id`, schema), applicationID, owner).Scan(&versionID); err != nil {
		t.Fatalf("seed pipeline version: %v", err)
	}
	return versionID
}

// seedStreamingResponse writes what an UNFINISHED run leaves in the projection.
func seedStreamingResponse(t *testing.T, pool *pgxpool.Pool, schema, conversationUUID string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), fmt.Sprintf(`
INSERT INTO %[1]s.chat_message_group (id, conversation_id, author_participant_id, is_streaming, meta, created_at)
SELECT gen_random_uuid(), conversation.id, mapping.participant_id, TRUE, '{}'::jsonb, now() AT TIME ZONE 'UTC'
  FROM %[1]s.chat_conversations AS conversation
  JOIN %[1]s.chat_participant_mapping AS mapping ON mapping.conversation_id = conversation.id
 WHERE conversation.id = $1::uuid
 LIMIT 1`, schema), conversationUUID); err != nil {
		t.Fatalf("seed a streaming response group: %v", err)
	}
}

// setMaintenance writes the switch the admin Configuration page writes.
func setMaintenance(t *testing.T, pool *pgxpool.Pool, enabled bool) {
	t.Helper()
	value := "false"
	if enabled {
		value = "true"
	}
	if _, err := pool.Exec(context.Background(), `
INSERT INTO centry.platform_config (section, key, value, updated_at)
VALUES ('maintenance', 'maintenance_enabled', $1::jsonb, now() AT TIME ZONE 'UTC')
ON CONFLICT (section, key) DO UPDATE SET value = EXCLUDED.value`, value); err != nil {
		t.Fatalf("write the maintenance switch: %v", err)
	}
}

/* ── #970: the provider signature mode ─────────────────────────────────── */

// githubSignature is what a GitHub sender puts in `X-Hub-Signature-256`.
func githubSignature(secret, body string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}
