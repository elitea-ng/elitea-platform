package configurations

import (
	"context"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

type grantedPermissions []string

func (g grantedPermissions) ResolvePermissions(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
	return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(3), Permissions: g}, nil
}

// The cloud executor project setting (ADR-0034 decision 11) is written under
// models.project_settings.edit as well as the configuration permission; every
// other type is not affected.
func TestCloudExecutorSettingNeedsTheProjectSettingsPermission(t *testing.T) {
	ctx := auth.ContextWithUser(context.Background(), auth.User{UserID: "00000000-0000-0000-0000-000000000003", AuthType: "token"})
	editor := &Handler{permissionResolver: grantedPermissions{"configurations.configuration.create"}}
	admin := &Handler{permissionResolver: grantedPermissions{"configurations.configuration.create", ProjectSettingsEditPermission}}
	if !editor.projectSettingsWriteForbidden(ctx, "00000000-0000-0000-0000-000000000007", "cloud_executor") {
		t.Fatalf("an editor without models.project_settings.edit may write the cloud executor setting")
	}
	if editor.projectSettingsWriteForbidden(ctx, "00000000-0000-0000-0000-000000000007", "github") {
		t.Fatalf("an ordinary type was gated")
	}
	if !editor.projectSettingsWriteForbidden(ctx, "00000000-0000-0000-0000-000000000007", "github", "cloud_executor") {
		t.Fatalf("an update that changes a row INTO cloud_executor was not gated")
	}
	if admin.projectSettingsWriteForbidden(ctx, "00000000-0000-0000-0000-000000000007", "cloud_executor") {
		t.Fatalf("a project admin was refused")
	}
	if !(&Handler{}).projectSettingsWriteForbidden(context.Background(), "00000000-0000-0000-0000-000000000007", "cloud_executor") {
		t.Fatalf("a caller with no principal was allowed")
	}
}

// The worker egress project setting (ADR-0044 decision 2) widens what a
// project's runs reach, so its writes take the same gate.
func TestWorkerEgressSettingNeedsTheProjectSettingsPermission(t *testing.T) {
	ctx := auth.ContextWithUser(context.Background(), auth.User{UserID: "00000000-0000-0000-0000-000000000003", AuthType: "token"})
	editor := &Handler{permissionResolver: grantedPermissions{"configurations.configuration.create"}}
	admin := &Handler{permissionResolver: grantedPermissions{"configurations.configuration.create", ProjectSettingsEditPermission}}
	if !editor.projectSettingsWriteForbidden(ctx, "00000000-0000-0000-0000-000000000007", "worker_egress") {
		t.Fatalf("an editor without models.project_settings.edit may write the worker egress setting")
	}
	if admin.projectSettingsWriteForbidden(ctx, "00000000-0000-0000-0000-000000000007", "worker_egress") {
		t.Fatalf("a project admin was refused")
	}
	if !editor.projectSettingsWriteForbidden(ctx, "00000000-0000-0000-0000-000000000007", "browser") {
		t.Fatalf("an editor without models.project_settings.edit may write the browser setting")
	}
	if !editor.projectSettingsWriteForbidden(ctx, "00000000-0000-0000-0000-000000000007", "computer_use") {
		t.Fatalf("an editor without models.project_settings.edit may write the computer_use setting")
	}
	if !editor.projectSettingsWriteForbidden(ctx, "00000000-0000-0000-0000-000000000007", "chat_discovery") {
		t.Fatalf("an editor without models.project_settings.edit may write the chat_discovery setting")
	}
	if admin.projectSettingsWriteForbidden(ctx, "00000000-0000-0000-0000-000000000007", "chat_discovery") {
		t.Fatalf("a project admin was refused the chat_discovery setting")
	}
	if admin.projectSettingsWriteForbidden(ctx, "00000000-0000-0000-0000-000000000007", "browser") {
		t.Fatalf("a project admin was refused the browser setting")
	}
}

// A request the route gate admitted through the central override (ADR-0059
// R0.6b) writes the guarded types only: the handler decides again on the
// types it is about to write, so a body the gate read differently from the
// handler cannot carry a credential in.
func TestACentrallyAdmittedWriteIsHeldToTheGuardedTypes(t *testing.T) {
	ctx := auth.ContextWithUser(context.Background(), auth.User{UserID: "00000000-0000-0000-0000-000000000003", AuthType: "token"})
	ctx = context.WithValue(ctx, centralSettingsAdmittedKey{}, true)
	central := &Handler{permissionResolver: grantedPermissions{"projects.settings.manage"}}
	for _, typeName := range []string{"github", "open_ai", "jira", ""} {
		if !central.projectSettingsWriteForbidden(ctx, "00000000-0000-0000-0000-000000000007", typeName) {
			t.Errorf("a centrally admitted write of %q is allowed", typeName)
		}
	}
	if central.projectSettingsWriteForbidden(ctx, "00000000-0000-0000-0000-000000000007", "cloud_executor") {
		t.Error("a centrally admitted write of cloud_executor is refused")
	}
	if !central.projectSettingsWriteForbidden(ctx, "00000000-0000-0000-0000-000000000007", "cloud_executor", "github") {
		t.Error("a centrally admitted change of cloud_executor into github is allowed")
	}
}
