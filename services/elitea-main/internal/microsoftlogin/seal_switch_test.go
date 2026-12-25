package microsoftlogin_test

import (
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/microsoftlogin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal/vaultsealtest"
)

// The form of a sign-in secret after the switch is the form before it with the
// tenant project written as its GUID, and nothing else changes.
func TestSignInStoresChangeOnlyTheMovingIDsAtTheSwitch(t *testing.T) {
	digest := make([]byte, 32)
	expires := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	binding := []any{int64(5), int64(7), "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee", "user", "app", "web", "challenge",
		"fingerprint", "authority", "scope"}
	guid := "8f0f1c6e-4f5e-4a52-9d57-0d3b3d6a1c01"
	personGUID := "3f1c9a52-7e4b-4c8d-a6f0-1b2d3e4f5a60"

	vaultsealtest.RequireMovedIDs(t, microsoftlogin.StatesTable(), microsoftlogin.StatesAADAfterSwitch,
		append([]any{digest, "https://example.test/cb", expires}, binding...), map[int]string{3: personGUID, 4: guid})
	vaultsealtest.RequireMovedIDs(t, microsoftlogin.HandoffsTable(), microsoftlogin.HandoffsAADAfterSwitch,
		append([]any{digest, digest, "tid", "oid", expires}, binding...), map[int]string{5: personGUID, 6: guid})
}
