package middleware

// Unit coverage for the audit EMITTER's policy and event shape.
//
// Every case asserts an EVENT — which one, with which fields — never "no error
// was returned". The defect this whole change removes is a table that nothing
// writes, and "the middleware ran without panicking" is exactly the assertion
// that would have passed against that table for the last year.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// captureRecorder keeps every event so a test can assert its columns.
type captureRecorder struct {
	mu     sync.Mutex
	events []audit.Event
}

func (c *captureRecorder) Record(_ context.Context, event audit.Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, event)
}

func (c *captureRecorder) all() []audit.Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]audit.Event(nil), c.events...)
}

// auditTestRouter mounts the middleware over a handler that answers `status`
// and, if `annotate` is non-nil, annotates the request first.
func auditTestRouter(
	recorder audit.Recorder, pattern string, status int, annotate func(*http.Request),
) chi.Router {
	router := chi.NewRouter()
	router.Use(Audit(recorder))
	router.Handle(pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if annotate != nil {
			annotate(r)
		}
		w.WriteHeader(status)
	}))
	return router
}

func authenticatedRequest(method, target string) *http.Request {
	request := httptest.NewRequest(method, target, nil)
	return request.WithContext(auth.ContextWithUser(request.Context(), auth.User{
		ID: objectids.TokenIDFromTestNumber(77).String(), UserID: objectids.UserIDFromTestNumber(77).String(), Email: "admin@test.local", AuthType: "token",
	}))
}

/* ── DECISION 2: what is audited ────────────────────────────────────────── */

func TestAuditPolicySelectsAdministrativeMutationsAndRefusalsOnly(t *testing.T) {
	cases := []struct {
		name    string
		method  string
		path    string
		status  int
		audited bool
	}{
		{"admin mutation", http.MethodPut, "/api/v2/admin/user_suspend/administration/42", 200, true},
		{"admin delete", http.MethodDelete, "/api/v2/admin/users/administration/1", 200, true},
		{"secret write", http.MethodPost, "/api/v2/secrets/secret/administration/1/x", 200, true},
		{"credential config write", http.MethodPut, "/api/v2/configurations/configuration/1/9", 200, true},
		{"token issue", http.MethodPost, "/api/v2/auth/token/", 201, true},
		{"scim provisioning", http.MethodPost, "/api/v2/scim/v2/Users", 201, true},
		{"project lifecycle", http.MethodPost, "/api/v2/projects/project/administration", 200, true},
		{"budget change", http.MethodPut, "/api/v2/elitea_core/project_budget/administration/3/budget", 200, true},
		{"agent stop (kill switch)", http.MethodPost, "/api/v2/elitea_core/execution_suspensions/prompt_lib/7", 201, true},

		// Refusals on an audited surface are kept even though they are reads:
		// "who tried to reach something they could not" is the question.
		{"refused admin read", http.MethodGet, "/api/v2/admin/auth_users/administration", 403, true},
		{"unauthorized admin read", http.MethodGet, "/api/v2/admin/auth_users/administration", 401, true},

		// Successful reads are not. Highest volume, lowest information.
		{"successful admin read", http.MethodGet, "/api/v2/admin/auth_users/administration", 200, false},
		// Content CRUD is not administrative.
		{"content mutation", http.MethodPost, "/api/v2/elitea_core/pin/prompt_lib/1/agent/2", 200, false},
		{"notification write", http.MethodDelete, "/api/v2/notifications/notifications/prompt_lib/1", 200, false},
		// The model path is the gateway's request log, not this trail.
		{"llm proxy", http.MethodPost, "/llm/chat/completions", 200, false},
		// Auditing the telemetry intake would be a loop.
		{"tracing ingest", http.MethodPost, "/api/v2/tracing/otlp/prompt_lib/1", 200, false},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			recorder := &captureRecorder{}
			router := auditTestRouter(recorder, "/*", testCase.status, nil)

			response := httptest.NewRecorder()
			router.ServeHTTP(response, authenticatedRequest(testCase.method, testCase.path))

			events := recorder.all()
			if testCase.audited && len(events) != 1 {
				t.Fatalf("%s %s (%d) recorded %d events, want 1",
					testCase.method, testCase.path, testCase.status, len(events))
			}
			if !testCase.audited && len(events) != 0 {
				t.Fatalf("%s %s (%d) recorded %d events, want 0",
					testCase.method, testCase.path, testCase.status, len(events))
			}
		})
	}
}

