package repos

import (
	"cmp"
	"context"
	"encoding/json"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"os"
	"testing"

	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
)

type noModelDefaults struct{}

func (noModelDefaults) Load(
	context.Context,
	objectids.ProjectID,
	objectids.ProjectID,
	configurationapp.CurrentModelSection,
) (configurationapp.CurrentModelCatalogDefaults, error) {
	return configurationapp.CurrentModelCatalogDefaults{}, nil
}

// TestTheCatalogueStatesTheIDTheGatewayLists stores the rows the gateway's own
// test reads (llmproxy/gateway_model_id_test.go) and reads the catalogue
// through the production service. An item states an id only when the gateway
// serves that very row for it (issue 4291).
func TestTheCatalogueStatesTheIDTheGatewayLists(t *testing.T) {
	raw, err := os.ReadFile("../../../application/configurations/testdata/gateway_model_ids.json")
	if err != nil {
		t.Fatal(err)
	}
	type modelRow struct {
		Title, Name, Section, Type string
		Disabled                   bool
		ShareScope                 string `json:"share_scope"`
		ContextWindow              string `json:"context_window"`
	}
	type stated struct {
		Scope, Name string
		ID          string `json:"gateway_model_id"`
	}
	var corpus struct {
		Own, Public []modelRow
		Catalogue   []stated
	}
	if err := json.Unmarshal(raw, &corpus); err != nil || len(corpus.Catalogue) == 0 {
		t.Fatalf("read the shared corpus: %v", err)
	}

	pool := newMigratedPostgresIntegrationPool(t)
	prepareCurrentConfigurationsProjectTwo(t, pool)
	if _, err := pool.Exec(t.Context(), `DELETE FROM p_00000000000000000000000000000001.configuration`); err != nil {
		t.Fatal(err)
	}
	store := func(schema string, projectID objectids.ProjectID, rows []modelRow, shared bool) {
		for index, row := range rows {
			data := map[string]string{"name": row.Name}
			if row.ShareScope != "" {
				data["share_scope"] = row.ShareScope
			}
			if row.ContextWindow != "" {
				data["context_window"] = row.ContextWindow // the catalogue drops the row
			}
			document, _ := json.Marshal(data)
			if _, err := pool.Exec(t.Context(), `
INSERT INTO `+schema+`.configuration
    (id, project_id, label, elitea_title, type, section, data, meta, shared, status_ok, source, created_at)
VALUES ($1, $2, 'Label', $3, $4, $5, $6::jsonb, '{}'::jsonb, $7, $8, 'test', now() AT TIME ZONE 'UTC')`,
				objectids.ConfigurationIDFromTestNumber(uint64(index+1)), projectID, row.Title, cmp.Or(row.Type, "llm_model"), cmp.Or(row.Section, "llm"),
				string(document), shared, !row.Disabled); err != nil {
				t.Fatalf("store %+v: %v", row, err)
			}
		}
	}
	store("p_00000000000000000000000000000002", objectids.ProjectIDFromTestNumber(2), corpus.Own, false)
	store("p_00000000000000000000000000000001", objectids.ProjectIDFromTestNumber(1), corpus.Public, true)

	repository, err := NewCurrentModelsRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	service, err := configurationapp.NewCurrentModelCatalogService(repository, noModelDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	catalogue, err := service.Get(t.Context(), configurationapp.CurrentModelCatalogQuery{
		Section: configurationapp.CurrentModelSectionLLM, ProjectID: objectids.ProjectIDFromTestNumber(2), PublicProjectID: objectids.ProjectIDFromTestNumber(1), IncludeShared: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	got := map[stated]bool{}
	for _, item := range catalogue.Items {
		row := stated{Scope: "own", Name: item.Name}
		if item.ProjectID == objectids.ProjectIDFromTestNumber(1) {
			row.Scope = "public"
		}
		if item.GatewayModelID != nil {
			row.ID = *item.GatewayModelID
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
}
