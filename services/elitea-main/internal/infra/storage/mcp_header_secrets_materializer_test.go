package storage

import (
	"context"
	"strings"
	"testing"

	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
)

// Issue #4088: a Remote MCP's header names project secrets, either the
// reference a save sealed (`{{secret.<32 hex>}}`) or one the user typed
// (`Bearer {{secret.NAME}}`). The run-time reader resolves both, from the
// project vault, for a tool call and for the run's tool discovery, so the
// worker dials with the value and never the placeholder. The values are
// placeholders.
func TestMCPHeaderSecretReferencesResolveForTheRunAndItsDiscovery(t *testing.T) {
	const sealed = "0123456789abcdef0123456789abcdef"
	loader := &fakeSecretVaultLoader{
		projects: map[int64]SecretVault{7: &fakeSecretVault{
			regular: map[string]string{"user_token": "test-user-token"},
			hidden:  map[string]string{sealed: "Bearer test-sealed-token"},
		}},
		projectLoads: map[int64]int{},
	}
	unsecreter, err := NewCurrentVaultUnsecreter(loader)
	if err != nil {
		t.Fatal(err)
	}
	materializer := newCurrentConfigurationsMaterializerForTest(t, unsecreter)
	settings := `{"url":"https://mcp.example.test/mcp","headers":{"Authorization":"{{secret.` + sealed + `}}","X-User":"Bearer {{secret.user_token}}","X-Plain":"kept"}}`
	check := func(name string, headers map[string]any) {
		t.Helper()
		if headers["Authorization"] != "Bearer test-sealed-token" || headers["X-User"] != "Bearer test-user-token" || headers["X-Plain"] != "kept" {
			t.Fatalf("%s: headers = %v, want every reference resolved", name, headers)
		}
	}

	call := ContentAuthorization{ResourceProjectID: "7", ActorID: "42",
		CapabilityID: executiondomain.ToolkitCallToolCapability, SemanticRole: executiondomain.ToolkitCallToolSettingsRole}
	result, err := materializer.MaterializeContent(context.Background(), call,
		[]byte(`{"id":19,"type":"mcp","toolkit_name":"remote","settings":`+settings+`}`), 256*1024)
	if err != nil {
		t.Fatal(err)
	}
	object, err := decodeCurrentMaterializationObject(result)
	if err != nil {
		t.Fatal(err)
	}
	check("tool call", object["settings"].(map[string]any)["headers"].(map[string]any))

	discovery := ContentAuthorization{ResourceProjectID: "7", ToolkitType: "mcp", ActorID: "42",
		CapabilityID: executiondomain.ToolkitAvailableToolsCapability, SemanticRole: executiondomain.ToolkitAvailableToolsSettingsRole}
	result, err = materializer.MaterializeContent(context.Background(), discovery, []byte(settings), 256*1024)
	if err != nil {
		t.Fatal(err)
	}
	object, err = decodeCurrentMaterializationObject(result)
	if err != nil {
		t.Fatal(err)
	}
	check("discovery", object["headers"].(map[string]any))
	if strings.Contains(string(result), "{{secret.") {
		t.Fatal("a placeholder reached the worker")
	}
}
