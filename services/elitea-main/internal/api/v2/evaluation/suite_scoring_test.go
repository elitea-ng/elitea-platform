package evaluation

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

func startWithSuite(t *testing.T, suite Suite) (*fakeRunRepo, *httpResult) {
	t.Helper()
	repo, _ := twoCaseRun()
	suites := newFakeSuites()
	suites.rows[suite.ID] = suite
	handler := NewRunHandler(repo, dimensionLibrary{rows: []Dimension{aiLibraryDimension()}}, &recordingEnqueuer{}).WithSuites(suites)
	r := chi.NewRouter()
	r.Post("/eval_runs/prompt_lib/{projectID}", handler.Start)
	body := `{"dataset_id":"00000000-0000-0000-0000-000000000005","application_version_id":"00000000-0000-0000-0000-000000000009","dimension_ids":["00000000-0000-0000-0000-000000000003"]`
	if suite.ID != "" {
		body += `,"suite_id":"` + suite.ID + `"`
	}
	response := call(t, r, http.MethodPost, "/eval_runs/prompt_lib/00000000-0000-0000-0000-000000000001", body+"}")
	result := &httpResult{code: response.Code, body: response.Body.String()}
	if response.Code == http.StatusCreated {
		if err := json.Unmarshal(response.Body.Bytes(), &result.run); err != nil {
			t.Fatal(err)
		}
	}
	return repo, result
}

type httpResult struct {
	code int
	body string
	run  Run
}

func floatPtr(v float64) *float64 { return &v }
func textPtr(v string) *string    { return &v }

// Issue 4140: the weight and target a suite states reach the run's bindings;
// the library keeps its own values.
func TestRunStartAppliesTheSuiteWeightAndTargetToTheBindings(t *testing.T) {
	t.Parallel()

	_, result := startWithSuite(t, Suite{ID: oid(4), Name: "Strict", DimensionOverrides: DimensionOverrides{
		oid(3): {Weight: floatPtr(5), Target: floatPtr(3), TargetOperator: textPtr(">=")},
	}})
	if result.code != http.StatusCreated {
		t.Fatalf("start: %d %s", result.code, result.body)
	}
	binding := result.run.Snapshot.Bindings[0]
	if binding.Weight != 5 || binding.Target == nil || *binding.Target != 3 || binding.TargetOperator != ">=" {
		t.Fatalf("binding = %+v, want weight 5 and target >= 3 (library: weight 2, target >= 4)", binding)
	}
	overrides := result.run.Snapshot.SuiteOverrides
	if overrides == nil || len(overrides.Dimensions) != 1 || overrides.Dimensions[0] != oid(3) {
		t.Fatalf("suite_overrides = %+v", overrides)
	}
}

// A run with no suite, which is how a release gate and a schedule start, takes
// the library defaults and records no override.
func TestRunStartWithoutASuiteTakesTheLibraryDefaults(t *testing.T) {
	t.Parallel()

	repo, _ := twoCaseRun()
	handler := NewRunHandler(repo, dimensionLibrary{rows: []Dimension{aiLibraryDimension()}}, &recordingEnqueuer{})
	r := chi.NewRouter()
	r.Post("/eval_runs/prompt_lib/{projectID}", handler.Start)
	response := call(t, r, http.MethodPost, "/eval_runs/prompt_lib/00000000-0000-0000-0000-000000000001", `{"dataset_id":"00000000-0000-0000-0000-000000000005","application_version_id":"00000000-0000-0000-0000-000000000009","dimension_ids":["00000000-0000-0000-0000-000000000003"]}`)
	var run Run
	if err := json.Unmarshal(response.Body.Bytes(), &run); err != nil {
		t.Fatal(err)
	}
	binding := run.Snapshot.Bindings[0]
	if binding.Weight != 2 || binding.Target == nil || *binding.Target != 4 {
		t.Fatalf("binding = %+v, want the library weight 2 and target 4", binding)
	}
	if run.Snapshot.SuiteOverrides != nil || len(run.Snapshot.Cases) != 2 {
		t.Fatalf("a run with no suite carries overrides or lost cases: %+v", run.Snapshot)
	}
}

