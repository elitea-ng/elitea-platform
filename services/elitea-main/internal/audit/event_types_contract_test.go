package audit

// The places outside this package that restate the vocabulary (ADR-0058
// E10.8, issue 3646). The web filter lists listAuditEventTypes, and its unit
// mocks serve that operation's example from v2.yaml, so the example is kept
// equal to Vocabulary here. The page names and colours each type from its
// own tables, so every answered type must have a label key in en.json, a
// case in eventTypeLabel and a palette colour.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

var webAdminDir = filepath.Join(serviceRoot, "..", "..", "apps", "elitea-web", "src", "pages", "admin")

// exampleEntry is one entry of the example as v2.yaml writes it.
type exampleEntry struct {
	EventType string `yaml:"event_type"`
	Tab       string `yaml:"tab"`
	LabelKey  string `yaml:"label_key"`
	Legacy    bool   `yaml:"legacy"`
}

func TestEventTypesExampleInTheContractIsTheVocabulary(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(serviceRoot, "api", "openapi", "v2.yaml"))
	if err != nil {
		t.Fatalf("read v2.yaml: %v", err)
	}
	var document struct {
		Paths map[string]yaml.Node `yaml:"paths"`
	}
	if err := yaml.Unmarshal(raw, &document); err != nil {
		t.Fatalf("parse v2.yaml: %v", err)
	}
	node, ok := document.Paths["/console/audit/event_types"]
	if !ok {
		t.Fatal("v2.yaml has no /console/audit/event_types")
	}
	var path map[string]struct {
		Responses map[string]struct {
			Content map[string]struct {
				Examples map[string]struct {
					Value struct {
						EventTypes []exampleEntry `yaml:"event_types"`
					} `yaml:"value"`
				} `yaml:"examples"`
			} `yaml:"content"`
		} `yaml:"responses"`
	}
	if err := node.Decode(&path); err != nil {
		t.Fatalf("parse /console/audit/event_types: %v", err)
	}
	examples := path["get"].Responses["200"].Content["application/json"].Examples
	if len(examples) == 0 {
		t.Fatal("listAuditEventTypes has no 200 example in v2.yaml")
	}
	for name, example := range examples {
		got := make([]VocabularyEntry, 0, len(example.Value.EventTypes))
		for _, entry := range example.Value.EventTypes {
			got = append(got, VocabularyEntry{EventType: entry.EventType, Tab: AuditTab(entry.Tab),
				LabelKey: entry.LabelKey, Legacy: entry.Legacy})
		}
		if !reflect.DeepEqual(got, Vocabulary()) {
			want, _ := json.Marshal(Vocabulary())
			t.Errorf("the %q example of listAuditEventTypes is not audit.Vocabulary(); set its event_types to %s",
				name, want)
		}
	}
}

func TestEveryAnsweredTypeHasAWebLabelAndColour(t *testing.T) {
	var catalogue map[string]string
	readJSON(t, filepath.Join(webAdminDir, "..", "..", "shared", "i18n", "en.json"), &catalogue)
	var palette struct {
		EventTypeColors map[string]string `json:"eventTypeColors"`
	}
	readJSON(t, filepath.Join(webAdminDir, "auditPalette.json"), &palette)
	filters, err := os.ReadFile(filepath.Join(webAdminDir, "AuditTrailFilters.tsx"))
	if err != nil {
		t.Fatalf("read AuditTrailFilters.tsx: %v", err)
	}
	for _, entry := range Vocabulary() {
		if catalogue[entry.LabelKey] == "" {
			t.Errorf("%s: en.json has no %s", entry.EventType, entry.LabelKey)
		}
		// eventTypeLabel's case: `<name>: t('<label key>', …)`.
		if !strings.Contains(string(filters), entry.EventType+": t('"+entry.LabelKey+"'") {
			t.Errorf("%s: eventTypeLabel in AuditTrailFilters.tsx has no case naming %s", entry.EventType, entry.LabelKey)
		}
		if palette.EventTypeColors[entry.EventType] == "" {
			t.Errorf("%s: auditPalette.json has no colour", entry.EventType)
		}
	}
}

func readJSON(t *testing.T, path string, into any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
}
