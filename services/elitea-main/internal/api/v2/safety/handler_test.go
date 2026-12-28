package safety

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/pathproject"

	"github.com/go-chi/chi/v5"

	safetyapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

type fakeService struct {
	actors   []safetyapp.Actor
	requests []safetyapp.CreateRequest
	err      error
}

func (f *fakeService) Create(_ context.Context, actor safetyapp.Actor, request safetyapp.CreateRequest) (safetyapp.Suspension, error) {
	f.actors, f.requests = append(f.actors, actor), append(f.requests, request)
	if f.err != nil {
		return safetyapp.Suspension{}, f.err
	}
	return safetyapp.Suspension{ID: objectids.V4FromTestNumber[objectids.ObjectID](5), Target: request.Target, Reason: request.Reason, ActorID: actor.UserID,
		Source: safetyapp.SourceManual, ResumeRequires: safetyapp.ResumeAnyAdmin, CreatedAt: time.Unix(0, 0)}, nil
}

func (f *fakeService) Resume(_ context.Context, actor safetyapp.Actor, request safetyapp.ResumeRequest) (safetyapp.Suspension, error) {
	f.actors = append(f.actors, actor)
	if f.err != nil {
		return safetyapp.Suspension{}, f.err
	}
	now, by := time.Unix(10, 0), actor.UserID
	return safetyapp.Suspension{ID: request.ID, Target: safetyapp.Target{Scope: safetyapp.ScopePlatform},
		ResumedAt: &now, ResumedBy: &by}, nil
}

func (f *fakeService) List(_ context.Context, actor safetyapp.Actor, _ safetyapp.ListFilter) ([]safetyapp.Suspension, error) {
	f.actors = append(f.actors, actor)
	return nil, f.err
}

func router(t *testing.T, service Service) http.Handler {
	t.Helper()
	handler, err := NewHandler(service)
	if err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	r.Get("/console"+AdminPath, handler.AdminList)
	r.Post("/console"+AdminPath, handler.AdminCreate)
	r.Post("/console"+AdminResumePath, handler.AdminResume)
	r.Post("/core"+ProjectPath, handler.ProjectCreate)
	r.Post("/core"+ProjectResumePath, handler.ProjectResume)
	return r
}

func do(t *testing.T, h http.Handler, method, path, body string) (*httptest.ResponseRecorder, audit.Annotation) {
	t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	ctx, slot := audit.ContextWithAnnotationSlot(request.Context())
	ctx = auth.ContextWithUser(ctx, auth.User{ID: "00000000-0000-0000-0000-000000000042", UserID: "00000000-0000-0000-0000-000000000042"})
	recorder := httptest.NewRecorder()
	h.ServeHTTP(recorder, request.WithContext(ctx))
	annotation, _ := slot.Read()
	return recorder, annotation
}

func TestAdminCreateAnnotatesTheAuditRecordAndPassesTheConfirmation(t *testing.T) {
	t.Parallel()
	service := &fakeService{}
	recorder, annotation := do(t, router(t, service), http.MethodPost, "/console/execution_suspensions",
		`{"scope":"platform","reason":"incident","confirm":"STOP","resume_requires":"two_person"}`)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("status = %d %s", recorder.Code, recorder.Body)
	}
	if !service.actors[0].PlatformAdmin || service.actors[0].UserID != objectids.UserIDFromTestNumber(42) ||
		service.requests[0].Confirmation != "STOP" || service.requests[0].ResumeRequires != safetyapp.ResumeTwoPerson {
		t.Fatalf("actor = %+v, request = %+v", service.actors[0], service.requests[0])
	}
	if annotation.Action != AuditActionCreated || annotation.EntityType != "execution_suspension" ||
		annotation.EntityGUID == nil || annotation.EntityGUID.String() != objectids.V4FromTestNumber[objectids.ObjectID](5).String() || annotation.EntityName != "platform" {
		t.Fatalf("annotation = %+v", annotation)
	}
	var body Suspension
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || !body.Active || body.Scope != "platform" {
		t.Fatalf("body = %s", recorder.Body)
	}
}