/* ── the row the readers will render ────────────────────────────────────── */

func TestAuditEventCarriesTheColumnsTheAuditTrailReads(t *testing.T) {
	recorder := &captureRecorder{}
	router := auditTestRouter(recorder,
		"/api/v2/admin/user_suspend/{mode}/{userID}", http.StatusOK, nil)

	response := httptest.NewRecorder()
	router.ServeHTTP(response,
		authenticatedRequest(http.MethodPut, "/api/v2/admin/user_suspend/administration/42?project_id="+pid(8).String()))

	events := recorder.all()
	if len(events) != 1 {
		t.Fatalf("recorded %d events, want 1", len(events))
	}
	event := events[0]

	// event_type must be a value the SPA's tabs and palette know, or the row
	// lands in the table and is filtered straight back out.
	if event.EventType != "api" {
		t.Errorf("event_type = %q, want %q", event.EventType, "api")
	}
	// The route PATTERN, not the raw target: the raw target carries user id 42.
	const wantRoute = "/api/v2/admin/user_suspend/{mode}/{userID}"
	if event.HTTPRoute != wantRoute {
		t.Errorf("http_route = %q, want %q", event.HTTPRoute, wantRoute)
	}
	if event.Action != "PUT "+wantRoute {
		t.Errorf("action = %q, want %q", event.Action, "PUT "+wantRoute)
	}
	if event.HTTPMethod != http.MethodPut {
		t.Errorf("http_method = %q, want PUT", event.HTTPMethod)
	}
	if event.StatusCode == nil || *event.StatusCode != 200 {
		t.Errorf("status_code = %v, want 200", event.StatusCode)
	}
	if event.IsError {
		t.Error("is_error = true on a 200")
	}
	// duration_ms must be present: the heatmap excludes rows without one, so a
	// NULL here silently removes the row from half the page.
	if event.DurationMS == nil {
		t.Error("duration_ms is nil; the heatmap would drop this row")
	}
	if event.UserGUID == nil || *event.UserGUID != objectids.UserIDFromTestNumber(77) {
		t.Errorf("user_id = %v, want 77", event.UserGUID)
	}
	// ADR-0058 E11.1b: a person is named by the id; the row stores no
	// email and no label.
	if event.ActorLabel != "" {
		t.Errorf("actor_label = %q, want none for a user", event.ActorLabel)
	}
	if event.ProjectID == nil || *event.ProjectID != pid(8) {
		t.Errorf("project_id = %v, want %s (from the query parameter)", event.ProjectID, pid(8))
	}
	// The Traces view groups on trace_id IS NOT NULL. Empty here means that
	// whole view renders empty while Spans shows rows.
	if len(event.TraceID) != 32 || len(event.SpanID) != 16 {
		t.Errorf("trace/span identity = %q/%q, want 32/16 hex characters",
			event.TraceID, event.SpanID)
	}
}

