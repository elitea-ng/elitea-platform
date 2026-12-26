package agentmonitoring

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agentmonitoring"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

type fakeAnalyst struct {
	got agentmonitoring.Analysis
	err error
	req []agentmonitoring.AnalysisRequest
}

func (f *fakeAnalyst) Analyze(_ context.Context, req agentmonitoring.AnalysisRequest) (agentmonitoring.Analysis, error) {
	f.req = append(f.req, req)
	return f.got, f.err
}

func serveAnalysis(analyst Analyst) chi.Router {
	holds := func(r *http.Request, permission string) (bool, error) {
		return apimw.HoldsResolvedPermission(roles, auth.PermissionModeDefault, permission)(r)
	}
	router := chi.NewRouter()
	New(&fakeStore{}, enabledGate(), holds).WithAnalyst(analyst).Mount(router, func(permission string) func(http.Handler) http.Handler {
		return apimw.RequireResolvedPermissions(roles, auth.PermissionModeDefault, permission)
	})
	return router
}

const analysisBody = `{"run_id":"00000000-0000-0000-0000-000000000009"}`

const analysesPath = "/projects/00000000-0000-0000-0000-000000000001/agent_monitoring/agents/00000000-0000-0000-0000-000000000005/analyses"

func sampleAnalysis() agentmonitoring.Analysis {
	return agentmonitoring.Analysis{
		RunID: objectids.ObjectIDFromTestNumber(9), VersionID: objectids.ApplicationVersionIDFromTestNumber(4), Considered: 9, Used: 2,
		Summary: "Summary.", Current: "Old text.",
		Findings: []agentmonitoring.Finding{{Rank: 1, Impact: "high", Title: "T", Detail: "D", Turns: []objectids.ObjectID{objectids.ObjectIDFromTestNumber(31)}}},
		Fix:      &agentmonitoring.InstructionFix{Rationale: "Why.", Instructions: "New text."},
	}
}

// Analyze with AI reads the readings of a run: the evidence permission alone
// opens it, and the person who asks is the actor that is charged.
func TestAnalysisIsForTheEvidencePermissionAndTheCallerIsCharged(t *testing.T) {
	analyst := &fakeAnalyst{got: sampleAnalysis()}
	router := serveAnalysis(analyst)
	session := auth.AuthenticationSourceSession
	for _, role := range []string{"editor", "viewer", "stranger"} {
		if rec := call(router, http.MethodPost, analysesPath, role, session, ""); rec.Code != http.StatusForbidden {
			t.Fatalf("%s analysis = %d", role, rec.Code)
		}
	}
	if len(analyst.req) != 0 {
		t.Fatalf("a refused person started an analysis: %+v", analyst.req)
	}
	rec := call(router, http.MethodPost, analysesPath, "admin", session, analysisBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin analysis = %d %s", rec.Code, rec.Body)
	}
	if len(analyst.req) != 1 || analyst.req[0].Actor != objectids.UserIDFromTestNumber(7) || analyst.req[0].ApplicationID != objectids.ApplicationIDFromTestNumber(5) {
		t.Fatalf("the caller is the actor: %+v", analyst.req)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"run_id", "version_id", "considered_turns", "used_turns", "summary", "findings", "current_instructions", "instruction_fix"} {
		if _, found := body[key]; !found {
			t.Errorf("the answer has no %q", key)
		}
	}
	// An id is once "id", never repeated or doubled with a uuid field.
	for _, key := range []string{"uuid", "application_id", "project_id"} {
		if _, found := body[key]; found {
			t.Errorf("the answer repeats %q", key)
		}
	}
}

// A malformed id, an agent that is not watched and a server without an analyst
// never reach the model and never answer 500.
func TestAnalysisRefusesBadIdsAndUnwatchedAgentsBeforeTheModel(t *testing.T) {
	analyst := &fakeAnalyst{got: sampleAnalysis()}
	router := serveAnalysis(analyst)
	session := auth.AuthenticationSourceSession
	for _, path := range []string{
		"/projects/00000000-0000-0000-0000-000000000001/agent_monitoring/agents/5/analyses",
		"/projects/00000000-0000-0000-0000-000000000001/agent_monitoring/agents/not-a-guid/analyses",
		"/projects/00000000-0000-0000-0000-000000000001/agent_monitoring/agents/00000000-0000-0000-0000-000000000006/analyses",
		"/projects/not-a-guid/agent_monitoring/agents/00000000-0000-0000-0000-000000000005/analyses",
	} {
		if rec := call(router, http.MethodPost, path, "admin", session, analysisBody); rec.Code != http.StatusNotFound {
			t.Fatalf("%s = %d %s", path, rec.Code, rec.Body)
		}
	}
	if len(analyst.req) != 0 {
		t.Fatalf("a bad address reached the model: %+v", analyst.req)
	}
	if rec := call(serveAnalysis(nil), http.MethodPost, analysesPath, "admin", session, analysisBody); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("without an analyst = %d", rec.Code)
	}
}

