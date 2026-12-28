package api

// The check a worker makes when it takes a backup or restore job: the person
// must still hold the right in that project and the account must not be
// suspended. Each refusal has its own test.

import (
	"context"
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/publicproject"
)

type fixedPermissions struct{ held []string }

func (f fixedPermissions) ResolvePermissions(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
	return auth.PermissionResolution{Permissions: f.held}, nil
}

func authorityJob(kind string) projectbackup.Job {
	return projectbackup.Job{
		ID: "00000000-0000-0000-0000-0000000000aa", Project: dbtest.DefaultProject.String(),
		Kind: kind, CreatedBy: dbtest.DefaultUserID.String(),
	}
}

func TestAWorkerRefusesAJobWhosePersonLostTheRightOrWasSuspended(t *testing.T) {
	t.Setenv(publicproject.Canonical, dbtest.DefaultProject.String())
	database := dbtest.New(t)
	ctx := context.Background()
	for name, tc := range map[string]struct {
		kind string
		held []string
	}{
		"backup right lost":  {projectbackup.KindBackup, []string{"project.restore.apply"}},
		"restore right lost": {projectbackup.KindRestore, []string{"project.backup.create"}},
		"nothing held":       {projectbackup.KindRestore, nil},
	} {
		authority := backupAuthority{pool: database.Pool, permissions: fixedPermissions{held: tc.held}}
		if err := authority.StillMay(ctx, authorityJob(tc.kind)); !errors.Is(err, projectbackup.ErrNoLongerAllowed) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	good := backupAuthority{pool: database.Pool, permissions: fixedPermissions{held: []string{"project.backup.create", "project.restore.apply"}}}
	for _, kind := range []string{projectbackup.KindBackup, projectbackup.KindRestore} {
		if err := good.StillMay(ctx, authorityJob(kind)); err != nil {
			t.Errorf("%s with the right: %v", kind, err)
		}
	}
	// The right is held, the account is suspended: the job is refused.
	if _, err := database.Pool.Exec(ctx, `UPDATE public.auth_core__user SET suspended = true WHERE id = $1`, dbtest.DefaultUserID.String()); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{projectbackup.KindBackup, projectbackup.KindRestore} {
		if err := good.StillMay(ctx, authorityJob(kind)); !errors.Is(err, projectbackup.ErrNoLongerAllowed) {
			t.Errorf("%s of a suspended account: got %v", kind, err)
		}
	}
}

// A suspended project takes no job, whatever rights the person holds.
func TestAWorkerRefusesAJobOfASuspendedProject(t *testing.T) {
	t.Setenv(publicproject.Canonical, dbtest.DefaultProject.String())
	database := dbtest.New(t)
	ctx := context.Background()
	good := backupAuthority{pool: database.Pool, permissions: fixedPermissions{held: []string{"project.backup.create", "project.restore.apply"}}}
	if err := good.StillMay(ctx, authorityJob(projectbackup.KindBackup)); err != nil {
		t.Fatalf("before the suspension: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `UPDATE centry.project SET suspended = true WHERE id = $1`, dbtest.DefaultProject.String()); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{projectbackup.KindBackup, projectbackup.KindRestore} {
		if err := good.StillMay(ctx, authorityJob(kind)); !errors.Is(err, projectbackup.ErrNoLongerAllowed) {
			t.Errorf("%s of a suspended project: got %v", kind, err)
		}
	}
}