// A request a legacy-format personal access token authenticated under
// ELITEA_PAT_LEGACY_FORMAT=warn carries credential_format = legacy (issue
// 2961); every other request carries none.
func TestAuditEventRecordsAWarnedLegacyToken(t *testing.T) {
	recorder := &captureRecorder{}
	router := auditTestRouter(recorder,
		"/api/v2/admin/user_suspend/{mode}/{userID}", http.StatusOK, nil)

	warned := httptest.NewRequest(http.MethodPut, "/api/v2/admin/user_suspend/administration/42", nil)
	warned = warned.WithContext(auth.ContextWithUser(warned.Context(), auth.User{
		ID: objectids.TokenIDFromTestNumber(77).String(), UserID: objectids.UserIDFromTestNumber(77).String(), AuthType: "token", LegacyFormatWarned: true,
	}))
	router.ServeHTTP(httptest.NewRecorder(), warned)
	router.ServeHTTP(httptest.NewRecorder(),
		authenticatedRequest(http.MethodPut, "/api/v2/admin/user_suspend/administration/42"))

	events := recorder.all()
	if len(events) != 2 {
		t.Fatalf("recorded %d events, want 2", len(events))
	}
	if events[0].CredentialFormat != audit.CredentialFormatLegacy {
		t.Errorf("warned credential_format = %q, want legacy", events[0].CredentialFormat)
	}
	if events[1].CredentialFormat != "" {
		t.Errorf("unwarned credential_format = %q, want none", events[1].CredentialFormat)
	}
}

// project_id is what feeds the admin Projects page's per-member activity strip
// (eliteacore/project_activity.go groups on it), so a row filed under no
// project disappears from that read entirely. The `{projectID}` URL parameter
// is the source 251 of this service's routes carry.
func TestAuditEventTakesProjectIDFromTheRouteParameter(t *testing.T) {
	recorder := &captureRecorder{}
	router := auditTestRouter(recorder,
		"/api/v2/secrets/secret/{mode}/{projectID}/{name}", http.StatusOK, nil)

	response := httptest.NewRecorder()
	router.ServeHTTP(response,
		authenticatedRequest(http.MethodPost, "/api/v2/secrets/secret/default/"+pid(314).String()+"/api-key"))

	events := recorder.all()
	if len(events) != 1 {
		t.Fatalf("recorded %d events, want 1", len(events))
	}
	if events[0].ProjectID == nil || *events[0].ProjectID != pid(314) {
		t.Fatalf("project_id = %v, want %s from {projectID}", events[0].ProjectID, pid(314))
	}
	// The secret's NAME must not leak into the row. http_route is the pattern,
	// and nothing here copies the raw target.
	if strings.Contains(events[0].HTTPRoute, "api-key") || strings.Contains(events[0].Action, "api-key") {
		t.Fatalf("the raw target leaked into the row: %q / %q", events[0].HTTPRoute, events[0].Action)
	}
}

func TestAuditEventMarksRefusalsAsErrors(t *testing.T) {
	recorder := &captureRecorder{}
	router := auditTestRouter(recorder, "/api/v2/admin/{rest}", http.StatusForbidden, nil)

	response := httptest.NewRecorder()
	router.ServeHTTP(response, authenticatedRequest(http.MethodGet, "/api/v2/admin/auth_users"))

	events := recorder.all()
	if len(events) != 1 {
		t.Fatalf("recorded %d events, want 1", len(events))
	}
	if !events[0].IsError {
		t.Error("is_error = false on a 403; the trail's error filter would hide the refusal")
	}
	if events[0].StatusCode == nil || *events[0].StatusCode != http.StatusForbidden {
		t.Errorf("status_code = %v, want 403", events[0].StatusCode)
	}
}

/* ── DECISION 1: the annotation escape hatch ────────────────────────────── */

func TestAuditAnnotationAddsDomainMeaningToTheRow(t *testing.T) {
	recorder := &captureRecorder{}
	router := auditTestRouter(recorder, "/api/v2/admin/user_suspend/{mode}/{userID}",
		http.StatusOK, func(r *http.Request) {
			audit.Annotate(r.Context(), audit.Annotation{
				Action:     "user.suspend",
				EntityType: "user",
				EntityID:   audit.ID(int64(42)),
				EntityName: "victim@test.local",
			})
		})

	response := httptest.NewRecorder()
	router.ServeHTTP(response,
		authenticatedRequest(http.MethodPut, "/api/v2/admin/user_suspend/administration/42"))

	events := recorder.all()
	if len(events) != 1 {
		t.Fatalf("recorded %d events, want 1", len(events))
	}
	event := events[0]
	if event.Action != "user.suspend" {
		t.Errorf("action = %q, want the annotated %q", event.Action, "user.suspend")
	}
	if event.EntityType != "user" || event.EntityID == nil || *event.EntityID != 42 {
		t.Errorf("entity = %q/%v, want user/42", event.EntityType, event.EntityID)
	}
	if event.EntityName != "victim@test.local" {
		t.Errorf("entity_name = %q", event.EntityName)
	}
	// The HTTP shape survives the annotation — the page shows both columns.
	if event.HTTPMethod != http.MethodPut || event.HTTPRoute == "" {
		t.Errorf("annotation erased the HTTP shape: %q %q", event.HTTPMethod, event.HTTPRoute)
	}
}