// Issue 4148: a case a suite leaves out is not in the run, and the dataset's
// own flag is untouched.
func TestRunStartLeavesOutTheCasesTheSuiteExcludes(t *testing.T) {
	t.Parallel()

	_, result := startWithSuite(t, Suite{ID: oid(4), Name: "Small", ExcludedCaseIDs: []string{oid(12)}})
	if result.code != http.StatusCreated {
		t.Fatalf("start: %d %s", result.code, result.body)
	}
	cases := result.run.Snapshot.Cases
	if len(cases) != 1 || cases[0].ID != oid(11) {
		t.Fatalf("cases = %+v, want only case 11", cases)
	}
	if result.run.Progress.Total != 1 {
		t.Errorf("progress total = %d, want 1", result.run.Progress.Total)
	}
	overrides := result.run.Snapshot.SuiteOverrides
	if overrides == nil || len(overrides.ExcludedCases) != 1 || overrides.ExcludedCases[0] != oid(12) {
		t.Fatalf("suite_overrides = %+v", overrides)
	}
}

// An id the dataset does not hold changes nothing and records nothing.
func TestRunStartIgnoresASuiteExclusionOfAnotherDatasetsCase(t *testing.T) {
	t.Parallel()

	_, result := startWithSuite(t, Suite{ID: oid(4), Name: "Other", ExcludedCaseIDs: []string{oid(900)}})
	if result.code != http.StatusCreated || len(result.run.Snapshot.Cases) != 2 || result.run.Snapshot.SuiteOverrides != nil {
		t.Fatalf("code %d, snapshot %+v", result.code, result.run.Snapshot)
	}
}

func TestRunStartRefusesASuiteThatLeavesNoCase(t *testing.T) {
	t.Parallel()

	repo, result := startWithSuite(t, Suite{ID: oid(4), Name: "None", ExcludedCaseIDs: []string{oid(11), oid(12)}})
	if result.code != http.StatusUnprocessableEntity || !strings.Contains(result.body, "leaves out every active case") {
		t.Fatalf("code %d: %s", result.code, result.body)
	}
	if len(repo.runs) != 1 {
		t.Errorf("a run was written for a suite that leaves no case: %d runs", len(repo.runs))
	}
}

// A target off the dimension's scale is refused at the start, naming the dimension.
func TestRunStartRefusesASuiteTargetOffTheScale(t *testing.T) {
	t.Parallel()

	_, result := startWithSuite(t, Suite{ID: oid(4), Name: "Off", DimensionOverrides: DimensionOverrides{
		oid(3): {Target: floatPtr(9), TargetOperator: textPtr(">=")},
	}})
	if result.code != http.StatusBadRequest || !strings.Contains(result.body, "Helpfulness") {
		t.Fatalf("code %d: %s", result.code, result.body)
	}
}

// The snapshot is a copy: editing the suite afterwards changes no run.
func TestSuiteEditAfterStartDoesNotChangeTheRun(t *testing.T) {
	t.Parallel()

	repo, _ := twoCaseRun()
	suites := newFakeSuites()
	suites.rows[oid(4)] = Suite{ID: oid(4), Name: "S", DimensionOverrides: DimensionOverrides{oid(3): {Weight: floatPtr(7)}}, ExcludedCaseIDs: []string{oid(12)}}
	handler := NewRunHandler(repo, dimensionLibrary{rows: []Dimension{aiLibraryDimension()}}, &recordingEnqueuer{}).WithSuites(suites)
	r := chi.NewRouter()
	r.Post("/eval_runs/prompt_lib/{projectID}", handler.Start)
	response := call(t, r, http.MethodPost, "/eval_runs/prompt_lib/00000000-0000-0000-0000-000000000001", `{"dataset_id":"00000000-0000-0000-0000-000000000005","application_version_id":"00000000-0000-0000-0000-000000000009","dimension_ids":["00000000-0000-0000-0000-000000000003"],"suite_id":"00000000-0000-0000-0000-000000000004"}`)
	var run Run
	if err := json.Unmarshal(response.Body.Bytes(), &run); err != nil {
		t.Fatal(err)
	}
	suites.rows[oid(4)] = Suite{ID: oid(4), Name: "S"}
	delete(suites.rows, oid(4))
	if run.Snapshot.Bindings[0].Weight != 7 || len(run.Snapshot.Cases) != 1 {
		t.Fatalf("snapshot = %+v", run.Snapshot)
	}
}

