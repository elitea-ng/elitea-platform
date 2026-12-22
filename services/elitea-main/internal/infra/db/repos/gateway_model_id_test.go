package repos

import (
	"encoding/json"
	"os"
	"testing"

	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
)

// TestTheCatalogueStatesTheIDTheGatewayLists reads the rows the gateway's own
// test reads (llmproxy/gateway_model_id_test.go) through the row mapping and
// the catalogue builder. Every id the gateway lists is stated once, on the
// model it serves (issue 4291).
func TestTheCatalogueStatesTheIDTheGatewayLists(t *testing.T) {
	raw, err := os.ReadFile("../../../application/configurations/testdata/gateway_model_ids.json")
	if err != nil {
		t.Fatal(err)
	}
	type modelRow struct{ Title, Name string }
	type stated struct {
		Project int32
		Name    string
		ID      string `json:"gateway_model_id"`
	}
	var corpus struct {
		Own, Public []modelRow
		Listed      []string
		Catalogue   []stated
	}
	if err := json.Unmarshal(raw, &corpus); err != nil || len(corpus.Listed) == 0 {
		t.Fatalf("read the shared corpus: %v", err)
	}
	candidates := func(rows []modelRow, projectID int32, shared bool) []configurationapp.CurrentModelCatalogItem {
		var items []configurationapp.CurrentModelCatalogItem
		for index, row := range rows {
			data, _ := json.Marshal(map[string]string{"name": row.Name})
			label := "Label"
			candidate, err := mapCurrentModelCandidate(sqlcgen.ListCurrentModelConfigurationsRow{
				ID: int32(index + 1), ProjectID: projectID, Section: "llm", Label: &label,
				EliteaTitle: row.Title, Data: data, Shared: shared,
			}, projectID, configurationapp.CurrentModelSectionLLM, shared)
			if err != nil {
				t.Fatal(err)
			}
			items = append(items, candidate.item)
		}
		return items
	}
	catalogue := configurationapp.BuildCurrentModelCatalog(configurationapp.CurrentModelCatalogRequest{
		Section: configurationapp.CurrentModelSectionLLM, ProjectID: 7, PublicProjectID: 1, IncludeShared: true,
		ProjectItems: candidates(corpus.Own, 7, false), PublicSharedItems: candidates(corpus.Public, 1, true),
	})

	got := map[stated]bool{}
	ids := map[string]int{}
	for _, item := range catalogue.Items {
		row := stated{Project: item.ProjectID, Name: item.Name}
		if item.GatewayModelID != nil {
			row.ID = *item.GatewayModelID
			ids[row.ID]++
		}
		got[row] = true
	}
	if len(got) != len(corpus.Catalogue) {
		t.Errorf("the catalogue has %d items, want %d", len(got), len(corpus.Catalogue))
	}
	for _, want := range corpus.Catalogue {
		if !got[want] {
			t.Errorf("the catalogue does not state %+v; it states %v", want, got)
		}
	}
	for _, id := range corpus.Listed {
		if ids[id] != 1 {
			t.Errorf("the gateway lists %q and the catalogue states it %d times", id, ids[id])
		}
	}
	if len(ids) != len(corpus.Listed) {
		t.Errorf("the catalogue states %d ids, the gateway lists %d", len(ids), len(corpus.Listed))
	}
}
