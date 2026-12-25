package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	toolkits "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/toolkits"
	discovery "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitdiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

type toolkitDiscoveryStub struct {
	calls   int
	request discovery.Request
}

func (s *toolkitDiscoveryStub) AvailableTools(_ context.Context, r discovery.Request) (discovery.Result, error) {
	s.calls++
	s.request = r
	return discovery.Result{Tools: []discovery.Tool{{Name: "list_issues"}}, ArgsSchemas: map[string]json.RawMessage{"list_issues": json.RawMessage(`{"type":"object"}`)}}, nil
}
func TestInternalToolkitDiscoveryUsesSameHandlerAndPermission(t *testing.T) {
	for _, allowed := range []bool{true, false} {
		t.Run(map[bool]string{true: "allowed", false: "denied"}[allowed], func(t *testing.T) {
			source := &toolkitDiscoveryStub{}
			handler := toolkits.NewHandler(nil, toolkits.WithDiscovery(source))
			executor := newHandlerInternalToolkitExecutor(handler)
			permission := "models.applications.tool.details"
			permissions := &recordingInternalPermissionResolver{resolution: auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(41)}}
			if allowed {
				permissions.resolution.Permissions = []string{permission}
			}
			router := internalToolkitRouter(t, internalToolkitTool(internalAvailableTools, permission), executor, permissions)
			response := post(t, router, "/app/00000000-0000-0000-0000-000000000007/mcp/elitea_core/toolkits", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"internal_toolkit_test","arguments":{"project_id":"00000000-0000-0000-0000-000000000007","toolkit_id":"00000000-0000-0000-0000-000000000019"}}}`)
			if response.Code != http.StatusOK {
				t.Fatalf("HTTP %d", response.Code)
			}
			if allowed && (source.calls != 1 || source.request != (discovery.Request{ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(41), ToolkitID: objectids.ToolkitIDFromTestNumber(19)})) {
				t.Fatal("discovery scope drift")
			}
			if !allowed && source.calls != 0 {
				t.Fatal("denied MCP invocation dispatched")
			}
		})
	}
}
func TestInternalToolkitDiscoveryCatalogueRequiresRuntime(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		found := false
		for _, tool := range internalToolkitTools(enabled) {
			if tool.internalToolkitOperation == internalAvailableTools {
				found = true
			}
		}
		if found != enabled {
			t.Fatal("runtime activation did not control catalogue")
		}
	}
}
