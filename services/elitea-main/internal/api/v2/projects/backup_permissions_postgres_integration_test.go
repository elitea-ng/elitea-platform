package projects_test

// The project administrator of a project that the create route just made holds
// every permission that project backup and restore ask for, on a database built
// from migrations alone (issue 3920). The first version of the secrets policy
// asked for `configuration.secrets.secret.view`, an administration-mode
// permission of the global vault, so this person got permission_missing for
// "passwords and keys" in every new project. Asking for that string again makes
// this test fail.

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacyrbac"
)

func TestTheAdminOfANewProjectHoldsWhatBackupAndRestoreAsk(t *testing.T) {
	pool := newOnboardingPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	environment := newOnboardingEnvironment(ctx, t, pool)
	projectID := environment.createProject(ctx, t, map[string]any{
		"name": "Backup Onboarding", "project_admin_email": onboardingMakerEmail,
	})
	id := onboardingMakerID.String()
	resolution, err := legacyrbac.NewPostgresResolver(pool).ResolvePermissions(ctx, auth.User{ID: id, UserID: id}, auth.PermissionModeDefault, projectID.String())
	if err != nil {
		t.Fatal(err)
	}
	for _, need := range []string{
		"project.backup.create", "project.backup.download", "project.restore.apply",
		"configuration.secrets.secret.list", "configuration.secrets.secret.unsecret",
		"configuration.secrets.secret.create", "configuration.secrets.secret.edit",
		// The saved credentials: read and create (the secrets category carries them).
		"configurations.configurations.list", "configurations.configuration.details", "configurations.configuration.create",
		// The members category, and the approval of restored agent memory.
		"configuration.users.users.view", "configuration.users.users.create", "configuration.users.users.edit",
		"models.applications.memory.approve",
	} {
		if !slices.Contains(resolution.Permissions, need) {
			t.Errorf("the admin of a new project lacks %s", need)
		}
	}
}
