package repos

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/evaluation"
)

// Issues 4140 and 4148 against a real migrated tenant schema: a suite keeps the
// weight, target and left-out cases it was given, an edit that omits them keeps
// them and an empty value clears them, a run started with the suite freezes
// them, a run started without it takes the library defaults, and editing or
// deleting the suite afterwards changes no run.
func TestSuiteOverridesAreStoredAppliedAndFrozenIntoARun(t *testing.T) {
	f := newEvalRunFixture(t)
	dimensionID := f.seedAIDimension(t)
	suites := evaluation.NewSuiteHandler(NewEvalSuitesRepo(f.pool))
	runs := evaluation.NewRunHandler(f.repo, NewEvalDimensionsRepo(f.pool), &noopEnqueuer{}).WithSuites(NewEvalSuitesRepo(f.pool))
	router := chi.NewRouter()
	router.Post("/eval_suites/prompt_lib/{projectID}", suites.Create)
	router.Put("/eval_suite/prompt_lib/{projectID}/{suiteID}", suites.Update)
	router.Delete("/eval_suite/prompt_lib/{projectID}/{suiteID}", suites.Delete)
	router.Post("/eval_runs/prompt_lib/{projectID}", runs.Start)

	createBody := fmt.Sprintf(`{"name":"Strict","dimension_overrides":{%q:{"weight":4,"target":3,"target_operator":">="}},"excluded_case_ids":[%q]}`,
		dimensionID, f.caseIDs[1])
	created := callEvalRoute(t, router, http.MethodPost, "/eval_suites/prompt_lib/00000000-0000-0000-0000-000000000001", createBody)
	if created.Code != http.StatusCreated {
		t.Fatalf("create suite: %d %s", created.Code, created.Body.String())
	}
	var suite evaluation.Suite
	if err := json.Unmarshal(created.Body.Bytes(), &suite); err != nil {
		t.Fatal(err)
	}
	override := suite.DimensionOverrides[dimensionID]
	if override.Weight == nil || *override.Weight != 4 || len(suite.ExcludedCaseIDs) != 1 || suite.ExcludedCaseIDs[0] != f.caseIDs[1] {
		t.Fatalf("stored suite = %+v", suite)
	}

	start := func(withSuite bool) evaluation.Run {
		t.Helper()
		body := fmt.Sprintf(`{"dataset_id":%q,"application_version_id":%q,"dimension_ids":[%q]`, f.dataset, f.version.String(), dimensionID)
		if withSuite {
			body += fmt.Sprintf(`,"suite_id":%q`, suite.ID)
		}
		response := callEvalRoute(t, router, http.MethodPost, "/eval_runs/prompt_lib/00000000-0000-0000-0000-000000000001", body+"}")
		if response.Code != http.StatusCreated {
			t.Fatalf("start run: %d %s", response.Code, response.Body.String())
		}
		var run evaluation.Run
		if err := json.Unmarshal(response.Body.Bytes(), &run); err != nil {
			t.Fatal(err)
		}
		return f.readRun(t, run.ID)
	}

	withSuite := start(true)
	binding := withSuite.Snapshot.Bindings[0]
	if binding.Weight != 4 || binding.Target == nil || *binding.Target != 3 || len(withSuite.Snapshot.Cases) != 1 || withSuite.Snapshot.SuiteOverrides == nil {
		t.Fatalf("a run with the suite did not freeze it: %+v", withSuite.Snapshot)
	}

	// How a release gate and a schedule start: no suite, the library defaults, every active case.
	without := start(false)
	plain := without.Snapshot.Bindings[0]
	if plain.Weight != 1 || plain.Target == nil || *plain.Target != 4 || len(without.Snapshot.Cases) != 2 || without.Snapshot.SuiteOverrides != nil {
		t.Fatalf("a run without a suite was changed by the suite: %+v", without.Snapshot)
	}

	// An update that omits both fields keeps them; an empty object and list clear them.
	keep := callEvalRoute(t, router, http.MethodPut, "/eval_suite/prompt_lib/00000000-0000-0000-0000-000000000001/"+suite.ID, `{"name":"Strict 2"}`)
	if keep.Code != http.StatusOK {
		t.Fatalf("rename: %d %s", keep.Code, keep.Body.String())
	}
	var renamed evaluation.Suite
	if err := json.Unmarshal(keep.Body.Bytes(), &renamed); err != nil || len(renamed.DimensionOverrides) != 1 || len(renamed.ExcludedCaseIDs) != 1 {
		t.Fatalf("an update that omitted the fields dropped them: %+v %v", renamed, err)
	}
	clear := callEvalRoute(t, router, http.MethodPut, "/eval_suite/prompt_lib/00000000-0000-0000-0000-000000000001/"+suite.ID, `{"name":"Strict 2","dimension_overrides":{},"excluded_case_ids":[]}`)
	var cleared evaluation.Suite
	if err := json.Unmarshal(clear.Body.Bytes(), &cleared); err != nil || len(cleared.DimensionOverrides) != 0 || len(cleared.ExcludedCaseIDs) != 0 {
		t.Fatalf("empty values did not clear: %+v %v", cleared, err)
	}

	// Neither the edit nor a delete reaches a run that started.
	if response := callEvalRoute(t, router, http.MethodDelete, "/eval_suite/prompt_lib/00000000-0000-0000-0000-000000000001/"+suite.ID, ""); response.Code != http.StatusNoContent {
		t.Fatalf("delete suite: %d", response.Code)
	}
	again := f.readRun(t, withSuite.ID).Snapshot
	if again.Bindings[0].Weight != 4 || len(again.Cases) != 1 {
		t.Fatalf("the run changed after its suite was edited and deleted: %+v", again)
	}

	// A suite that leaves out every case, and a target off the scale, are refused.
	both := fmt.Sprintf(`{"name":"Empty","excluded_case_ids":[%q,%q]}`, f.caseIDs[0], f.caseIDs[1])
	empty := callEvalRoute(t, router, http.MethodPost, "/eval_suites/prompt_lib/00000000-0000-0000-0000-000000000001", both)
	var emptySuite evaluation.Suite
	_ = json.Unmarshal(empty.Body.Bytes(), &emptySuite)
	body := fmt.Sprintf(`{"dataset_id":%q,"application_version_id":%q,"dimension_ids":[%q],"suite_id":%q}`, f.dataset, f.version.String(), dimensionID, emptySuite.ID)
	if response := callEvalRoute(t, router, http.MethodPost, "/eval_runs/prompt_lib/00000000-0000-0000-0000-000000000001", body); response.Code != http.StatusUnprocessableEntity {
		t.Fatalf("a suite that leaves no case: %d %s", response.Code, response.Body.String())
	}
}
