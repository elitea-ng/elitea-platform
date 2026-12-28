package agentmonitoring

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agentmonitoring"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// secret is the masked reading of a turn: a word of a chat. It must reach a
// response only for the evidence permission and only while consent allows.
const secret = "the user asked about their billing plan"

func (f *fakeStore) RunNowRefusal(context.Context, objectids.ProjectID, objectids.ApplicationID) error {
	return f.refusal
}

func (f *fakeStore) RunDetail(_ context.Context, _ objectids.ProjectID, applicationID objectids.ApplicationID, runID objectids.ObjectID) (agentmonitoring.RunDetail, error) {
	if applicationID != objectids.ApplicationIDFromTestNumber(5) || runID != objectids.ObjectIDFromTestNumber(9) {
		return agentmonitoring.RunDetail{}, agentmonitoring.ErrRunNotFound
	}
	score := 81.0
	return agentmonitoring.RunDetail{
		Run:   agentmonitoring.RunSummary{ID: objectids.ObjectIDFromTestNumber(9), Mode: "history", Status: "finished", Outcome: "passed", Headline: &score, Judged: 1},
		Turns: []agentmonitoring.TurnFigure{{ID: objectids.ObjectIDFromTestNumber(31), Label: "User 1", Status: "ok", Score: &score, HasText: true}},
	}, nil
}

func (f *fakeStore) TurnText(_ context.Context, _ objectids.ProjectID, applicationID objectids.ApplicationID, runID, turnID objectids.ObjectID, _ objectids.ObjectID) (agentmonitoring.TurnText, error) {
	if applicationID != objectids.ApplicationIDFromTestNumber(5) || runID != objectids.ObjectIDFromTestNumber(9) || turnID != objectids.ObjectIDFromTestNumber(31) {
		return agentmonitoring.TurnText{}, agentmonitoring.ErrRunNotFound
	}
	return agentmonitoring.TurnText{RunID: objectids.ObjectIDFromTestNumber(9), TurnID: objectids.ObjectIDFromTestNumber(31), ConversationUUID: "c-1", Rationale: secret}, nil
}

type fakeStarter struct {
	// ctxErr is the error of the context the last run was given.
	ctxErr  error
	mu      sync.Mutex
	targets []agentmonitoring.Target
	result  agentmonitoring.Result
	err     error
}

func (f *fakeStarter) RunNow(ctx context.Context, t agentmonitoring.Target) (agentmonitoring.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ctxErr = ctx.Err()
	f.targets = append(f.targets, t)
	return f.result, f.err
}

type fakeViewed struct {
	events []agentmonitoring.TurnViewEvent
	err    error
}

func (f *fakeViewed) TurnViewed(_ context.Context, e agentmonitoring.TurnViewEvent) error {
	if f.err != nil {
		return f.err
	}
	f.events = append(f.events, e)
	return nil
}

func serveRuns(store *fakeStore, gate fakeGate, starter Starter, viewed Viewed) chi.Router {
	holds := func(r *http.Request, permission string) (bool, error) {
		return apimw.HoldsResolvedPermission(roles, auth.PermissionModeDefault, permission)(r)
	}
	router := chi.NewRouter()
	h := New(store, gate, holds).WithRuns(starter, viewed)
	h.spawn = func(f func()) { f() }
	h.Mount(router, func(permission string) func(http.Handler) http.Handler {
		return apimw.RequireResolvedPermissions(roles, auth.PermissionModeDefault, permission)
	})
	return router
}

const (
	runBase  = "/projects/00000000-0000-0000-0000-000000000001/agent_monitoring/agents/00000000-0000-0000-0000-000000000005/runs"
	turnPath = runBase + "/00000000-0000-0000-0000-000000000009/turns/00000000-0000-0000-0000-000000000031"
)

