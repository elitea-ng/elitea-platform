package idforms_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/idforms"
)

// These are the forms stored before the switch to GUIDs. The switch rewrites a
// stored key by taking the number out and putting the GUID in; the same
// builders make both.
func TestTheStoredKeysKeepTheirForm(t *testing.T) {
	require.Equal(t, "project-7", idforms.ProjectVaultRowID("7"))
	require.Equal(t, "admin", idforms.AdminVaultRowID)
	require.Equal(t, "7:API_KEY", idforms.ToolkitSecretKey("7", "API_KEY"))
	require.Equal(t, "b/9/r", idforms.GrantUseKey("b", "9", "r"))
	guid := "8f0f1c6e-4f5e-4a52-9d57-0d3b3d6a1c01"
	require.Equal(t, "project-"+guid, idforms.ProjectVaultRowID(guid))
}