// The GUID of an annotated object reaches the row (ADR-0068).
func TestAuditAnnotationCarriesTheObjectGUID(t *testing.T) {
	agent := objectids.ApplicationIDFromTestNumber(42)
	event := audit.Event{}
	ApplyAnnotation(&event, audit.Annotation{EntityType: "application", EntityGUID: audit.GUID(agent)}, http.StatusOK, true)
	if event.EntityGUID == nil || event.EntityGUID.String() != agent.String() {
		t.Errorf("entity_guid = %v, want %s", event.EntityGUID, agent)
	}
	if event.EntityID != nil {
		t.Errorf("entity_id = %v, want none", *event.EntityID)
	}
}

// Annotate must be safe on a request the policy does not audit: a handler
// cannot be expected to know the policy, and a policy change must not be able
// to turn a handler into a panic.
func TestAnnotateOnAnUnauditedRequestIsANoOp(t *testing.T) {
	recorder := &captureRecorder{}
	router := auditTestRouter(recorder, "/*", http.StatusOK, func(r *http.Request) {
		audit.Annotate(r.Context(), audit.Annotation{Action: "content.pin"})
	})

	response := httptest.NewRecorder()
	router.ServeHTTP(response,
		authenticatedRequest(http.MethodPost, "/api/v2/elitea_core/pin/prompt_lib/1/agent/2"))

	if got := len(recorder.all()); got != 0 {
		t.Fatalf("recorded %d events on an unaudited surface, want 0", got)
	}
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.Code)
	}
}

/* ── DECISION 3: the emitter can never break the request ────────────────── */

// panickingRecorder stands in for any recorder fault. Record is documented as
// unable to fail the request; a recorder that panics is the loudest version of
// a fault, and it must still not reach the client — the response is already
// written by the time Record is called, so a panic here would surface as a
// broken connection on a request that succeeded.
type panickingRecorder struct{}

func (panickingRecorder) Record(context.Context, audit.Event) { panic("recorder fault") }

func TestAuditMiddlewareDoesNotMountWithoutARecorder(t *testing.T) {
	for name, recorder := range map[string]audit.Recorder{
		"nil interface": nil,
		// The typed-nil case: NewPostgresRecorder(nil, nil) returns a nil
		// *PostgresRecorder, which is NOT == nil as an interface.
		"typed nil": audit.NewPostgresRecorder(nil, nil),
	} {
		t.Run(name, func(t *testing.T) {
			var served bool
			handler := Audit(recorder)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				served = true
				w.WriteHeader(http.StatusOK)
			}))
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, authenticatedRequest(http.MethodPut, "/api/v2/admin/x"))
			if !served || response.Code != http.StatusOK {
				t.Fatalf("served = %v, status = %d; a nil recorder must be transparent",
					served, response.Code)
			}
		})
	}
}

