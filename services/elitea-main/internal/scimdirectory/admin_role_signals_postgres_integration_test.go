package scimdirectory

// A SCIM push that adds or removes an administration role derives
// access.admin_role_changed from its admin.access.changed event (ADR-0059
// R1.6, issue #2510): llm_manager is a locked role, so it is high, and the
// actor of a push is the system "scim".
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

func TestAGroupPushDerivesARoleChangedSignalPerChange(t *testing.T) {
	pool := newAdminCorpusPool(t)
	signaltest.ApplyLedger(t, pool)
	signaltest.Install(t)
	store := NewStore(pool)
	ctx := context.Background()
	alice := seedCorpusUser(t, pool, "r16-alice@corp.example")

	binding, err := store.CreateBindingChecked(ctx, BindingSpec{
		DisplayName: "LLM Managers", Mode: BindingModeAdministration, RoleName: "llm_manager",
	}, nil)
	require.NoError(t, err)
	_, err = store.ApplyGroupOperations(ctx, binding.ID, []GroupOperation{{Kind: GroupAddMembers, Members: []objectids.UserID{alice}}})
	require.NoError(t, err)
	_, err = store.ApplyGroupOperations(ctx, binding.ID, []GroupOperation{{Kind: GroupRemoveMembers, Members: []objectids.UserID{alice}}})
	require.NoError(t, err)

	require.Equal(t, 2, accessEvents(t, pool, alice))
	signals := signaltest.Signals(t, pool)
	require.Len(t, signals, 2)
	for _, s := range signals {
		require.Equal(t, securitysignal.TypeAdminRoleChanged, s.Type)
		require.Equal(t, securitysignal.SeverityHigh, s.Severity)
		require.Equal(t, securitysignal.Actor{Type: "system", ID: "scim", Role: "subject"}, s.Actor)
	}
}
