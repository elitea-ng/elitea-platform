package api

// The project export sink routes (ADR-0058 E4.13a, issue 2400) through the
// production router: each needs models.project_settings.edit in the path
// project. A member without it gets 403 before the handler; with it the
// request reaches the handler, which answers 503 sink_store_unavailable
// here (no database). A non-member gets 403 as well.

import (
	"net/http"
	"strings"
	"testing"

	v2configs "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/configurations"
)

func TestProjectAuditExportRoutesNeedProjectSettingsEdit(t *testing.T) {
	routes := []platformGateRoute{
		{method: http.MethodGet, path: "/api/v2/projects/00000000-0000-0000-0000-000000000007/audit_export/sinks"},
		{method: http.MethodPost, path: "/api/v2/projects/00000000-0000-0000-0000-000000000007/audit_export/sinks", body: `{"name":"siem","target":"https://r.example/in"}`},
		{method: http.MethodGet, path: "/api/v2/projects/00000000-0000-0000-0000-000000000007/audit_export/sinks/0b9c7d2e-4f1a-4c55-9d1e-2f6a8e3b7c11"},
		{method: http.MethodPut, path: "/api/v2/projects/00000000-0000-0000-0000-000000000007/audit_export/sinks/0b9c7d2e-4f1a-4c55-9d1e-2f6a8e3b7c11", body: `{"enabled":false}`},
		{method: http.MethodDelete, path: "/api/v2/projects/00000000-0000-0000-0000-000000000007/audit_export/sinks/0b9c7d2e-4f1a-4c55-9d1e-2f6a8e3b7c11"},
		{method: http.MethodPost, path: "/api/v2/projects/00000000-0000-0000-0000-000000000007/audit_export/sinks/0b9c7d2e-4f1a-4c55-9d1e-2f6a8e3b7c11/test"},
		{method: http.MethodGet, path: "/api/v2/projects/00000000-0000-0000-0000-000000000007/audit_export/settings"},
	}
	admin := newModeRouter(t, modeResolver{member: []string{v2configs.ProjectSettingsEditPermission}})
	member := newModeRouter(t, modeResolver{member: []string{"models.applications.applications.view"}})
	outsider := newModeRouter(t, modeResolver{})
	for _, route := range routes {
		name := route.method + " " + route.path
		if rec := servePlatformGate(t, member, route.method, route.path, route.body); rec.Code != http.StatusForbidden {
			t.Errorf("%s without models.project_settings.edit = %d, want 403", name, rec.Code)
		}
		if rec := servePlatformGate(t, outsider, route.method, route.path, route.body); rec.Code != http.StatusForbidden {
			t.Errorf("%s for a non-member = %d, want 403", name, rec.Code)
		}
		rec := servePlatformGate(t, admin, route.method, route.path, route.body)
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "sink_store_unavailable") {
			t.Errorf("%s with models.project_settings.edit = %d %s, want the handler's 503", name, rec.Code, rec.Body.String())
		}
	}
}