// A person without the evidence permission sees figures and no text: the run
// read has no field for it and the turn route refuses before it reads.
func TestNoTextWithoutTheEvidencePermission(t *testing.T) {
	viewed := &fakeViewed{}
	router := serveRuns(&fakeStore{}, enabledGate(), &fakeStarter{}, viewed)
	session := auth.AuthenticationSourceSession

	for _, role := range []string{"admin", "editor"} {
		rec := call(router, http.MethodGet, runBase+"/00000000-0000-0000-0000-000000000009", role, session, "")
		if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), secret) || !strings.Contains(rec.Body.String(), `"has_text":true`) {
			t.Fatalf("%s run figures: %d %s", role, rec.Code, rec.Body)
		}
	}
	for _, role := range []string{"editor", "viewer", "stranger"} {
		rec := call(router, http.MethodGet, turnPath, role, session, "")
		if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), secret) {
			t.Fatalf("%s turn text: %d %s", role, rec.Code, rec.Body)
		}
	}
	if len(viewed.events) != 0 {
		t.Fatalf("a refused person left view events: %+v", viewed.events)
	}
	rec := call(router, http.MethodGet, turnPath, "admin", session, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), secret) {
		t.Fatalf("admin turn text: %d %s", rec.Code, rec.Body)
	}
	// The view is recorded with the viewer, the run and the conversation, no text.
	if len(viewed.events) != 1 || viewed.events[0].Viewer != objectids.UserIDFromTestNumber(7) || viewed.events[0].RunID != objectids.ObjectIDFromTestNumber(9) || viewed.events[0].ConversationUUID != "c-1" {
		t.Fatalf("events = %+v", viewed.events)
	}
}

// A turn is suppressed the moment the consent is withdrawn or the platform
// setting is off, before the sweeper has erased it; and a view that cannot be
// recorded serves nothing.
func TestTheTextStopsWithTheConsentAndNeedsItsAuditEvent(t *testing.T) {
	session := auth.AuthenticationSourceSession
	withdrawn := enabledGate()
	withdrawn.consent.Granted = false
	off := enabledGate()
	off.consent.PlatformEnabled = false
	for name, gate := range map[string]fakeGate{"withdrawn": withdrawn, "platform off": off} {
		viewed := &fakeViewed{}
		rec := call(serveRuns(&fakeStore{}, gate, nil, viewed), http.MethodGet, turnPath, "admin", session, "")
		if rec.Code != http.StatusConflict || strings.Contains(rec.Body.String(), secret) || len(viewed.events) != 0 {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	rec := call(serveRuns(&fakeStore{}, enabledGate(), nil, &fakeViewed{err: errors.New("audit down")}), http.MethodGet, turnPath, "admin", session, "")
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), secret) {
		t.Fatalf("a failing audit served the text: %d %s", rec.Code, rec.Body)
	}
	rec = call(serveRuns(&fakeStore{}, enabledGate(), nil, nil), http.MethodGet, turnPath, "admin", session, "")
	if rec.Code != http.StatusServiceUnavailable || strings.Contains(rec.Body.String(), secret) {
		t.Fatalf("no recorder: %d %s", rec.Code, rec.Body)
	}
}

// Another agent's run, or a run id of another agent, is not found.
func TestARunIsReadOnlyThroughItsOwnAgent(t *testing.T) {
	router := serveRuns(&fakeStore{}, enabledGate(), nil, &fakeViewed{})
	session := auth.AuthenticationSourceSession
	for _, path := range []string{
		"/projects/00000000-0000-0000-0000-000000000001/agent_monitoring/agents/00000000-0000-0000-0000-000000000006/runs/00000000-0000-0000-0000-000000000009", "/projects/00000000-0000-0000-0000-000000000001/agent_monitoring/agents/00000000-0000-0000-0000-000000000005/runs/10",
		"/projects/00000000-0000-0000-0000-000000000001/agent_monitoring/agents/00000000-0000-0000-0000-000000000006/runs/00000000-0000-0000-0000-000000000009/turns/00000000-0000-0000-0000-000000000031", "/projects/00000000-0000-0000-0000-000000000001/agent_monitoring/agents/00000000-0000-0000-0000-000000000005/runs/00000000-0000-0000-0000-000000000009/turns/32",
	} {
		if rec := call(router, http.MethodGet, path, "admin", session, ""); rec.Code != http.StatusNotFound {
			t.Fatalf("%s = %d", path, rec.Code)
		}
	}
}

