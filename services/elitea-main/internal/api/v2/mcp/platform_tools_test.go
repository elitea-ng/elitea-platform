package mcp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// CallPlatformTool is the endpoint's own dispatch, in process (issue 1231):
// the category's listing, the operation's own permission against the caller
// on the request, the project clamp, and the executor's answer.
func TestCallPlatformToolRunsTheCategoryOperationAsTheCaller(t *testing.T) {
	const permission = "models.notifications.notifications.view"
	executor := &recordingInternalNotificationExecutor{result: internalApplicationExecution{status: http.StatusOK, body: []byte(`{"rows":[]}`)}}
	permissions := &recordingInternalPermissionResolver{resolution: auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(41), Permissions: []string{permission}}}
	handler := NewHandler(nil, nil, nil, permissions)
	var asked scope
	handler.source = &funcSource{fn: func(_ string, s scope) ([]Tool, error) {
		asked = s
		return []Tool{internalNotificationTool(internalListNotifications, permission)}, nil
	}}
	handler.internalNotifications = executor
	request := httptest.NewRequest(http.MethodPost, "/", nil)
	request = request.WithContext(auth.ContextWithUser(request.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000041", UserID: "00000000-0000-0000-0000-000000000041", AuthType: "token"}))

	outcome, err := handler.CallPlatformTool(request, objectids.ProjectIDFromTestNumber(7), "mcp_elitea_internal_notifications", "internal_notification_test", json.RawMessage(`{"limit":3}`))
	if err != nil || outcome.IsError || outcome.Text != `{"rows":[]}` {
		t.Fatalf("outcome = %+v, %v", outcome, err)
	}
	if asked.kind != scopeCategory || asked.category != "notifications" {
		t.Fatalf("listed scope = %+v", asked)
	}
	if executor.calls != 1 || executor.projectID != objectids.ProjectIDFromTestNumber(7) || executor.actorID != objectids.UserIDFromTestNumber(41) ||
		executor.arguments["project_id"] != guidText(7) || executor.arguments["limit"] != json.Number("3") {
		t.Fatalf("executor = %+v", executor)
	}
	if permissions.projectID != guidText(7) {
		t.Fatalf("permissions resolved for project %q", permissions.projectID)
	}

	// Another project in the arguments is refused, as on the endpoint.
	outcome, err = handler.CallPlatformTool(request, objectids.ProjectIDFromTestNumber(7), "mcp_elitea_internal_notifications", "internal_notification_test", json.RawMessage(`{"project_id":"00000000-0000-0000-0000-000000000008"}`))
	if err != nil || !outcome.IsError || executor.calls != 1 {
		t.Fatalf("cross-project outcome = %+v, %v (calls %d)", outcome, err, executor.calls)
	}
	// A caller without the operation's permission runs nothing.
	permissions.resolution.Permissions = nil
	outcome, err = handler.CallPlatformTool(request, objectids.ProjectIDFromTestNumber(7), "mcp_elitea_internal_notifications", "internal_notification_test", nil)
	if err != nil || !outcome.IsError || !strings.Contains(outcome.Text, permission) || executor.calls != 1 {
		t.Fatalf("unpermitted outcome = %+v, %v", outcome, err)
	}
	// An unknown tool names the category's tools; a type that is no builder
	// is not a platform tool.
	outcome, err = handler.CallPlatformTool(request, objectids.ProjectIDFromTestNumber(7), "mcp_elitea_internal_notifications", "nope", nil)
	if err != nil || !outcome.Unknown || len(outcome.Available) != 1 || outcome.Available[0] != "internal_notification_test" {
		t.Fatalf("unknown outcome = %+v, %v", outcome, err)
	}
	if _, err := handler.CallPlatformTool(request, objectids.ProjectIDFromTestNumber(7), "github", "x", nil); err == nil {
		t.Fatal("a saved toolkit type was dispatched as a platform tool")
	}
}

// PlatformTools is the category's tools/list listing (the resolved
// definition names them, client contract 1.16).
func TestPlatformToolsListsTheCategory(t *testing.T) {
	handler := NewHandler(nil, nil, nil, nil)
	var asked scope
	handler.source = &funcSource{fn: func(_ string, s scope) ([]Tool, error) {
		asked = s
		return []Tool{{Name: "a", Description: "first"}, {Name: "b"}}, nil
	}}
	listed, err := handler.PlatformTools(t.Context(), objectids.ProjectIDFromTestNumber(7), "mcp_elitea_internal_notifications")
	if err != nil || len(listed) != 2 || listed[0] != (PlatformToolInfo{Name: "a", Description: "first"}) || listed[1].Name != "b" {
		t.Fatalf("listed = %+v, %v", listed, err)
	}
	if asked.kind != scopeCategory || asked.category != "notifications" {
		t.Fatalf("listed scope = %+v", asked)
	}
	if _, err := handler.PlatformTools(t.Context(), objectids.ProjectIDFromTestNumber(7), "github"); err == nil {
		t.Fatal("a saved toolkit type was listed as a platform server")
	}
}