func TestSuiteOverridesValidation(t *testing.T) {
	t.Parallel()

	cases := map[string]DimensionOverrides{
		"weight zero":      {oid(3): {Weight: floatPtr(0)}},
		"weight too large": {oid(3): {Weight: floatPtr(1001)}},
		"target alone":     {oid(3): {Target: floatPtr(1)}},
		"operator alone":   {oid(3): {TargetOperator: textPtr(">=")}},
		"bad operator":     {oid(3): {Target: floatPtr(1), TargetOperator: textPtr("~")}},
		"not an id":        {"x": {Weight: floatPtr(1)}},
	}
	for name, overrides := range cases {
		if err := overrides.Validate(); err == nil {
			t.Errorf("%s: want a refusal", name)
		}
	}
	if err := (DimensionOverrides{oid(3): {Weight: floatPtr(1000), Target: floatPtr(2), TargetOperator: textPtr("<=")}}).Validate(); err != nil {
		t.Errorf("a valid override was refused: %v", err)
	}
	if err := ValidateCaseIDs([]string{oid(1), "abc"}); err == nil {
		t.Error("a case id that is no GUID was accepted")
	}
	if got := NormalizeCaseIDs([]string{oid(12), oid(3), oid(12), ""}); strings.Join(got, ",") != oid(3)+","+oid(12) {
		t.Errorf("NormalizeCaseIDs = %v", got)
	}
}