// The response is fully written before Record is called, so a request whose
// audit write faults is still a completed request as far as the client is
// concerned. This asserts the ordering that guarantees it.
func TestAuditRecordRunsAfterTheResponseIsWritten(t *testing.T) {
	router := chi.NewRouter()
	router.Use(Audit(panickingRecorder{}))
	router.Put("/api/v2/admin/x", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	response := httptest.NewRecorder()
	defer func() {
		if recovered := recover(); recovered == nil {
			t.Fatal("expected the recorder's panic to propagate to the Recover middleware")
		}
		if response.Code != http.StatusNoContent {
			t.Errorf("status = %d, want 204 written before the recorder ran", response.Code)
		}
	}()
	router.ServeHTTP(response, authenticatedRequest(http.MethodPut, "/api/v2/admin/x"))
}

// A handler that panics on an audited mutation still writes its row, with
// status 500, and the panic still reaches the Recover middleware above
// (ADR-0059 R1.7, #2511). A GET that panics is no mutation and no refusal.
func TestAuditRecordsAMutationWhoseHandlerPanics(t *testing.T) {
	for _, tc := range []struct {
		method string
		rows   int
	}{{http.MethodPut, 1}, {http.MethodGet, 0}} {
		recorder := &captureRecorder{}
		router := chi.NewRouter()
		router.Use(Audit(recorder))
		router.MethodFunc(tc.method, "/api/v2/admin/x", func(http.ResponseWriter, *http.Request) {
			panic("handler failed")
		})
		func() {
			defer func() {
				if recovered := recover(); recovered != "handler failed" {
					t.Errorf("%s: recovered %v, want the handler's panic", tc.method, recovered)
				}
			}()
			router.ServeHTTP(httptest.NewRecorder(), authenticatedRequest(tc.method, "/api/v2/admin/x"))
		}()
		events := recorder.all()
		if len(events) != tc.rows {
			t.Fatalf("%s: %d rows, want %d", tc.method, len(events), tc.rows)
		}
		if tc.rows == 1 && (*events[0].StatusCode != http.StatusInternalServerError || !events[0].IsError ||
			events[0].Action != "PUT /api/v2/admin/x") {
			t.Errorf("row of a panicking PUT = %+v", events[0])
		}
	}
}

// A handler that wrote its status and then aborted (a client that dropped a
// stream: http.ErrAbortHandler) is recorded with the status the client got,
// not as a failure.
func TestAuditRecordsTheWrittenStatusOfAnAbortedMutation(t *testing.T) {
	recorder := &captureRecorder{}
	router := chi.NewRouter()
	router.Use(Audit(recorder))
	router.Put("/api/v2/admin/x", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		panic(http.ErrAbortHandler)
	})
	func() {
		defer func() {
			if recovered := recover(); recovered != http.ErrAbortHandler {
				t.Errorf("recovered %v, want http.ErrAbortHandler", recovered)
			}
		}()
		router.ServeHTTP(httptest.NewRecorder(), authenticatedRequest(http.MethodPut, "/api/v2/admin/x"))
	}()
	events := recorder.all()
	if len(events) != 1 || *events[0].StatusCode != http.StatusOK || events[0].IsError {
		t.Fatalf("rows = %+v; want one row with status 200, not an error", events)
	}
}

func TestAuditedSurfacesIsACopy(t *testing.T) {
	surfaces := AuditedSurfaces()
	if len(surfaces) == 0 {
		t.Fatal("AuditedSurfaces is empty")
	}
	surfaces[0] = "/mutated/"
	if AuditedSurfaces()[0] == "/mutated/" {
		t.Fatal("AuditedSurfaces hands out the package's own slice")
	}
}

/* ── non-user actors (shared migration 0135) ────────────────────────────── */

// A SCIM client has no user id. Its change must still name an actor, or the
// trail shows a provisioning change made by nobody.
func TestAuditRecordsANonUserActorWhenNoUserIsPresent(t *testing.T) {
	recorder := &captureRecorder{}
	router := auditTestRouter(recorder, "/*", http.StatusCreated, func(r *http.Request) {
		audit.Annotate(r.Context(), audit.Annotation{Actor: "scim:Entra ID"})
	})
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/v2/scim/v2/Users", nil))

	events := recorder.all()
	if len(events) != 1 {
		t.Fatalf("recorded %d events, want 1", len(events))
	}
	if events[0].UserGUID != nil || events[0].ActorLabel != "scim:Entra ID" {
		t.Fatalf("event actor = (%v, %q), want (nil, scim:Entra ID) in actor_label", events[0].UserGUID, events[0].ActorLabel)
	}
}

