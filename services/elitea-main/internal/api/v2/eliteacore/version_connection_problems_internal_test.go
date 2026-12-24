package eliteacore

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/configurations"
)

func TestAnMCPToolkitThatSignsAPersonInIsNotReadyForAWebhook(t *testing.T) {
	for name, test := range map[string]struct {
		settings map[string]any
		want     bool
	}{
		"an oauth block":         {map[string]any{"oauth": map[string]any{"client_id": "x"}}, true},
		"oauth switched on":      {map[string]any{"use_oauth": true}, true},
		"oauth switched off":     {map[string]any{"use_oauth": false}, false},
		"an empty oauth block":   {map[string]any{"oauth": map[string]any{}}, false},
		"an oauth authorization": {map[string]any{"authorization_type": "OAuth2"}, true},
		"a browser sign-in":      {map[string]any{"auth_type": "browser"}, true},
		"a static header":        {map[string]any{"url": "https://example.test/mcp", "headers": map[string]any{"X-Key": "k"}}, false},
		"a bearer authorization": {map[string]any{"authorization_type": "bearer"}, false},
		"no settings":            {nil, false},
	} {
		if got := mcpNeedsSignIn(versionToolkit{toolType: "mcp", settings: test.settings}); got != test.want {
			t.Errorf("%s: needs a sign-in = %v, want %v", name, got, test.want)
		}
	}
}

func TestTheToolOfAToolkitErrorIsReadFromItsLocation(t *testing.T) {
	toolkit := objectids.ToolkitIDFromTestNumber(12)
	entry := toolkitErrorEntry(toolkit, configurations.ToolkitCredentialVerdict{Unresolved: true, Message: "x"})
	if id, ok := toolIDOfError(entry); !ok || id != toolkit {
		t.Fatalf("tool id = %s, %v, want %s", id, ok, toolkit)
	}
	if _, ok := toolIDOfError(map[string]any{"loc": []any{"tools"}}); ok {
		t.Fatal("a location with no tool id gave one")
	}
	if !alreadyReported([]ConnectionProblem{{ToolID: toolkit}}, toolkit) || alreadyReported(nil, toolkit) {
		t.Fatal("alreadyReported")
	}
}
