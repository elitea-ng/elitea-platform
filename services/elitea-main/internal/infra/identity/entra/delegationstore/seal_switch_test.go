package delegationstore_test

import (
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/identity/entra/delegationstore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal/vaultsealtest"
)

// The form of a stored assertion after the switch is the form before it with
// the tenant project written as its GUID, and nothing else changes.
func TestDelegationsChangeOnlyTheProjectAtTheSwitch(t *testing.T) {
	vaultsealtest.RequireMovedIDs(t, delegationstore.DelegationsTable(), delegationstore.DelegationsAADAfterSwitch,
		[]any{int64(7), "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee", "tenant", "object", "66666666-7777-4888-9999-000000000000",
			"api://audience", time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)},
		map[int]string{0: "8f0f1c6e-4f5e-4a52-9d57-0d3b3d6a1c01"})
}
