package admin

// The sections the server publishes, and who may read and write each (#4788).
//
// The Configuration page was reworked so that a setting is drawn on the page
// of its subject. Placement is the web app's (configurationPlacement.ts); this
// test holds the server's half of the promise. testdata/config_sections.golden.json
// lists every section with its area and narrow pair, and what each built-in
// role may do with it: the web app reads the file, so a section the server adds
// or a role it widens fails a web test until the placement is looked at.

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

type placementSection struct {
	ID    string `json:"id"`
	Area  string `json:"area"`
	Read  string `json:"read_permission"`
	Write string `json:"write_permission"`
	Page  string `json:"page,omitempty"`
}

type placementRole struct {
	Name     string            `json:"name"`
	Sections map[string]string `json:"sections"`
	Items    map[string]string `json:"items"`
}

type placementDocument struct {
	Sections []placementSection `json:"sections"`
	Roles    []placementRole    `json:"roles"`
}

func placementDocumentNow() placementDocument {
	doc := placementDocument{}
	sections := configurationSections()
	for _, section := range sections {
		page, _ := section.raw["page"].(string)
		doc.Sections = append(doc.Sections, placementSection{
			ID: section.id, Area: string(section.access.Area),
			Read: section.access.Read, Write: section.access.Write, Page: page,
		})
	}
	for _, role := range adminaccess.BuiltInRoles() {
		if role.DeclaresSet() {
			doc.Roles = append(doc.Roles, placementRoleOf(sections, role.Name, role.Set()))
		}
	}
	// A person who holds one permission alone must find its setting on the page
	// that now shows it, and no page that would show them nothing.
	for _, name := range placementSingles {
		doc.Roles = append(doc.Roles, placementRoleOf(sections, "only "+name, []string{name}))
	}
	slices.SortFunc(doc.Roles, func(a, b placementRole) int {
		switch {
		case a.Name < b.Name:
			return -1
		case a.Name > b.Name:
			return 1
		}
		return 0
	})
	return doc
}

// placementSingles are the permissions that open a setting and little else.
var placementSingles = []string{
	"access.breakglass.manage",
	"agents.governance.view",
	"configuration.native_clients",
	"entitlements.export",
	"entitlements.export.manage",
	"identity.sso.settings.manage",
	"identity.sso.view",
	"llm.guardrails.manage",
	"llm.policy.view",
	"mcp.catalogue.manage",
	"platform.config.view",
	"platform.maintenance.manage",
	"security.signals.view",
}

func placementRoleOf(sections []configSection, name string, held []string) placementRole {
	entry := placementRole{Name: name, Sections: map[string]string{}, Items: map[string]string{}}
	for _, section := range sections {
		switch {
		case section.writableBy(held):
			entry.Sections[section.id] = sectionLevelWrite
		case section.readableBy(held):
			entry.Sections[section.id] = sectionLevelRead
		}
	}
	set := adminaccess.Set{}
	for _, permission := range held {
		set[permission] = true
	}
	for _, area := range adminaccess.ConsoleAccess(set) {
		for _, item := range area.Items {
			entry.Items[item.Item.ID] = string(item.Level)
		}
	}
	return entry
}

// TestConfigSectionsGolden: the golden is the sections of the server and what
// each built-in role does with each. Regenerate with UPDATE_GOLDEN=1 and review.
func TestConfigSectionsGolden(t *testing.T) {
	t.Parallel()
	got, err := json.MarshalIndent(placementDocumentNow(), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	path := filepath.Join("testdata", "config_sections.golden.json")
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v\n%s", path, err, got)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s drifted (regenerate with UPDATE_GOLDEN=1 and review):\n%s", path, got)
	}
}
