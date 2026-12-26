package repos

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/evaluation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

// Issue 4135 against a real migrated tenant schema: the rules of a case are
// stored, an edit that does not mention them keeps them, `null` clears them,
// the three built-in path dimensions exist, and a run freezes the rules.
func TestExpectedPathIsStoredKeptClearedAndFrozenIntoARun(t *testing.T) {
	f := newEvalRunFixture(t)
	datasets := evaluation.NewDatasetHandler(NewEvalDatasetsRepo(f.pool))
	router := chi.NewRouter()
	router.Put("/eval_dataset_case/prompt_lib/{projectID}/{datasetID}/{caseID}", datasets.UpdateCase)
	router.Get("/eval_dataset/prompt_lib/{projectID}/{datasetID}", datasets.Get)
	casePath := "/eval_dataset_case/prompt_lib/00000000-0000-0000-0000-000000000001/" + f.dataset + "/" + f.caseIDs[0]

	rulesOf := func() *evaluation.ExpectedPath {
		t.Helper()
		response := callEvalRoute(t, router, http.MethodGet, "/eval_dataset/prompt_lib/00000000-0000-0000-0000-000000000001/"+f.dataset, "")
		var detail evaluation.DatasetDetail
		if err := json.Unmarshal(response.Body.Bytes(), &detail); err != nil || response.Code != http.StatusOK {
			t.Fatalf("read dataset: %d %v", response.Code, err)
		}
		for _, testCase := range detail.Cases {
			if testCase.ID == f.caseIDs[0] {
				return testCase.ExpectedPath
			}
		}
		t.Fatal("case not found")
		return nil
	}

	// A project that states no rule has no new library row.
	dimensions := evaluation.NewHandler(NewEvalDimensionsRepo(f.pool))
	listRouter := chi.NewRouter()
	listRouter.Get("/eval_dimensions/prompt_lib/{projectID}", dimensions.List)
	if before := listEvalDimensions(t, listRouter, ""); len(before) != 0 {
		t.Fatalf("a project with no rules got library rows: %+v", before)
	}

	body := `{"input":"what is Go?","variables":{},"expected_path":{"required_calls":[{"tool":"getUser","arguments":{"id":1}}],"forbidden_tools":["getPost"],"max_tool_calls":3}}`
	if response := callEvalRoute(t, router, http.MethodPut, casePath, body); response.Code != http.StatusOK {
		t.Fatalf("store rules: %d %s", response.Code, response.Body.String())
	}
	rules := rulesOf()
	if rules == nil || rules.MaxToolCalls == nil || *rules.MaxToolCalls != 3 || rules.ForbiddenTools[0] != "getPost" || rules.RequiredCalls[0].Tool != "getUser" {
		t.Fatalf("stored rules = %+v", rules)
	}

	// An edit of the text that does not mention the rules (as Enhance with AI
	// writes one) must keep them.
	if response := callEvalRoute(t, router, http.MethodPut, casePath, `{"input":"what is Go, really?","variables":{}}`); response.Code != http.StatusOK {
		t.Fatalf("edit text: %d %s", response.Code, response.Body.String())
	}
	if rulesOf() == nil {
		t.Fatal("an edit that omitted expected_path dropped the rules")
	}

	// Saving the rules again does not add a second built-in row.
	if response := callEvalRoute(t, router, http.MethodPut, casePath, body); response.Code != http.StatusOK {
		t.Fatalf("store rules again: %d %s", response.Code, response.Body.String())
	}

	// The three built-in dimensions exist once each, one per group of rules.
	byRule := map[string]evaluation.Dimension{}
	library := listEvalDimensions(t, listRouter, "")
	groupOf := map[string]string{}
	rows, err := f.pool.Query(context.Background(), `SELECT id::text, COALESCE(path_rule, '') FROM `+dbtest.On(f.pool).Schema(postgresIntegrationTenantID)+`.eval_dimensions`)
	if err != nil {
		t.Fatalf("read the groups: %v", err)
	}
	for rows.Next() {
		var id, group string
		if err := rows.Scan(&id, &group); err != nil {
			t.Fatal(err)
		}
		groupOf[id] = group
	}
	rows.Close()
	for _, dimension := range library {
		if dimension.Tier == evaluation.TierPlatform && len(dimension.AllowedEngines) == 1 && dimension.AllowedEngines[0] == evaluation.EnginePath {
			byRule[groupOf[dimension.ID]] = dimension
		}
	}
	if len(library) != 3 || len(byRule) != 3 {
		t.Fatalf("the library holds %d rows (%d by rule), want the three built-in ones: %+v", len(library), len(byRule), library)
	}
	for _, group := range evaluation.PathGroups {
		dimension := byRule[group]
		if dimension.ID == "" || dimension.DefaultTarget == nil || *dimension.DefaultTarget != 1 {
			t.Fatalf("the built-in %s dimension is missing or wrong: %+v", group, dimension)
		}
	}

	// The run freezes the rules in its snapshot, and the group of the dimension.
	// The group is stored with the run and never leaves the server.
	run := f.startRun(t, byRule[evaluation.PathGroupForbiddenTools].ID)
	stored, err := f.repo.GetRun(context.Background(), "00000000-0000-0000-0000-000000000001", run.ID)
	if err != nil {
		t.Fatalf("read the stored run: %v", err)
	}
	if len(stored.Snapshot.Bindings) != 1 || stored.Snapshot.Bindings[0].Engine != evaluation.EnginePathGroup {
		t.Fatalf("the run's binding = %+v", stored.Snapshot.Bindings)
	}
	if got := stored.Snapshot.Dimensions[byRule[evaluation.PathGroupForbiddenTools].ID].PathRule; got != evaluation.PathGroupForbiddenTools {
		t.Fatalf("the snapshot kept group %q, want forbidden_tools", got)
	}
	frozen := f.readRun(t, run.ID).Snapshot
	if frozen.Dimensions[byRule[evaluation.PathGroupForbiddenTools].ID].PathRule != "" {
		t.Fatalf("the group of a path dimension left the server: %+v", frozen.Dimensions)
	}
	if len(frozen.Bindings) != 1 || frozen.Bindings[0].Engine != evaluation.EnginePath {
		t.Fatalf("the engine on the wire = %+v, the contract knows path", frozen.Bindings)
	}
	if frozen.Cases[0].ExpectedPath == nil || frozen.Cases[0].ExpectedPath.RequiredCalls[0].Tool != "getUser" {
		t.Fatalf("the run did not freeze the case's rules: %+v", frozen.Cases)
	}

	// Editing the case afterwards changes no finished or started run.
	if response := callEvalRoute(t, router, http.MethodPut, casePath, `{"input":"x","variables":{},"expected_path":null}`); response.Code != http.StatusOK {
		t.Fatalf("clear rules: %d %s", response.Code, response.Body.String())
	}
	if rulesOf() != nil {
		t.Fatal("null did not clear the rules")
	}
	if f.readRun(t, run.ID).Snapshot.Cases[0].ExpectedPath == nil {
		t.Fatal("clearing the case's rules changed a run that had started")
	}

	if response := callEvalRoute(t, router, http.MethodPut, casePath,
		`{"input":"x","variables":{},"expected_path":{"required_calls":[{"tool":"a"}],"forbidden_tools":["a"]}}`); response.Code != http.StatusBadRequest {
		t.Fatalf("a tool both required and forbidden: %d", response.Code)
	}
}
