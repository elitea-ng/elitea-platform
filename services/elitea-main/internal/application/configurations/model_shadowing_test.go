package configurations

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// The corpus the gateway's own test reads (llmproxy/models_shadowed_test.go)
// says which row loses its name to which. Here the catalogue items are built
// from the same rows, the same answer is applied, and each item must carry the
// mark the corpus lists for it (issue 4905).
func TestShadowingFollowsTheSharedCorpus(t *testing.T) {
	raw, err := os.ReadFile("testdata/gateway_model_ids.json")
	if err != nil {
		t.Fatal(err)
	}
	type row struct{ Name string }
	type ref struct{ Scope, Name string }
	var corpus struct {
		Own, Public []row
		Shadowed    []struct{ Row, By string }
		Catalogue   []struct {
			Scope, Name string
			ShadowedBy  *ref `json:"shadowed_by"`
		}
	}
	if err := json.Unmarshal(raw, &corpus); err != nil || len(corpus.Shadowed) == 0 {
		t.Fatalf("read the shared corpus: %v", err)
	}

	// Row ids: own rows 1.., public rows 101.. in the corpus order.
	rowID := func(scope string, index int) objectids.ConfigurationID {
		base := uint64(1)
		if scope == "public" {
			base = 101
		}
		return objectids.ConfigurationIDFromTestNumber(base + uint64(index))
	}
	byRef := func(text string) objectids.ConfigurationID {
		scope, index, _ := strings.Cut(text, ":")
		n, err := strconv.Atoi(index)
		if err != nil {
			t.Fatalf("corpus row %q: %v", text, err)
		}
		return rowID(scope, n)
	}
	rowOf := func(scope, name string) objectids.ConfigurationID {
		rows := corpus.Own
		if scope == "public" {
			rows = corpus.Public
		}
		for index, r := range rows {
			if r.Name == name {
				return rowID(scope, index)
			}
		}
		t.Fatalf("no %s row named %q", scope, name)
		return objectids.ConfigurationID{}
	}

	var items []CurrentModelCatalogItem
	for _, entry := range corpus.Catalogue {
		item := CurrentModelCatalogItem{Name: entry.Name, RowID: rowOf(entry.Scope, entry.Name), Shared: entry.Scope == "public"}
		items = append(items, item)
	}
	shadowed := map[objectids.ConfigurationID]objectids.ConfigurationID{}
	for _, s := range corpus.Shadowed {
		shadowed[byRef(s.Row)] = byRef(s.By)
	}

	ApplyModelShadowing(items, shadowed)

	marked := 0
	for index, entry := range corpus.Catalogue {
		got := items[index].ShadowedBy
		switch {
		case entry.ShadowedBy == nil && got != nil:
			t.Errorf("%s %q is marked as shadowed by %+v; the corpus marks nothing", entry.Scope, entry.Name, *got)
		case entry.ShadowedBy != nil && got == nil:
			t.Errorf("%s %q is not marked; the corpus says it is shadowed by %+v", entry.Scope, entry.Name, *entry.ShadowedBy)
		case entry.ShadowedBy != nil:
			marked++
			if got.Name != entry.ShadowedBy.Name || got.Shared != (entry.ShadowedBy.Scope == "public") {
				t.Errorf("%s %q is shadowed by %+v, the corpus says %+v", entry.Scope, entry.Name, *got, *entry.ShadowedBy)
			}
		}
	}
	if marked == 0 {
		t.Fatal("the corpus marks no catalogue item, so this test proves nothing")
	}
}

// The winner is named only when the same list carries it.
func TestShadowingNeverNamesAnUnlistedRow(t *testing.T) {
	one := objectids.ConfigurationIDFromTestNumber(1)
	two := objectids.ConfigurationIDFromTestNumber(2)
	items := []CurrentModelCatalogItem{{Name: "later", RowID: two}}
	ApplyModelShadowing(items, map[objectids.ConfigurationID]objectids.ConfigurationID{two: one})
	if items[0].ShadowedBy != nil {
		t.Fatalf("an item whose winner is not listed is marked: %+v", *items[0].ShadowedBy)
	}
}

// An item with no row id, and an item that points at itself, get no mark.
func TestShadowingIgnoresItemsWithoutARowAndSelfReferences(t *testing.T) {
	one := objectids.ConfigurationIDFromTestNumber(1)
	items := []CurrentModelCatalogItem{{Name: "no-row"}, {Name: "self", RowID: one}}
	ApplyModelShadowing(items, map[objectids.ConfigurationID]objectids.ConfigurationID{one: one})
	for _, item := range items {
		if item.ShadowedBy != nil {
			t.Fatalf("%q is marked: %+v", item.Name, *item.ShadowedBy)
		}
	}
}

// The mark is additive: an item without one serializes without the key.
func TestAnItemWithNoShadowHasNoShadowedByKey(t *testing.T) {
	raw, err := json.Marshal(CurrentModelCatalogItem{Name: "m"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "shadowed_by") {
		t.Fatalf("%s", raw)
	}
	raw, _ = json.Marshal(CurrentModelCatalogItem{Name: "m", ShadowedBy: &ModelShadow{Name: "w", Shared: true}})
	if !strings.Contains(string(raw), `"shadowed_by":{"name":"w","shared":true}`) {
		t.Fatalf("%s", raw)
	}
}
