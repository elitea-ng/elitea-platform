package provideroauth_test

import (
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/provideroauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal/vaultsealtest"
)

const (
	projectGUID = "8f0f1c6e-4f5e-4a52-9d57-0d3b3d6a1c01"
	personGUID  = "3f1c9a52-7e4b-4c8d-a6f0-1b2d3e4f5a60"
	targetUUID  = "11111111-2222-4333-8444-555555555555"
	agentUUID   = "66666666-7777-4888-9999-000000000000"
)

// The form of a stored token after the switch is the form before it with the
// project and the person written as their GUIDs, and nothing else changes.
func TestGrantsAndConsentStatesChangeOnlyTheMovingIDsAtTheSwitch(t *testing.T) {
	vaultsealtest.RequireMovedIDs(t, provideroauth.GrantsTable(), provideroauth.GrantsAADAfterSwitch,
		[]any{"aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee", int64(7), "atlassian", targetUUID, int64(5), agentUUID},
		map[int]string{1: projectGUID, 4: personGUID})

	digest := make([]byte, 32)
	vaultsealtest.RequireMovedIDs(t, provideroauth.ConsentStatesTable(), provideroauth.ConsentStatesAADAfterSwitch,
		[]any{digest, "atlassian", int64(7), int64(5), agentUUID, targetUUID, "https://example.test/cb",
			time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)},
		map[int]string{2: projectGUID, 3: personGUID})
}