func TestAuditNeverReplacesAUserWithANonUserActor(t *testing.T) {
	recorder := &captureRecorder{}
	router := auditTestRouter(recorder, "/*", http.StatusOK, func(r *http.Request) {
		audit.Annotate(r.Context(), audit.Annotation{Actor: "scim:Entra ID"})
	})
	router.ServeHTTP(httptest.NewRecorder(), authenticatedRequest(http.MethodPost, "/api/v2/scim/v2/Users"))

	events := recorder.all()
	if len(events) != 1 || events[0].UserGUID == nil || events[0].ActorLabel != "" {
		t.Fatalf("events = %+v, want the user's id and no actor label", events)
	}
}

/* ── role use (ADR-0059 R1.4a, shared 0268) ─────────────────────────────── */

// Each credential kind of the credentials table (ADR-0059 decision 7) maps to
// its credential_kind value; the zero kind and a kind outside the table map to
// "" (NULL), never to a guess.
func TestCredentialKindColumnMapsEveryKindAndNothingElse(t *testing.T) {
	cases := map[auth.CredentialKind]string{
		auth.CredentialKindSession: audit.CredentialKindSession,
		auth.CredentialKindForm:    audit.CredentialKindForm,
		auth.CredentialKindSealed:  audit.CredentialKindSealed,
		auth.CredentialKindToken:   audit.CredentialKindToken,
		auth.CredentialKindNative:  audit.CredentialKindNative,
		auth.CredentialKindRun:     audit.CredentialKindRun,
		auth.CredentialKindSystem:  audit.CredentialKindSystem,
		auth.CredentialKindNone:    "",
		"api_key":                  "",
		"scim":                     "",
		"SESSION":                  "",
	}
	for kind, want := range cases {
		if got := CredentialKindColumn(kind); got != want {
			t.Errorf("CredentialKindColumn(%q) = %q, want %q", kind, got, want)
		}
		if want != "" && !audit.KnownCredentialKind(want) {
			t.Errorf("%q is not a credential_kind value", want)
		}
	}
}

func roleUseRequest(kind auth.CredentialKind) *http.Request {
	request := httptest.NewRequest(http.MethodPost, "/api/v2/admin/modes/administration", nil)
	return request.WithContext(auth.ContextWithUser(request.Context(), auth.User{
		ID: objectids.UserIDFromTestNumber(77).String(), UserID: objectids.UserIDFromTestNumber(77).String(), Email: "admin@test.local", CredentialKind: kind,
	}))
}

// A request that resolved the administration mode is an administration-mode
// row: it carries the roles the resolver recorded, the credential kind of the
// principal and the elevation id of the context accessor.
func TestAuditRecordsRoleUseOnAnAdministrationModeRow(t *testing.T) {
	const elevation = "0192f0c1-7b6e-7c3a-8f00-000000000001"
	override, missing := true, true
	recorder := &captureRecorder{}
	router := auditTestRouter(recorder, "/*", http.StatusOK, func(r *http.Request) {
		audit.RecordAdministration(r.Context(), audit.Administration{ActingRoles: []string{"admin", "llm_manager"}})
		audit.ContextWithElevationID(r.Context(), elevation)
		audit.Annotate(r.Context(), audit.Annotation{
			CentralOverride: override, ReasonCode: "incident", Reason: "INC-1", ReasonMissing: &missing,
		})
	})
	router.ServeHTTP(httptest.NewRecorder(), roleUseRequest(auth.CredentialKindForm))

	events := recorder.all()
	if len(events) != 1 {
		t.Fatalf("recorded %d events, want 1", len(events))
	}
	event := events[0]
	if strings.Join(event.ActingRoles, ",") != "admin,llm_manager" {
		t.Errorf("acting_roles = %v, want [admin llm_manager]", event.ActingRoles)
	}
	if event.CredentialKind != audit.CredentialKindForm {
		t.Errorf("credential_kind = %q, want form", event.CredentialKind)
	}
	if event.ElevationID != elevation {
		t.Errorf("elevation_id = %q, want %q", event.ElevationID, elevation)
	}
	if !event.CentralOverride || event.ReasonCode != "incident" ||
		event.Reason != "INC-1" || event.ReasonMissing == nil || !*event.ReasonMissing {
		t.Errorf("annotation fields = %+v", event)
	}
}

