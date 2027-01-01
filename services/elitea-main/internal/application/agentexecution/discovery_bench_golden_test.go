package agentexecution

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
)

// TestGovernedListMatchesBenchGolden holds the list of the modes after legacy,
// the words of a query, the rows of a search and the short description to their
// ports in tools/discovery-bench (lib/governed.mjs). When it fails, change the
// port and write the file with `node tools/discovery-bench/bench.mjs golden --write`.
func TestGovernedListMatchesBenchGolden(t *testing.T) {
	raw, err := os.ReadFile("../../../../../tools/discovery-bench/fixtures/golden/governed-cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		MaxListBytes int `json:"max_list_bytes"`
		Generated    struct{ Name, ID, Kind, Summary, Trust string }
		Lists        []struct {
			Name      string
			Generated int
			Entries   []CapabilityEntry
			Expect    *struct {
				Form     string
				Complete bool
				Text     string
			}
		}
		Terms []struct {
			Query        string
			Terms, Whole []string
		}
		Rows []struct {
			Name    string
			Entries []struct {
				CapabilityEntry
				Similar bool
			}
			Expect []governedSearchRow
		}
		Notes []struct {
			Name  string
			Items int
			Names []string
			Note  string
		}
		Specs []struct {
			Name, Description string
			Expect            struct {
				JSON      string
				Truncated bool
			}
		}
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatal(err)
	}
	if golden.MaxListBytes != CapabilityListBytes {
		t.Errorf("the list may take %d bytes, the bench golden file has %d", CapabilityListBytes, golden.MaxListBytes)
	}
	if len(golden.Lists) == 0 || len(golden.Terms) == 0 || len(golden.Rows) == 0 || len(golden.Notes) == 0 || len(golden.Specs) == 0 {
		t.Fatal("the bench golden file holds no case")
	}
	for _, c := range golden.Lists {
		entries := c.Entries
		for n := 1; n <= c.Generated; n++ {
			id, err := objectids.ParseObjectID(fmt.Sprintf(golden.Generated.ID, n))
			if err != nil {
				t.Fatal(err)
			}
			entries = append(entries, CapabilityEntry{
				ID: id, Kind: golden.Generated.Kind, Name: fmt.Sprintf(golden.Generated.Name, n),
				Summary: golden.Generated.Summary, Trust: golden.Generated.Trust,
			})
		}
		config := governedOrchestratorConfig(entries, chatdiscovery.ModeGoverned, chatdiscovery.DefaultLimits())
		if config == nil || c.Expect == nil {
			if config != nil || c.Expect != nil {
				t.Errorf("%s: a plain chat is %v, the bench golden file has %v", c.Name, config == nil, c.Expect == nil)
			}
			continue
		}
		list := config.GetCapabilityList()
		form := strings.ToLower(strings.TrimPrefix(list.GetForm().String(), "CAPABILITY_LIST_FORM_V1_"))
		if form != c.Expect.Form || list.GetComplete() != c.Expect.Complete || list.GetText() != c.Expect.Text {
			t.Errorf("%s: the list differs from the bench golden file: %s complete=%v\n%s", c.Name, form, list.GetComplete(), list.GetText())
		}
	}
	for _, c := range golden.Terms {
		if got := SearchTerms(c.Query); !slices.Equal(got, c.Terms) {
			t.Errorf("SearchTerms(%q) = %q, the bench golden file has %q", c.Query, got, c.Terms)
		}
		if got := SimilarWords(c.Query); !slices.Equal(got, c.Whole) {
			t.Errorf("SimilarWords(%q) = %q, the bench golden file has %q", c.Query, got, c.Whole)
		}
	}
	for _, c := range golden.Rows {
		entries := make([]CapabilityEntry, 0, len(c.Entries))
		for _, entry := range c.Entries {
			entry.CapabilityEntry.Similar = entry.Similar
			entries = append(entries, normalizeCapabilityEntry(entry.CapabilityEntry))
		}
		var got []governedSearchRow
		for _, row := range boundSearchRows(entries) {
			shown := governedSearchRow{ID: row.ID.String(), Kind: row.Kind, Name: escapeCapabilityText(row.Name), Summary: escapeCapabilityText(row.Summary)}
			if row.Trust == "untrusted" {
				shown.Trust = row.Trust
			}
			got = append(got, shown)
		}
		if !slices.Equal(got, c.Expect) {
			t.Errorf("%s: the rows differ from the bench golden file: %+v", c.Name, got)
		}
	}
	for _, c := range golden.Notes {
		if got := nothingFoundNote(c.Items, c.Names, "agents and pipelines"); got != c.Note {
			t.Errorf("%s: the note differs from the bench golden file: %s", c.Name, got)
		}
	}
	for _, c := range golden.Specs {
		full, err := json.Marshal(map[string]string{"name": c.Name, "description": c.Description})
		if err != nil {
			t.Fatal(err)
		}
		if spec, truncated := governedCapabilitySpec(full); string(spec) != c.Expect.JSON || truncated != c.Expect.Truncated {
			t.Errorf("%.20q: the description differs from the bench golden file: truncated=%v %s", c.Name, truncated, spec)
		}
	}
}