// Run now is for the project's admin; it starts nothing for an editor or a
// viewer, and the person pressing it is the actor.
func TestRunNowIsForManagersAndTheCallerIsTheActor(t *testing.T) {
	starter := &fakeStarter{}
	router := serveRuns(&fakeStore{}, enabledGate(), starter, &fakeViewed{})
	session := auth.AuthenticationSourceSession
	for _, role := range []string{"editor", "viewer", "stranger"} {
		if rec := call(router, http.MethodPost, runBase, role, session, ""); rec.Code != http.StatusForbidden {
			t.Fatalf("%s run now = %d", role, rec.Code)
		}
	}
	if len(starter.targets) != 0 {
		t.Fatalf("a refused person started a run: %+v", starter.targets)
	}
	// The answer is 202 at once; the run goes on in the background.
	rec := call(router, http.MethodPost, runBase, "admin", session, "")
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), `"status":"accepted"`) {
		t.Fatalf("admin run now = %d %s", rec.Code, rec.Body)
	}
	if len(starter.targets) != 1 || starter.targets[0].Actor != objectids.UserIDFromTestNumber(7) || starter.targets[0].ProjectID != objectids.ProjectIDFromTestNumber(1) ||
		starter.targets[0].ApplicationID != objectids.ApplicationIDFromTestNumber(5) || starter.targets[0].Mode != "live" {
		t.Fatalf("targets = %+v", starter.targets)
	}
	// An agent that is not on the list is not started.
	if rec := call(router, http.MethodPost, "/projects/00000000-0000-0000-0000-000000000001/agent_monitoring/agents/00000000-0000-0000-0000-000000000006/runs", "admin", session, ""); rec.Code != http.StatusNotFound || len(starter.targets) != 1 {
		t.Fatalf("an unwatched agent: %d targets %d", rec.Code, len(starter.targets))
	}
}

// A run that is still going, or an agent run less than five minutes ago, is
// refused before anything is accepted, each with its own code.
func TestRunNowRefusesARunInProgressAndARunTooSoonWithTheirOwnCodes(t *testing.T) {
	session := auth.AuthenticationSourceSession
	for name, c := range map[string]struct {
		refusal error
		code    int
		want    string
	}{
		"in progress": {agentmonitoring.ErrRunInProgress, http.StatusConflict, "monitoring.run_in_progress"},
		"too soon":    {agentmonitoring.ErrRunTooSoon, http.StatusTooManyRequests, "monitoring.run_too_soon"},
		"failure":     {errors.New("boom"), http.StatusInternalServerError, "could not read or save"},
	} {
		starter := &fakeStarter{}
		rec := call(serveRuns(&fakeStore{refusal: c.refusal}, enabledGate(), starter, &fakeViewed{}), http.MethodPost, runBase, "admin", session, "")
		if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.want) || len(starter.targets) != 0 {
			t.Errorf("%s: %d %s starts %d", name, rec.Code, rec.Body, len(starter.targets))
		}
	}
	if rec := call(serveRuns(&fakeStore{}, enabledGate(), nil, nil), http.MethodPost, runBase, "admin", session, ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no starter: %d", rec.Code)
	}
}

// A run goes on when the browser or a proxy gives up waiting: the run is not
// given the request's cancellation, so it ends with its own end and not cut off
// half way with its agent's one running slot held.
func TestARunNowOutlivesItsRequest(t *testing.T) {
	starter := &fakeStarter{result: agentmonitoring.Result{RunID: objectids.ObjectIDFromTestNumber(4), Status: "finished", Outcome: "passed", Judged: 3}}
	router := serveRuns(&fakeStore{}, enabledGate(), starter, &fakeViewed{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodPost, runBase, nil).WithContext(ctx)
	req = req.WithContext(auth.ContextWithAuthenticatedUser(req.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007", Name: "admin", AuthType: "session"}, auth.AuthenticationSourceSession))
	router.ServeHTTP(httptest.NewRecorder(), req)
	if len(starter.targets) != 1 || starter.ctxErr != nil {
		t.Fatalf("targets %d, the run's context error = %v", len(starter.targets), starter.ctxErr)
	}
}