func TestAnalysisRefusalsAnswerTheirRegisteredCodes(t *testing.T) {
	for err, want := range map[error]struct {
		status int
		code   faults.Code
	}{
		agentmonitoring.ErrNoAnalysisRun:                                  {http.StatusConflict, faults.MonitoringAnalysisNoRun},
		agentmonitoring.ErrAnalysisCapReached:                             {http.StatusTooManyRequests, faults.MonitoringAnalysisCapReached},
		agentmonitoring.ErrAnalysisRunNotLatest:                           {http.StatusConflict, faults.MonitoringAnalysisRunNotLatest},
		agentmonitoring.ErrAnalysisVersionChanged:                         {http.StatusConflict, faults.MonitoringAnalysisVersionChanged},
		agentmonitoring.ErrAnalysisVersionGone:                            {http.StatusConflict, faults.MonitoringAnalysisVersionGone},
		agentmonitoring.ErrAnalysisAttemptsExhausted:                      {http.StatusTooManyRequests, faults.MonitoringAnalysisAttemptsExhausted},
		agentmonitoring.ErrBudgetExhausted:                                {http.StatusTooManyRequests, faults.MonitoringAnalysisBudgetExhausted},
		agentmonitoring.ErrAnalysisFailed:                                 {http.StatusBadGateway, faults.MonitoringAnalysisFailed},
		agentmonitoring.ErrGuardrailBlocked:                               {http.StatusBadGateway, faults.MonitoringAnalysisFailed},
		&agentmonitoring.Refusal{Code: faults.MonitoringConsentMissing}:   {http.StatusConflict, faults.MonitoringConsentMissing},
		&agentmonitoring.Refusal{Code: faults.MonitoringPlatformDisabled}: {http.StatusConflict, faults.MonitoringPlatformDisabled},
	} {
		router := serveAnalysis(&fakeAnalyst{err: err})
		rec := call(router, http.MethodPost, analysesPath, "admin", auth.AuthenticationSourceSession, analysisBody)
		if rec.Code != want.status || !strings.Contains(rec.Body.String(), string(want.code)) {
			t.Errorf("%v: %d %s", err, rec.Code, rec.Body)
		}
	}
	// Anything else is a 500 that names no cause.
	rec := call(serveAnalysis(&fakeAnalyst{err: errors.New("pg: password=hunter2")}), http.MethodPost, analysesPath, "admin", auth.AuthenticationSourceSession, analysisBody)
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "hunter2") {
		t.Fatalf("unknown error = %d %s", rec.Code, rec.Body)
	}
}

// The analysis returns the instructions of an agent version, so it needs the
// permission to read a version as well as the analyze one, checked on the server.
func TestAnalysisNeedsThePermissionToReadTheVersion(t *testing.T) {
	analyst := &fakeAnalyst{got: sampleAnalysis()}
	router := serveAnalysis(analyst)
	rec := call(router, http.MethodPost, analysesPath, "analyst", auth.AuthenticationSourceSession, analysisBody)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), string(faults.MonitoringAnalysisVersionForbidden)) {
		t.Fatalf("analyze without version read = %d %s", rec.Code, rec.Body)
	}
	if len(analyst.req) != 0 {
		t.Fatalf("a person without the version permission started an analysis: %+v", analyst.req)
	}
}

// The run to analyse is named by the caller; a body without a valid run id never
// reaches the analyst, and the id is passed on as given.
func TestAnalysisSendsTheRunIDAndRefusesABodyWithoutOne(t *testing.T) {
	analyst := &fakeAnalyst{got: sampleAnalysis()}
	router := serveAnalysis(analyst)
	session := auth.AuthenticationSourceSession
	for _, body := range []string{"", "{}", `{"run_id":"5"}`, `{"run_id":"nope"}`, "not json"} {
		if rec := call(router, http.MethodPost, analysesPath, "admin", session, body); rec.Code != http.StatusBadRequest {
			t.Fatalf("body %q = %d %s", body, rec.Code, rec.Body)
		}
	}
	if len(analyst.req) != 0 {
		t.Fatalf("a bad body reached the analyst: %+v", analyst.req)
	}
	if rec := call(router, http.MethodPost, analysesPath, "admin", session, analysisBody); rec.Code != http.StatusOK {
		t.Fatalf("a run id = %d %s", rec.Code, rec.Body)
	}
	if len(analyst.req) != 1 || analyst.req[0].RunID != objectids.ObjectIDFromTestNumber(9) {
		t.Fatalf("the run id must reach the analyst: %+v", analyst.req)
	}
}
