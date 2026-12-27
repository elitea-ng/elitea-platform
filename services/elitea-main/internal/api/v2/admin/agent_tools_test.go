package admin

import (
	"math"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

type invalidatorStub struct{ dropped int }

func (s *invalidatorStub) Invalidate() { s.dropped++ }

// ADR-0050 decision 3: the agents section refuses a ceiling out of range and
// a tool key that is not "toolkit/tool".
func TestValidateAgentToolsValues(t *testing.T) {
	t.Parallel()
	for name, values := range map[string]map[string]any{
		"defaults":  {},
		"ceiling":   {platformconfig.KeyAgentsMaxToolLimit: float64(25)},
		"allowlist": {platformconfig.KeyAgentsUnattendedToolsAllowlist: []any{"github/create_comment", "jira/*"}},
		"depth 1":   {platformconfig.KeyAgentsSubagentsMaxDepth: float64(1)},
		"depth 2":   {platformconfig.KeyAgentsSubagentsMaxDepth: float64(2)},
		"depth 6":   {platformconfig.KeyAgentsSubagentsMaxDepth: float64(6)},
	} {
		if reason := validateAgentToolsValues(platformconfig.SectionAgents, values); reason != "" {
			t.Errorf("%s: refused: %s", name, reason)
		}
	}
	for name, values := range map[string]map[string]any{
		"fraction":  {platformconfig.KeyAgentsMaxToolLimit: 2.5},
		"negative":  {platformconfig.KeyAgentsMaxToolLimit: float64(-1)},
		"too high":  {platformconfig.KeyAgentsMaxToolLimit: float64(platformconfig.MaxAgentsMaxToolLimit + 1)},
		"not list":  {platformconfig.KeyAgentsUnattendedToolsAllowlist: "github/*"},
		"bad key":   {platformconfig.KeyAgentsUnattendedToolsAllowlist: []any{"github"}},
		"partial *": {platformconfig.KeyAgentsUnattendedToolsAllowlist: []any{"github/create_*"}},
		"depth 7":   {platformconfig.KeyAgentsSubagentsMaxDepth: float64(7)},
		"depth 0":   {platformconfig.KeyAgentsSubagentsMaxDepth: float64(0)},
		"depth 2.5": {platformconfig.KeyAgentsSubagentsMaxDepth: 2.5},
		"depth NaN": {platformconfig.KeyAgentsSubagentsMaxDepth: math.NaN()},
	} {
		reason := validateAgentToolsValues(platformconfig.SectionAgents, values)
		if reason == "" {
			t.Errorf("%s: want a refusal", name)
			continue
		}
		if strings.HasPrefix(name, "depth ") && reason != `"subagents_max_depth" must be a whole number from 1 to 6` {
			t.Errorf("%s: got refusal %q, want range 1 to 6", name, reason)
		}
	}
	if validateAgentToolsValues("run_caps", map[string]any{platformconfig.KeyAgentsMaxToolLimit: "x"}) != "" {
		t.Error("another section is not checked here")
	}
}

func TestAgentToolsSaveDropsTheCache(t *testing.T) {
	t.Parallel()
	cache := &invalidatorStub{}
	h := &Handler{}
	WithAgentToolsCache(cache)(h)
	h.invalidateAgentTools("run_caps")
	h.invalidateAgentTools(platformconfig.SectionAgents)
	if cache.dropped != 1 {
		t.Fatalf("dropped = %d, want 1", cache.dropped)
	}
}