// A request that never resolved the administration mode writes NULL in every
// role-use column, whatever credential it carried.
func TestAuditLeavesRoleUseNullWithoutAnAdministrationResolution(t *testing.T) {
	recorder := &captureRecorder{}
	router := auditTestRouter(recorder, "/*", http.StatusOK, nil)
	router.ServeHTTP(httptest.NewRecorder(), roleUseRequest(auth.CredentialKindToken))

	events := recorder.all()
	if len(events) != 1 {
		t.Fatalf("recorded %d events, want 1", len(events))
	}
	if events[0].ActingRoles != nil || events[0].CredentialKind != "" || events[0].ElevationID != "" {
		t.Errorf("role use on a row with no administration resolution = %+v, want NULLs", events[0])
	}
}

// A credential that acts with no role writes {}, not NULL: the resolution ran
// and found none.
func TestAuditRecordsAnEmptyRoleSetAsEmpty(t *testing.T) {
	recorder := &captureRecorder{}
	router := auditTestRouter(recorder, "/*", http.StatusForbidden, func(r *http.Request) {
		audit.RecordAdministration(r.Context(), audit.Administration{})
	})
	router.ServeHTTP(httptest.NewRecorder(), roleUseRequest(auth.CredentialKindRun))

	events := recorder.all()
	if len(events) != 1 || events[0].ActingRoles == nil || len(events[0].ActingRoles) != 0 {
		t.Fatalf("events = %+v, want acting_roles {}", events)
	}
	if events[0].CredentialKind != audit.CredentialKindRun {
		t.Errorf("credential_kind = %q, want run", events[0].CredentialKind)
	}
}

// An unknown principal kind on an administration-mode row writes NULL.
func TestAuditWritesNullForAnUnknownCredentialKind(t *testing.T) {
	recorder := &captureRecorder{}
	router := auditTestRouter(recorder, "/*", http.StatusOK, func(r *http.Request) {
		audit.RecordAdministration(r.Context(), audit.Administration{ActingRoles: []string{"admin"}})
	})
	router.ServeHTTP(httptest.NewRecorder(), roleUseRequest("api_key"))

	events := recorder.all()
	if len(events) != 1 || events[0].CredentialKind != "" {
		t.Fatalf("events = %+v, want credential_kind NULL", events)
	}
}

// A SCIM client never reaches the resolver; its row carries the kind `scim`
// from the annotation, and a user principal is never given it.
func TestAuditRecordsTheSCIMCredentialKind(t *testing.T) {
	recorder := &captureRecorder{}
	annotate := func(r *http.Request) {
		audit.Annotate(r.Context(), audit.Annotation{Actor: "scim:Entra ID", ActorCredentialKind: audit.CredentialKindSCIM})
	}
	router := auditTestRouter(recorder, "/*", http.StatusCreated, annotate)
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/v2/scim/v2/Users", nil))
	router.ServeHTTP(httptest.NewRecorder(), authenticatedRequest(http.MethodPost, "/api/v2/scim/v2/Users"))

	events := recorder.all()
	if len(events) != 2 {
		t.Fatalf("recorded %d events, want 2", len(events))
	}
	if events[0].CredentialKind != audit.CredentialKindSCIM {
		t.Errorf("SCIM row credential_kind = %q, want scim", events[0].CredentialKind)
	}
	if events[1].CredentialKind != "" {
		t.Errorf("user row credential_kind = %q, want NULL", events[1].CredentialKind)
	}
}
