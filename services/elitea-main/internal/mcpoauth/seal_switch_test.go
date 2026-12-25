package mcpoauth_test

import (
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/mcpoauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal/vaultsealtest"
)

const (
	projectGUID = "8f0f1c6e-4f5e-4a52-9d57-0d3b3d6a1c01"
	personGUID  = "3f1c9a52-7e4b-4c8d-a6f0-1b2d3e4f5a60"
	toolkitGUID = "0b8e5c2a-91d4-4f0e-a3c7-6d2f1e9b7a44"
)

// The form of a stored secret after the switch is the form before it with the
// project and the person, and for a delegated grant the toolkit, written as
// GUIDs, and nothing else changes.
func TestMCPOAuthStoresChangeOnlyTheMovingIDsAtTheSwitch(t *testing.T) {
	vaultsealtest.RequireMovedIDs(t, mcpoauth.ClientsTable(), mcpoauth.ClientsAADAfterSwitch,
		[]any{"reference", int64(7), int64(5), "client", "https://example.test/token", "https://example.test/mcp"},
		map[int]string{1: projectGUID, 2: personGUID})

	vaultsealtest.RequireMovedIDs(t, mcpoauth.TokensTable(), mcpoauth.TokensAADAfterSwitch,
		[]any{"reference", int64(7), int64(5), int64(9), "https://example.test/mcp", time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)},
		map[int]string{1: projectGUID, 2: personGUID, 3: toolkitGUID})
}