// Absent keeps what is stored; an empty value clears it.
func TestSuiteWriteAbsentKeepsAndEmptyClears(t *testing.T) {
	t.Parallel()

	var absent, empty SuiteWrite
	if err := json.Unmarshal([]byte(`{"name":"a"}`), &absent); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"name":"a","dimension_overrides":{},"excluded_case_ids":[]}`), &empty); err != nil {
		t.Fatal(err)
	}
	absent.Normalize()
	empty.Normalize()
	if absent.DimensionOverrides != nil || absent.ExcludedCaseIDs != nil {
		t.Error("an absent field must stay nil so the update keeps the stored value")
	}
	if empty.DimensionOverrides == nil || empty.ExcludedCaseIDs == nil {
		t.Error("an empty field must stay non-nil so the update clears the stored value")
	}
}

// Two runs that used different weights do not carry the same bindings, which is
// what a comparison reads.
func TestSuiteOverridesChangeTheHeadlineOfTheSameScores(t *testing.T) {
	t.Parallel()

	cells := []ScoredCell{{CaseID: oid(11), DimensionID: "a", Score: 100}, {CaseID: oid(11), DimensionID: "b", Score: 0}}
	equal := RunSnapshot{HeadlineRule: HeadlineRuleWeighted, Bindings: []SnapshotBinding{{DimensionID: "a", Weight: 1}, {DimensionID: "b", Weight: 1}}}
	heavy := RunSnapshot{HeadlineRule: HeadlineRuleWeighted, Bindings: []SnapshotBinding{{DimensionID: "a", Weight: 3}, {DimensionID: "b", Weight: 1}}}
	a, b := ComputeHeadline(equal, cells), ComputeHeadline(heavy, cells)
	if a == nil || b == nil || *a == *b {
		t.Fatalf("headlines = %v and %v: the weights of a run must change its headline", a, b)
	}
}

// Code dimensions (issue 4128) and suite overrides (issues 4140, 4148) meet at
// the run start: a suite re-weights a code dimension and sets its target on the
// dimension's own scale, and the validation code stays frozen in the snapshot.
func startCodeWithSuite(t *testing.T, queue *codeEnqueuer, suite Suite) (*fakeRunRepo, int, string) {
	t.Helper()
	repo, _ := twoCaseRun()
	suites := newFakeSuites()
	suites.rows[suite.ID] = suite
	handler := NewRunHandler(repo, dimensionLibrary{rows: []Dimension{codeLibraryDimension()}}, queue).WithSuites(suites)
	r := chi.NewRouter()
	r.Post("/eval_runs/prompt_lib/{projectID}", handler.Start)
	response := call(t, r, http.MethodPost, "/eval_runs/prompt_lib/00000000-0000-0000-0000-000000000001",
		`{"dataset_id":"00000000-0000-0000-0000-000000000005","application_version_id":"00000000-0000-0000-0000-000000000009","dimension_ids":["00000000-0000-0000-0000-000000000008"],"suite_id":"`+suite.ID+`"}`)
	return repo, response.Code, response.Body.String()
}

func TestRunStartAppliesASuiteOverrideToACodeDimensionAndKeepsItsCodeFrozen(t *testing.T) {
	t.Parallel()

	repo, code, body := startCodeWithSuite(t, &codeEnqueuer{}, Suite{ID: oid(4), Name: "Strict", DimensionOverrides: DimensionOverrides{
		oid(8): {Weight: floatPtr(3), Target: floatPtr(90), TargetOperator: textPtr(">=")},
	}})
	if code != http.StatusCreated {
		t.Fatalf("start: %d %s", code, body)
	}
	var created Run
	if err := json.Unmarshal([]byte(body), &created); err != nil {
		t.Fatal(err)
	}
	binding := created.Snapshot.Bindings[0]
	if binding.Engine != EngineCode || binding.Weight != 3 || binding.Target == nil || *binding.Target != 90 || binding.TargetOperator != ">=" {
		t.Fatalf("binding = %+v, want the code engine with weight 3 and target >= 90 (library: weight 1, no target)", binding)
	}
	if frozen := repo.run(created.ID).Snapshot.Dimensions[oid(8)]; frozen.Code != `result = 100.0` || frozen.ReturnContract != ReturnContractNumber {
		t.Errorf("frozen = %+v, want the code and the contract kept", frozen)
	}
}

func TestRunStartRefusesASuiteTargetOffACodeDimensionsScale(t *testing.T) {
	t.Parallel()

	_, code, body := startCodeWithSuite(t, &codeEnqueuer{}, Suite{ID: oid(4), Name: "Off", DimensionOverrides: DimensionOverrides{
		oid(8): {Target: floatPtr(150), TargetOperator: textPtr(">=")},
	}})
	if code != http.StatusBadRequest || !strings.Contains(body, "Marker") {
		t.Fatalf("code %d: %s", code, body)
	}
}

// A suite does not make a code dimension scorable where there is no sandbox:
// the refusal names the reason and nothing is written or queued.
func TestRunStartWithASuiteStillRefusesACodeDimensionWithoutASandbox(t *testing.T) {
	t.Parallel()

	queue := &codeEnqueuer{unavailable: ReasonNoCodeSandbox}
	repo, code, body := startCodeWithSuite(t, queue, Suite{ID: oid(4), Name: "Strict", DimensionOverrides: DimensionOverrides{
		oid(8): {Weight: floatPtr(3)},
	}})
	if code != http.StatusNotImplemented || !strings.Contains(body, "code sandbox") {
		t.Fatalf("code %d: %s", code, body)
	}
	if len(queue.enqueued) != 0 || len(repo.runs) != 1 {
		t.Error("a refused start wrote or enqueued a run")
	}
}
