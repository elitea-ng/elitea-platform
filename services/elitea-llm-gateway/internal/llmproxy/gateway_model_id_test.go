package llmproxy

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

// TestTheListedIDsAreTheOnesTheCatalogueStates reads the rows elitea-main's
// catalogue test reads (repos/gateway_model_id_postgres_integration_test.go): GET /llm/v1/models
// lists exactly the ids the catalogue states as gateway_model_id (issue 4291).
func TestTheListedIDsAreTheOnesTheCatalogueStates(t *testing.T) {
	raw, err := os.ReadFile("../../../elitea-main/internal/application/configurations/testdata/gateway_model_ids.json")
	if err != nil {
		t.Fatal(err)
	}
	type modelRow struct {
		Title, Name, Section, Type string
		Disabled                   bool
		ShareScope                 string `json:"share_scope"`
	}
	var corpus struct {
		Own, Public []modelRow
		Listed      []string
	}
	if err := json.Unmarshal(raw, &corpus); err != nil || len(corpus.Listed) == 0 {
		t.Fatalf("read the shared corpus: %v", err)
	}
	stored := func(rows []modelRow, shared bool) []fakeModelRow {
		var out []fakeModelRow
		for _, row := range rows {
			if row.Disabled {
				continue // modelsSQL reads enabled rows only
			}
			fields := map[string]string{"name": row.Name}
			if row.ShareScope != "" {
				fields["share_scope"] = row.ShareScope
			}
			data, _ := json.Marshal(fields)
			out = append(out, fakeModelRow{title: row.Title, data: data, shared: shared, section: row.Section, typ: row.Type})
		}
		return out
	}
	resolver := NewModelResolver(ModelResolverConfig{PublicProjectID: "00000000-0000-0000-0000-000000000001", DB: &fakeModelDB{
		bySchema: map[string][]fakeModelRow{"7": stored(corpus.Own, false), "1": stored(corpus.Public, true)},
	}})
	h := newTestHandler(nil, nil, nil, WithModelResolver(resolver))
	rec := getModels(t, h.route(), "/llm/v1/models", "00000000-0000-0000-0000-000000000007")
	var list modelsList
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("%v; body=%s", err, rec.Body)
	}
	var ids []string
	for _, model := range list.Data {
		ids = append(ids, model.ID)
	}
	if !slices.Equal(ids, corpus.Listed) {
		t.Fatalf("the gateway lists %q, the corpus says %q", ids, corpus.Listed)
	}
}