func TestProjectSurfaceIsBoundToThePathProject(t *testing.T) {
	t.Parallel()
	service := &fakeService{}
	h := router(t, service)
	// The path names the project: the body has no field for one, its own or another.
	for _, project := range []string{G7, "00000000-0000-0000-0000-000000000008"} {
		recorder, _ := do(t, h, http.MethodPost, "/core/execution_suspensions/prompt_lib/00000000-0000-0000-0000-000000000007",
			`{"scope":"agent","project_id":"`+project+`","application_id":"00000000-0000-0000-0000-000000000003","reason":"x"}`)
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("project_id %s in the body: %d", project, recorder.Code)
		}
	}
	recorder, annotation := do(t, h, http.MethodPost, "/core/execution_suspensions/prompt_lib/00000000-0000-0000-0000-000000000007",
		`{"scope":"agent","application_id":"00000000-0000-0000-0000-000000000003","reason":"x"}`)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("status = %d %s", recorder.Code, recorder.Body)
	}
	actor, request := service.actors[0], service.requests[0]
	if actor.PlatformAdmin || actor.ProjectID != objectids.ProjectIDFromTestNumber(7) || request.Target.ProjectID != objectids.ProjectIDFromTestNumber(7) || request.Target.ApplicationID != objectids.ApplicationIDFromTestNumber(3) {
		t.Fatalf("actor = %+v, target = %+v", actor, request.Target)
	}
	if annotation.ProjectID == nil || *annotation.ProjectID != objectids.ProjectIDFromTestNumber(7) || annotation.EntityName != "agent:"+objectids.ApplicationIDFromTestNumber(3).String() {
		t.Fatalf("annotation = %+v", annotation)
	}
	recorder, _ = do(t, h, http.MethodPost, "/core/execution_suspensions/prompt_lib/00000000-0000-0000-0000-000000000007",
		`{"scope":"agent","reason":"x"}`)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("an agent stop without application_id: %d", recorder.Code)
	}
}

func TestErrorsMapToTypedAnswers(t *testing.T) {
	t.Parallel()
	cases := []struct {
		err    error
		status int
		code   string
	}{
		{safetyapp.ErrConfirmationRequired, http.StatusBadRequest, "confirmation_required"},
		{safetyapp.ErrResumeForbidden, http.StatusForbidden, "resume_forbidden"},
		{&safetyapp.AlreadySuspendedError{Existing: safetyapp.Suspension{ID: objectids.V4FromTestNumber[objectids.ObjectID](3), Target: safetyapp.Target{Scope: safetyapp.ScopePlatform}}}, http.StatusConflict, "already_suspended"},
		{safetyapp.ErrNotFound, http.StatusNotFound, ""},
		{safetyapp.ErrNotActive, http.StatusConflict, ""},
		{safetyapp.ErrScopeForbidden, http.StatusForbidden, ""},
	}
	for _, tc := range cases {
		recorder, annotation := do(t, router(t, &fakeService{err: tc.err}), http.MethodPost,
			"/console/execution_suspensions/"+objectids.V4FromTestNumber[objectids.ObjectID](9).String()+":resume", `{"reason":"fixed"}`)
		if recorder.Code != tc.status {
			t.Errorf("%v: status = %d, want %d", tc.err, recorder.Code, tc.status)
		}
		if tc.code != "" && !strings.Contains(recorder.Body.String(), `"code":"`+tc.code+`"`) {
			t.Errorf("%v: body = %s", tc.err, recorder.Body)
		}
		if annotation.Action != "" {
			t.Errorf("%v: a refused resume must not be annotated as a resume", tc.err)
		}
	}
	recorder, annotation := do(t, router(t, &fakeService{}), http.MethodPost, "/console/execution_suspensions/"+objectids.V4FromTestNumber[objectids.ObjectID](9).String()+":resume", "")
	if recorder.Code != http.StatusOK || annotation.Action != AuditActionResumed {
		t.Fatalf("resume with no body: %d %+v", recorder.Code, annotation)
	}
}

// The router mounts the routes unconditionally; a nil handler answers 503
// rather than panicking or admitting anything.
func TestNilHandlerAnswersUnavailable(t *testing.T) {
	t.Parallel()
	var handler *Handler
	r := chi.NewRouter()
	r.Post("/console"+AdminPath, handler.AdminCreate)
	r.Get("/core"+ProjectPath, handler.ProjectList)
	for _, request := range []*http.Request{
		httptest.NewRequest(http.MethodPost, "/console/execution_suspensions", strings.NewReader(`{}`)),
		httptest.NewRequest(http.MethodGet, "/core/execution_suspensions/prompt_lib/00000000-0000-0000-0000-000000000007", nil),
	} {
		recorder := httptest.NewRecorder()
		r.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s %s: status = %d", request.Method, request.URL.Path, recorder.Code)
		}
	}
}

// G7 is the text of objectids.ProjectIDFromTestNumber(7).
const G7 = "00000000-0000-0000-0000-000000000007"

// Project and application ids in a body are GUIDs: a number, upper case and the
// nil GUID are a 400 and never reach the service.

