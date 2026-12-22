package repos

import (
	"encoding/json"
	"testing"
)

// #3757: the catalogue twin holds no skill rows, so a run from the Marketplace
// started without the skills the agent was published with. The run reads them
// from the publisher's clone, in the publisher's schema.
func TestCatalogueRunCarriesTheSkillsOfThePublishersClone(t *testing.T) {
	e := sourceVersionExecutor(t)
	e.nodes[41] = currentApplicationNestingTestNode(t, 41, 31, "agent")
	e.version.ApplicationVersionDetailsJson = `{"id":41,"application_id":31,"agent_type":"agent","status":"published","instructions":"Catalogue twin","meta":{"source_project_id":9,"source_version_id":"77"},"tools":[],"skills":[]}`
	scriptRootComposition(e, 1)
	e.rowResults = append(e.rowResults, scriptedRow{values: []any{[]byte(`[{"skill_id":5,"skill_version_id":6,"name":"house-rule","instructions":"Say TOKEN-A","published_with_agent":true}]`)}})
	store := &rootSourceProjectStore{rootSourceVersionExecutor: e}
	repo, err := newCurrentAgentStartRepository(store, 1)
	if err != nil {
		t.Fatal(err)
	}
	runtime, source, err := repo.resolveCatalogueApplicationSourceAndRuntime(t.Context(), currentCatalogueApplicationReference{applicationID: 31, versionID: 41})
	if err != nil {
		t.Fatal(err)
	}
	for name, details := range map[string]json.RawMessage{"runtime": runtime, "source": source} {
		var version struct {
			Skills []map[string]any `json:"skills"`
		}
		if err := json.Unmarshal(details, &version); err != nil || len(version.Skills) != 1 || version.Skills[0]["name"] != "house-rule" {
			t.Fatalf("%s skills = %s (%v)", name, details, err)
		}
	}
	// The catalogue schema, then the publisher's: the skills are read where the frozen text is.
	if len(store.projects) != 2 || store.projects[0] != 1 || store.projects[1] != 9 {
		t.Fatalf("projects read = %v, want the catalogue (1) then the publisher's (9)", store.projects)
	}
	last := e.rowCalls[len(e.rowCalls)-1]
	if len(last.args) != 1 || last.args[0] != int64(77) {
		t.Fatalf("skills read args = %v, want the source version 77", last.args)
	}
}

func TestCatalogueRunWithoutASourceReadsNoSkills(t *testing.T) {
	for _, meta := range []string{`{}`, `{"source_project_id":9}`, `{"source_project_id":0,"source_version_id":"4"}`, `{"source_project_id":9,"source_version_id":"x"}`} {
		details := json.RawMessage(`{"meta":` + meta + `}`)
		if _, _, ok := catalogueSourceOf(details); ok {
			t.Fatalf("meta %s names a source", meta)
		}
	}
}
