package projectprovisioning_test

// A project delete removes the project's vault and credential rows in its
// deciding transaction. After the commit, the provisioner announces the
// vault to the LLM gateway's credential cache (issue #3515), so no gateway
// replica serves a secret of the deleted project until its cache TTL ends.
// A refused delete announces nothing.

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	v2secrets "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/projectprovisioning"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

type vaultChanges struct {
	mu     sync.Mutex
	vaults []objectids.ProjectID
}

func (*vaultChanges) RowChanged(context.Context, objectids.ProjectID, string) {}

func (v *vaultChanges) VaultChanged(_ context.Context, ownerProjectID objectids.ProjectID) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.vaults = append(v.vaults, ownerProjectID)
}

func (*vaultChanges) ModelsChanged(context.Context, objectids.ProjectID) {}

func (v *vaultChanges) seen() []objectids.ProjectID {
	v.mu.Lock()
	defer v.mu.Unlock()
	return append([]objectids.ProjectID(nil), v.vaults...)
}

func TestDeprovisionAnnouncesTheRemovedVaultAfterTheCommit(t *testing.T) {
	pool := newProvisioningPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	changes := &vaultChanges{}
	provisioner := projectprovisioning.New(pool, migrate.New(pool, platformmigrations.Files), nil,
		projectprovisioning.WithProjectVault(v2secrets.NewHandler(pool)),
		projectprovisioning.WithCredentialChanges(changes))
	created, err := provisioner.Provision(ctx, projectprovisioning.Request{
		Name: "Vault Announced", OwnerID: objectids.UserIDFromTestNumber(1), Limits: projectprovisioning.DefaultLimits(),
	})
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	projectID := created.ProjectID

	// A refused delete commits nothing, so it announces nothing.
	if _, err := pool.Exec(ctx, refuseProjectDeleteSQL); err != nil {
		t.Fatal(err)
	}
	if _, err := provisioner.Deprovision(ctx, projectID); !errors.Is(err, projectprovisioning.ErrProjectNotRemoved) {
		t.Fatalf("deprovision err = %v, want ErrProjectNotRemoved", err)
	}
	if got := changes.seen(); len(got) != 0 {
		t.Fatalf("a refused delete announced %v", got)
	}
	if _, err := pool.Exec(ctx, `DROP TRIGGER refuse_project_delete ON centry.project`); err != nil {
		t.Fatal(err)
	}

	if result, err := provisioner.Deprovision(ctx, projectID); err != nil {
		t.Fatalf("deprovision: %v (steps=%+v)", err, result.RollbackSteps)
	}
	if got := changes.seen(); len(got) != 1 || got[0] != projectID {
		t.Fatalf("announced %v, want the vault of project %s once", got, projectID)
	}
}
