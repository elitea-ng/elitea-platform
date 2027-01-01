package agentexecution

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
)

func TestSearchTerms(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		query string
		want  []string
	}{
		{"send mail", []string{"send", "mail"}},
		{"Classify INVOICES, classify!", []string{"classi", "invoic"}},
		{"CI/CD jira_sync", []string{"ci", "cd", "jira", "sync"}},
		{"I need a report", []string{"need", "repor"}},
		{"a", []string{"a"}},
		{"перевірити рахунки", []string{"перевіри", "рахун"}},
		{"報 告", []string{"報", "告"}},
		{"", nil},
		{"' OR 1=1; -- & | ! ( :*", []string{"or"}},
		{"!!! \x00\xff ~", nil},
	} {
		got := SearchTerms(tt.query)
		if !slices.Equal(got, tt.want) && (len(got) != 0 || len(tt.want) != 0) {
			t.Errorf("SearchTerms(%q) = %q, want %q", tt.query, got, tt.want)
		}
	}
	many := SearchTerms(strings.Repeat("ab"+strings.Repeat("x", 200)+" ", 3) + strings.Join(strings.Split("abcdefghijklmnopqrstuvwxyz", ""), "z "))
	if len(many) > MaxSearchTerms {
		t.Errorf("got %d terms", len(many))
	}
	for _, term := range many {
		if len(term) > MaxSearchTermRunes {
			t.Errorf("term of %d bytes", len(term))
		}
	}
}

func TestBoundSearchRowsKeepsEightRowsInTwoKiB(t *testing.T) {
	t.Parallel()
	items := make([]CapabilityEntry, 12)
	for i := range items {
		items[i] = CapabilityEntry{
			ID: objectids.ObjectIDFromTestNumber(uint64(i + 1)), VersionID: objectids.ObjectIDFromTestNumber(uint64(i + 100)),
			Kind: "pipeline", Name: "Finance Purchase Orders Summariser", Tags: []string{"finance"},
			Summary: strings.Repeat("reads\norders ", 20), Trust: "trusted",
		}
	}
	rows := boundSearchRows(items)
	if len(rows) != GovernedSearchRows || searchRowsBytes(rows) > GovernedSearchBytes {
		t.Fatalf("%d rows, %d bytes", len(rows), searchRowsBytes(rows))
	}
	if rows[0].Summary == "" || strings.Contains(rows[0].Summary, "\n") || rows[0].Tags != nil || rows[0].VersionID != items[0].VersionID {
		t.Errorf("row = %+v", rows[0])
	}
	// Names that alone pass the limit: rows go, the best ones stay.
	for i := range items {
		items[i].Name = strings.Repeat("<", 120)
	}
	rows = boundSearchRows(items)
	if len(rows) == 0 || len(rows) >= GovernedSearchRows || searchRowsBytes(rows) > GovernedSearchBytes || rows[0].ID != items[0].ID {
		t.Errorf("%d rows, %d bytes", len(rows), searchRowsBytes(rows))
	}
}

func TestGovernedSearchTellsWhatTheProjectHas(t *testing.T) {
	t.Parallel()
	names := make([]string, ProjectNamesShown)
	for i := range names {
		names[i] = strings.Repeat("long\nname ", 12)
	}
	search := func(mode chatdiscovery.Mode, out SearchCapabilitiesOutcome) SearchCapabilitiesOutcome {
		service, err := NewOrchestratorCapabilityService(&searchBackendStub{out: &out})
		if err != nil {
			t.Fatal(err)
		}
		service.WithDiscovery(discoveryGateStub{mode: mode})
		got, err := service.SearchCapabilities(context.Background(), SearchCapabilitiesRequest{
			ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(3), Query: "x",
		})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	note := search(chatdiscovery.ModeGoverned, SearchCapabilitiesOutcome{ProjectItems: 500, ProjectNames: names}).Note
	if !strings.Contains(note, "500 agents and pipelines") || strings.Contains(note, "\n") || strings.Count(note, "; ") != ProjectNamesShown-1 || len(note) > 1200 {
		t.Errorf("note of %d bytes = %s", len(note), note)
	}
	if note := search(chatdiscovery.ModeGoverned, SearchCapabilitiesOutcome{}).Note; note != "" {
		t.Errorf("a project with nothing = %s", note)
	}
	row := CapabilityEntry{ID: objectids.ObjectIDFromTestNumber(1), Kind: "agent", Name: "Desk", Summary: "Reads orders.", Similar: true}
	if got := search(chatdiscovery.ModeGoverned, SearchCapabilitiesOutcome{Items: []CapabilityEntry{row}, TotalMatching: 1}); got.Note != "" || got.Items[0].Summary != "Similar words only. Reads orders." {
		t.Errorf("a similar row = %+v", got)
	}
	if got := search(chatdiscovery.ModeLegacy, SearchCapabilitiesOutcome{Items: []CapabilityEntry{row}, TotalMatching: 1}); got.Note != "" || got.Items[0].Summary != "Reads orders." {
		t.Errorf("legacy = %+v", got)
	}
}

func TestSearchCapabilitiesByMode(t *testing.T) {
	t.Parallel()
	search := func(mode chatdiscovery.Mode, kinds ...string) SearchCapabilitiesRequest {
		backend := &searchBackendStub{}
		service, err := NewOrchestratorCapabilityService(backend)
		if err != nil {
			t.Fatal(err)
		}
		service.WithDiscovery(discoveryGateStub{mode: mode})
		if _, err := service.SearchCapabilities(context.Background(), SearchCapabilitiesRequest{
			ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(3),
			Query: "x", Kinds: kinds, Limit: 50, Mode: chatdiscovery.ModeGovernedToolkits,
		}); err != nil {
			t.Fatal(err)
		}
		return backend.seen
	}
	legacy := search(chatdiscovery.ModeLegacy)
	if legacy.Mode.Governed() || legacy.Limit != MaxSearchCapabilitiesLimit || !slices.Contains(legacy.Kinds, "toolkit") {
		t.Errorf("legacy = %+v", legacy)
	}
	for _, mode := range []chatdiscovery.Mode{chatdiscovery.ModeGoverned, chatdiscovery.ModeGovernedToolkits} {
		governed := search(mode)
		if governed.Mode != mode || governed.Limit != GovernedSearchRows ||
			!slices.Equal(governed.Kinds, []string{"agent", "pipeline"}) && !mode.Toolkits() || slices.Contains(governed.Kinds, "toolkit") != mode.Toolkits() {
			t.Errorf("%s = %+v", mode, governed)
		}
		if asked := search(mode, "toolkit"); (len(asked.Kinds) != 0) != mode.Toolkits() {
			t.Errorf("%s searched for toolkits", mode)
		}
	}
}
