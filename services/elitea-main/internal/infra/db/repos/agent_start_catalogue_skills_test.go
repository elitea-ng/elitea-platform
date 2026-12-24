package repos

import (
	"encoding/json"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// #3757: the catalogue twin holds no skill rows, so a run from the Marketplace
// started without the skills the agent was published with. The run reads them
// from the publisher's clone, in the publisher's schema.
func TestCatalogueRunCarriesTheSkillsOfThePublishersClone(t *testing.T) {
	e := sourceVersionExecutor(t)
	e.nodes[objectids.ApplicationVersionIDFromTestNumber(41)] = currentApplicationNestingTestNode(t, 41, 31, "agent")
	e.version.ApplicationVersionDetailsJson = `{"id":41,"application_id":"00000000-0000-0000-0000-000000000031","agent_type":"agent","status":"published","instructions":"Catalogue twin","meta":{},"tools":[],"skills":[{"skill_id":"00000000-0000-0000-0000-000000000001","name":"stale","instructions":"x"}]}`
	scriptRootComposition(e, 1)
	// The origin the publish wrote on the twin: project 9, clone 77 of application 5.
	e.rowResults = append(e.rowResults, scriptedRow{values: []any{objectids.ProjectIDFromTestNumber(9), objectids.ApplicationVersionIDFromTestNumber(77), objectids.ApplicationIDFromTestNumber(5)}})
	e.rowResults = append(e.rowResults, scriptedRow{values: []any{true}})
	e.rowResults = append(e.rowResults, scriptedRow{values: []any{[]byte(`[{"skill_id":"00000000-0000-0000-0000-000000000005","skill_version_id":"00000000-0000-0000-0000-000000000006","name":"house-rule","instructions":"Say TOKEN-A","published_with_agent":true}]`)}})
	store := &rootSourceProjectStore{rootSourceVersionExecutor: e}
	repo, err := newCurrentAgentStartRepository(store, objectids.ProjectIDFromTestNumber(1))
	if err != nil {
		t.Fatal(err)
	}
	runtime, source, err := repo.resolveCatalogueApplicationSourceAndRuntime(t.Context(), currentCatalogueApplicationReference{applicationID: objectids.ApplicationIDFromTestNumber(31), versionID: objectids.ApplicationVersionIDFromTestNumber(41)})
	if err != nil {
		t.Fatal(err)
	}
	for name, details := range map[string]json.RawMessage{"runtime": runtime, "source": source} {
		var version struct {
			Skills []map[string]any `json:"skills"`
		}
		// One entry, and the twin's own list is replaced, never added to (a regenerate or a continuation reads again).
		if err := json.Unmarshal(details, &version); err != nil || len(version.Skills) != 1 || version.Skills[0]["name"] != "house-rule" {
			t.Fatalf("%s skills = %s (%v)", name, details, err)
		}
	}
	// The catalogue schema, then the publisher's: the skills are read where the frozen text is.
	if len(store.projects) != 2 || store.projects[0] != objectids.ProjectIDFromTestNumber(1) || store.projects[1] != objectids.ProjectIDFromTestNumber(9) {
		t.Fatalf("projects read = %v, want the catalogue (1) then the publisher's (9)", store.projects)
	}
	last := e.rowCalls[len(e.rowCalls)-1]
	if len(last.args) != 3 || last.args[0] != objectids.ApplicationVersionIDFromTestNumber(77) || last.args[1] != objectids.ApplicationIDFromTestNumber(5) || last.args[2] != objectids.ProjectIDFromTestNumber(9) {
		t.Fatalf("skills read args = %v, want clone 77 of application 5 in project 9", last.args)
	}
}
