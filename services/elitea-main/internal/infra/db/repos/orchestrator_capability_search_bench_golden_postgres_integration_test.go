package repos

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
)

// TestPostgresGovernedSearchMatchesBenchGolden holds the search by words to its
// port in tools/discovery-bench (lib/governed.mjs, rankByWords): the order and
// the number of matches. When it fails, change the port and write the file with
// `node tools/discovery-bench/bench.mjs golden --write`.
func TestPostgresGovernedSearchMatchesBenchGolden(t *testing.T) {
	raw, err := os.ReadFile("../../../../../../tools/discovery-bench/fixtures/golden/governed-cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		Search struct {
			Entries []struct {
				Kind, Name, Summary string
				Tags                []string
			}
			// Sample is the names a search shows that found nothing, with
			// Generated more agents in the project.
			Sample struct {
				Generated, Total int
				Names            []string
			}
			Cases []struct {
				Name    string
				Request struct {
					Query       string
					Kinds, Tags []string
					Limit       int
				}
				Expect struct {
					Names []string
					Total uint32
					// Similar is how many of the names are from the second pass.
					Similar int
				}
			}
		}
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatal(err)
	}
	if len(golden.Search.Cases) == 0 {
		t.Fatal("the bench golden file holds no case")
	}
	pool := newMigratedPostgresIntegrationPool(t)
	items := make([]searchItem, 0, len(golden.Search.Entries))
	for _, entry := range golden.Search.Entries {
		item := searchItem{kind: entry.Kind, name: entry.Name, description: entry.Summary}
		if len(entry.Tags) > 0 {
			item.tag = entry.Tags[0]
		}
		items = append(items, item)
	}
	seedSearchItems(t, pool, 5000, items)
	repo, err := NewOrchestratorCapabilitiesRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range golden.Search.Cases {
		// What the service makes of the kinds and the limit (SearchCapabilities).
		kinds := slices.DeleteFunc(slices.Clone(c.Request.Kinds), func(kind string) bool { return kind == "toolkit" })
		if len(c.Request.Kinds) == 0 {
			kinds = []string{"agent", "pipeline"}
		}
		limit := c.Request.Limit
		if limit == 0 {
			limit = agentexecutionapp.GovernedSearchRows
		}
		names := []string{}
		var total uint32
		similar := 0
		if len(kinds) > 0 {
			out, err := repo.SearchCapabilities(t.Context(), agentexecutionapp.SearchCapabilitiesRequest{
				ProjectID: pn(1), ActorUserID: objectids.UserIDFromTestNumber(11), Query: c.Request.Query,
				Kinds: kinds, Tags: c.Request.Tags, Limit: limit, Mode: chatdiscovery.ModeGoverned,
			})
			if err != nil {
				t.Fatalf("%s: %v", c.Name, err)
			}
			for _, item := range out.Items {
				names = append(names, item.Name)
				if item.Similar {
					similar++
				} else if similar > 0 {
					t.Errorf("%s: %q has the words and is behind an item with similar words", c.Name, item.Name)
				}
			}
			total = out.TotalMatching
		}
		if total != c.Expect.Total || similar != c.Expect.Similar || !slices.Equal(names, c.Expect.Names) {
			t.Errorf("%s: the search differs from the bench golden file: total=%d similar=%d %q, want %d %d %q", c.Name, total, similar, names, c.Expect.Total, c.Expect.Similar, c.Expect.Names)
		}
	}
	generated := make([]searchItem, golden.Search.Sample.Generated)
	for i := range generated {
		generated[i] = searchItem{kind: "agent", name: fmt.Sprintf("Agent %03d", i+1)}
	}
	seedSearchItems(t, pool, 6000, generated)
	out, err := repo.SearchCapabilities(t.Context(), agentexecutionapp.SearchCapabilitiesRequest{
		ProjectID: pn(1), ActorUserID: objectids.UserIDFromTestNumber(11), Query: "nothingmatches",
		Kinds: []string{"agent", "pipeline"}, Limit: agentexecutionapp.GovernedSearchRows, Mode: chatdiscovery.ModeGoverned,
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.ProjectItems != golden.Search.Sample.Total || !slices.Equal(out.ProjectNames, golden.Search.Sample.Names) {
		t.Errorf("the names differ from the bench golden file: %d %q, want %d %q", out.ProjectItems, out.ProjectNames, golden.Search.Sample.Total, golden.Search.Sample.Names)
	}
}
