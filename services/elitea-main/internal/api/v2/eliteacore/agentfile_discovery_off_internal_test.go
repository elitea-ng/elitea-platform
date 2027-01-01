package eliteacore

import (
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/discoveryoff"
)

// ADR-0080, story 5028: the Auto-discovery switch of an agent travels in an
// agent file as the optional key discovery_off, inside schema v1. A file
// carries the key only for an agent that is off; a file without it, or with
// false, makes an agent that is findable.

func discoveryOffOfFile(t *testing.T, front string) (value any, present bool) {
	t.Helper()
	built := entryOf(t, "---\nname: A\n"+front+"---\n")
	meta, _ := built.version["meta"].(map[string]any)
	value, present = meta["discovery_off"]
	return value, present
}

func TestAnAgentFileReadsTheAutoDiscoverySwitch(t *testing.T) {
	if value, present := discoveryOffOfFile(t, "discovery_off: true\n"); !present || value != true {
		t.Fatalf("discovery_off: true read as %v (present %v)", value, present)
	}
	// Any other stored value than absent or false counts as off.
	if value, present := discoveryOffOfFile(t, "discovery_off: \"no\"\n"); !present || value != true {
		t.Fatalf("a text read as %v (present %v), want off", value, present)
	}
	for name, front := range map[string]string{"false": "discovery_off: false\n", "null": "discovery_off:\n", "no key": ""} {
		if value, present := discoveryOffOfFile(t, front); present {
			t.Errorf("%s made the agent off: %v", name, value)
		}
	}
}

func TestTheAutoDiscoveryKeyIsAKeyOfSchemaV1(t *testing.T) {
	if !agentFrontKeys["discovery_off"] {
		t.Fatal("discovery_off is an unknown key of the format, so a plan would warn on it")
	}
	if unknown := unknownFrontKeys(map[string]any{"discovery_off": true}); len(unknown) != 0 {
		t.Fatalf("unknown keys = %v", unknown)
	}
}

func TestAnExportCarriesTheSwitchOnlyForAnAgentThatIsOff(t *testing.T) {
	export := func(meta map[string]any) string {
		text, _, err := applicationToMarkdown(map[string]any{"name": "A"}, nil, nil, newNestedIndex(nil),
			map[string]any{"name": "base", "agent_type": "agent", "instructions": "Help.", "meta": meta}, "")
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	if text := export(map[string]any{"discovery_off": true}); !strings.Contains(text, "discovery_off: true") {
		t.Fatalf("an agent that is off exported without the key:\n%s", text)
	}
	for name, meta := range map[string]map[string]any{"absent": {}, "false": {"discovery_off": false}} {
		if text := export(meta); strings.Contains(text, "discovery_off") {
			t.Errorf("%s exported the key:\n%s", name, text)
		}
	}
}

func TestTheAutoDiscoveryKeyIsNotPartOfThePublishFingerprint(t *testing.T) {
	for _, key := range publishRunMetaKeys {
		if key == "discovery_off" {
			t.Fatal("switching Auto-discovery would stale a publish validation token")
		}
	}
}

func TestAToolkitImportReadsTheSwitchOfTheExportedToolkit(t *testing.T) {
	for name, tc := range map[string]struct {
		toolkit map[string]any
		want    bool
	}{
		"off":     {map[string]any{"meta": map[string]any{"discovery_off": true}}, true},
		"on":      {map[string]any{"meta": map[string]any{"discovery_off": false}}, false},
		"no meta": {map[string]any{}, false},
		"other":   {map[string]any{"meta": map[string]any{"mcp": true}}, false},
	} {
		if got := importedDiscoveryOff(tc.toolkit); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
	// The import never writes "on", so an MCP toolkit that was on starts off.
	if statement := importToolkitInsertSQL("p_x"); strings.Contains(statement, `"discovery_off":false`) || !discoveryoff.ToolkitOff("mcp", map[string]any{}) {
		t.Errorf("an imported MCP toolkit can start on: %s", statement)
	}
}
