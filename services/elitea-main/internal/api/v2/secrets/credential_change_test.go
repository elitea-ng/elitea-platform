package secrets

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"
)

var testOwner = objectids.ProjectIDFromTestNumber(7)

type vaultChanges struct{ owners []objectids.ProjectID }

func (*vaultChanges) RowChanged(context.Context, objectids.ProjectID, string) {}

func (v *vaultChanges) VaultChanged(_ context.Context, owner objectids.ProjectID) {
	v.owners = append(v.owners, owner)
}

func (*vaultChanges) ModelsChanged(context.Context, objectids.ProjectID) {}

// A committed change of a project vault announces its project (issue #3515).
// The admin vault and a malformed id announce nothing.
func TestAnnounceVaultChangeNamesOnlyProjectVaults(t *testing.T) {
	changes := &vaultChanges{}
	h := &Handler{}
	WithCredentialChanges(changes)(h)
	for _, id := range []string{"project-" + testOwner.String(), "admin", "project-00000000-0000-0000-0000-000000000000", "project--1", "project-x", "project-7", testOwner.String()} {
		h.announceVaultChange(context.Background(), id)
	}
	if len(changes.owners) != 1 || changes.owners[0] != testOwner {
		t.Fatalf("announced %v, want [%s]", changes.owners, testOwner)
	}
	(&Handler{}).announceVaultChange(context.Background(), "project-"+testOwner.String())
}
