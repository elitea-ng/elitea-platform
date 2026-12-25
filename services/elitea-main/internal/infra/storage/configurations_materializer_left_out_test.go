package storage

import (
	"context"
	"encoding/json"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"

	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
)

// #4028: a toolkit the freeze left out (its credential was deleted) carries
// empty settings and a reason. The claim-time materializer must pass it
// through untouched: a prebuilt MCP type would otherwise be refused for
// settings it no longer has, and the whole turn with it.
func TestCurrentConfigurationsMaterializerPassesLeftOutToolkitThrough(t *testing.T) {
	t.Parallel()
	materializer := newCurrentConfigurationsMaterializerForTest(t, &currentMaterializationUnsecreterStub{})
	leftOut := map[string]any{
		"id": "00000000-0000-0000-0000-000000000019", "type": "mcp_github", "toolkit_name": "broken",
		"settings": map[string]any{},
		agentexecutionapp.FrozenToolkitUnavailableReasonKey: agentexecutionapp.FrozenToolkitCredentialUnavailable,
	}
	source, err := json.Marshal(map[string]any{"id": "00000000-0000-0000-0000-000000000041", "tools": []any{leftOut}})
	if err != nil {
		t.Fatal(err)
	}
	materialized, err := materializer.MaterializeCurrentApplicationVersion(context.Background(), objectids.ProjectIDFromTestNumber(1), objectids.UserIDFromTestNumber(7), objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), source)
	if err != nil {
		t.Fatalf("MaterializeCurrentApplicationVersion: %v", err)
	}
	var version struct {
		Tools []map[string]any `json:"tools"`
	}
	if err := json.Unmarshal(materialized, &version); err != nil {
		t.Fatal(err)
	}
	if len(version.Tools) != 1 ||
		version.Tools[0][agentexecutionapp.FrozenToolkitUnavailableReasonKey] != agentexecutionapp.FrozenToolkitCredentialUnavailable ||
		len(version.Tools[0]["settings"].(map[string]any)) != 0 {
		t.Fatalf("tools=%#v", version.Tools)
	}
}