func TestCreateRefusesIDsThatAreNotGUIDs(t *testing.T) {
	t.Parallel()
	service := &fakeService{}
	h := router(t, service)
	for _, body := range []string{
		`{"scope":"project","project_id":7,"reason":"x"}`,
		`{"scope":"project","project_id":0,"reason":"x"}`,
		`{"scope":"project","project_id":"7","reason":"x"}`,
		`{"scope":"project","project_id":"00000000-0000-0000-0000-00000000000A","reason":"x"}`,
		`{"scope":"project","project_id":"00000000-0000-0000-0000-000000000000","reason":"x"}`,
		`{"scope":"agent","project_id":"` + G7 + `","application_id":-1,"reason":"x"}`,
		`{"scope":"agent","project_id":"` + G7 + `","application_id":"9223372036854775807","reason":"x"}`,
	} {
		recorder, _ := do(t, h, http.MethodPost, "/console/execution_suspensions", body)
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d %s", body, recorder.Code, recorder.Body)
		}
	}
	if len(service.requests) != 0 {
		t.Fatalf("a malformed id reached the service: %+v", service.requests)
	}
	recorder, _ := do(t, h, http.MethodPost, "/console/execution_suspensions",
		`{"scope":"project","project_id":"`+G7+`","reason":"x"}`)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("a project GUID: status = %d %s", recorder.Code, recorder.Body)
	}
}

// A path that is not a GUID names no project: the caller is a member of
// nothing there, never the admin surface (the zero id).
func TestProjectPathThatIsNotAGUIDIsAProjectNobodyHas(t *testing.T) {
	t.Parallel()
	for _, segment := range []string{"7", "0", "00000000-0000-0000-0000-00000000000A", "00000000-0000-0000-0000-000000000000"} {
		service := &fakeService{}
		h := router(t, service)
		do(t, h, http.MethodPost, "/core/execution_suspensions/prompt_lib/"+segment,
			`{"scope":"project","reason":"x"}`)
		if len(service.actors) != 1 {
			t.Fatalf("%s: the service saw %d calls", segment, len(service.actors))
		}
		if actor := service.actors[0]; actor.PlatformAdmin || actor.ProjectID.IsZero() || actor.ProjectID != pathproject.None {
			t.Fatalf("%s: actor = %+v, want the project nobody has", segment, actor)
		}
	}
}

// approvingService answers a resume as the first approval of a system
// two-person stop: the suspension stays active (ADR-0041 decision 2).
type approvingService struct {
	fakeService
	err error
}

func (a *approvingService) Resume(_ context.Context, _ safetyapp.Actor, request safetyapp.ResumeRequest) (safetyapp.Suspension, error) {
	by, at := objectids.UserIDFromTestNumber(42), time.Unix(20, 0)
	return safetyapp.Suspension{
		ID: request.ID, Target: safetyapp.Target{Scope: safetyapp.ScopeAgent, ProjectID: objectids.ProjectIDFromTestNumber(7), ApplicationID: objectids.ApplicationIDFromTestNumber(31)},
		Source: safetyapp.SourceBreaker, ResumeRequires: safetyapp.ResumeTwoPerson, CreatedAt: time.Unix(0, 0),
		Detail: map[string]any{"rule": "error_rate", "observed": 55.0, "threshold": 50.0, "unit": "percent",
			"tier": "critical", "window_runs": 20.0, "failed_runs": 11.0},
		ResumeApprovedBy: &by, ResumeApprovedAt: &at,
	}, a.err
}

func TestResumeOfASystemTwoPersonStop(t *testing.T) {
	t.Parallel()
	recorder, annotation := do(t, router(t, &approvingService{err: safetyapp.ErrResumeApprovalRecorded}),
		http.MethodPost, "/console/execution_suspensions/"+objectids.V4FromTestNumber[objectids.ObjectID](9).String()+":resume", "")
	if recorder.Code != http.StatusAccepted || annotation.Action != AuditActionResumeApproved {
		t.Fatalf("first approval: %d %+v %s", recorder.Code, annotation, recorder.Body)
	}
	var body Suspension
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || !body.Active || body.Breaker == nil ||
		body.Breaker.Rule != "error_rate" || body.Breaker.Observed != 55 || body.Breaker.FailedRuns == nil ||
		*body.Breaker.FailedRuns != 11 || body.ResumeApprovedBy == nil || *body.ResumeApprovedBy != objectids.UserIDFromTestNumber(42) {
		t.Fatalf("body = %s", recorder.Body)
	}
	if !strings.Contains(recorder.Body.String(), `"actor_id":null`) {
		t.Fatalf("a stop of the circuit breaker names a person: %s", recorder.Body)
	}
	recorder, annotation = do(t, router(t, &approvingService{err: safetyapp.ErrSecondPersonRequired}),
		http.MethodPost, "/console/execution_suspensions/"+objectids.V4FromTestNumber[objectids.ObjectID](9).String()+":resume", "")
	if recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), `"code":"second_person_required"`) ||
		annotation.Action != "" {
		t.Fatalf("same administrator again: %d %+v %s", recorder.Code, annotation, recorder.Body)
	}
}
