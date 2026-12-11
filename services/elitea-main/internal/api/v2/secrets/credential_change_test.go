package secrets

import (
	"context"
	"testing"
)

type vaultChanges struct{ owners []int64 }

func (*vaultChanges) RowChanged(context.Context, int64, string) {}

func (v *vaultChanges) VaultChanged(_ context.Context, owner int64) {
	v.owners = append(v.owners, owner)
}

func (*vaultChanges) ModelsChanged(context.Context, int64) {}

// A committed change of a project vault announces its project (issue #3515).
// The admin vault and a malformed id announce nothing.
func TestAnnounceVaultChangeNamesOnlyProjectVaults(t *testing.T) {
	changes := &vaultChanges{}
	h := &Handler{}
	WithCredentialChanges(changes)(h)
	for _, id := range []string{"project-7", "admin", "project-0", "project--1", "project-x", "7"} {
		h.announceVaultChange(context.Background(), id)
	}
	if len(changes.owners) != 1 || changes.owners[0] != 7 {
		t.Fatalf("announced %v, want [7]", changes.owners)
	}
	(&Handler{}).announceVaultChange(context.Background(), "project-7")
}
