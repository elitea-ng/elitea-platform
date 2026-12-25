package runcaps_test

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/runcaps"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

type fakeTierCaps struct {
	project, application int64
	err                  error
}

func (f *fakeTierCaps) TierCaps(_ context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID) (agentlifecycle.Tier, platformconfig.TierRunCaps, error) {
	f.project, f.application = testNumber(projectID), testNumber(applicationID)
	if f.err != nil {
		return "", platformconfig.TierRunCaps{}, f.err
	}
	tier := agentlifecycle.TierLow
	if applicationID == objectids.ApplicationIDFromTestNumber(42) {
		tier = agentlifecycle.TierHigh
	}
	return tier, platformconfig.TierRunCaps{MaxToolCalls: 200, MaxModelTurns: 50, MaxRecordsRead: 100000, MaxSpend: 5}, nil
}

func serveTierCaps(handler *runcaps.TierCapsHandler, path string) *httptest.ResponseRecorder {
	router := chi.NewRouter()
	router.Get("/elitea_core"+runcaps.TierCapsPath, handler.Read)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
	return recorder
}

func TestTierCapsReadAnswersTheTierAndEveryCap(t *testing.T) {
	reader := &fakeTierCaps{}
	recorder := serveTierCaps(runcaps.NewTierCapsHandler(reader), "/elitea_core/run_caps/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000042")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d %s, want 200", recorder.Code, recorder.Body)
	}
	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["tier"] != "high" || reader.project != 7 || reader.application != 42 {
		t.Errorf("body = %v, reader saw %d/%d", body, reader.project, reader.application)
	}
	caps, _ := body["caps"].(map[string]any)
	for name, want := range map[string]float64{"max_tool_calls": 200, "max_model_turns": 50, "max_records_read": 100000, "max_spend": 5} {
		if caps[name] != want {
			t.Errorf("caps.%s = %v, want %v", name, caps[name], want)
		}
	}
}

func TestTierCapsReadOfANewAgentAsksForApplicationZero(t *testing.T) {
	reader := &fakeTierCaps{}
	recorder := serveTierCaps(runcaps.NewTierCapsHandler(reader), "/elitea_core/run_caps/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000000")
	if recorder.Code != http.StatusOK || reader.application != 0 {
		t.Fatalf("status = %d, application = %d; want 200 and 0", recorder.Code, reader.application)
	}
}

// getNewAgentRunCaps: an agent that has no id yet has no application segment at
// all; the tier is the one of the nil GUID, which is a new agent.
func TestTierCapsReadOfAnAgentWithNoIDAsksForTheNilGUID(t *testing.T) {
	reader := &fakeTierCaps{}
	router := chi.NewRouter()
	router.Get("/elitea_core"+runcaps.TierCapsNewAgentPath, runcaps.NewTierCapsHandler(reader).Read)
	for path, want := range map[string]int{
		"/elitea_core/run_caps/prompt_lib/00000000-0000-0000-0000-000000000007": http.StatusOK,
		"/elitea_core/run_caps/prompt_lib/7":                                    http.StatusNotFound,
	} {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != want {
			t.Errorf("%s = %d %s, want %d", path, recorder.Code, recorder.Body, want)
		}
	}
	if reader.project != 7 || reader.application != 0 {
		t.Errorf("the reader saw %d/%d, want project 7 and the nil agent", reader.project, reader.application)
	}
}

func TestTierCapsReadRefusesABadIDAndReportsAFailedRead(t *testing.T) {
	for path, want := range map[string]int{
		"/elitea_core/run_caps/prompt_lib/x/00000000-0000-0000-0000-000000000001":  http.StatusNotFound,
		"/elitea_core/run_caps/prompt_lib/00000000-0000-0000-0000-000000000007/-1": http.StatusNotFound,
	} {
		if got := serveTierCaps(runcaps.NewTierCapsHandler(&fakeTierCaps{}), path).Code; got != want {
			t.Errorf("%s = %d, want %d", path, got, want)
		}
	}
	failing := &fakeTierCaps{err: errors.New("down")}
	if got := serveTierCaps(runcaps.NewTierCapsHandler(failing), "/elitea_core/run_caps/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000001").Code; got != http.StatusInternalServerError {
		t.Errorf("failed read = %d, want 500", got)
	}
	if got := serveTierCaps(runcaps.NewTierCapsHandler(nil), "/elitea_core/run_caps/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000001").Code; got != http.StatusServiceUnavailable {
		t.Errorf("no reader = %d, want 503", got)
	}
}
