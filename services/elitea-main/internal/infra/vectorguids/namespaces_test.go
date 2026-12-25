package vectorguids

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// The values below are pinned in Rust too (services/elitea-vector/src/guid_keys.rs,
// the test of the old and the new formulas). They were computed once, outside
// both programs. A change of any one orphans stored vectors.
const (
	pinnedProject = "0b0f8c1e-6c1a-4d8e-9b1a-2f6d1c3e4a5b"
	pinnedToolkit = "1c1f8c1e-6c1a-4d8e-9b1a-2f6d1c3e4a5c"
	pinnedAgent   = "a0a0a0a0-1111-4222-8333-444455556666"
)

func TestTheAgentMemoryRootIsPinned(t *testing.T) {
	require.Equal(t, "69ed2747-e517-5e63-bc96-de8b97d5d76a", agentMemoryRoot.String())
}

func TestTheNamespacesBeforeTheSwitchArePinned(t *testing.T) {
	require.Equal(t, "61022cdb-2ce9-59d9-b99f-a09b768b240e", legacyInventoryNamespace(7, 12))
	require.Equal(t, "d2573875-878f-59e6-b922-71fca8e54c52", legacyDeepWikiNamespace(7, "octo-repo"))
	require.Equal(t, "df3758d7-fc8d-54dd-a28d-fbc8ec29b555", legacyAgentMemoryNamespace(7, 21))
	require.Equal(t, "69bebc3d-aca9-8053-a7e8-b366c5c96d3f", legacyMemoryNamespace(12, "default"))
}

func TestTheNamespacesNowArePinned(t *testing.T) {
	require.Equal(t, "dddf8a4e-1eee-52a5-a26b-10089e8125c5", inventoryNamespace(pinnedProject, pinnedToolkit))
	require.Equal(t, "813d6d97-691a-5cf7-829f-7d6fd3549400", deepWikiNamespace(pinnedProject, "octo-repo"))
	require.Equal(t, "96837dcd-2dc9-528e-9a2c-4b8f9e91cc84", agentMemoryNamespace(pinnedProject, pinnedAgent))
	require.Equal(t, "42816a91-1f2a-845d-ab03-2284676c676c", memoryNamespaceNow(pinnedToolkit, "default"))
}

func TestAMemoryNamespaceIsACustomVersionUUID(t *testing.T) {
	for _, text := range []string{legacyMemoryNamespace(12, "default"), memoryNamespaceNow(pinnedToolkit, "team")} {
		id := uuid.MustParse(text)
		require.Equal(t, uuid.Version(8), id.Version())
		require.Equal(t, uuid.RFC4122, id.Variant())
	}
}

func TestAPointIdBeforeTheSwitchIsPinned(t *testing.T) {
	namespace := uuid.UUID{15: 7} // Uuid::from_u128(7) in the Rust test
	parts := []string{"toolkit_index", "g", "doc", "0", "document"}
	require.Equal(t, "f4679146-b1f8-5904-8769-386b56372e68", legacyPointID("7", namespace, parts...).String())
	// The project part is the GUID text now, so the same point has another id.
	require.Equal(t, "7e16d7be-c502-5153-8ddb-5c8173c61a4d", legacyPointID(pinnedProject, namespace, parts...).String())
}

func TestEveryNumberAndGUIDGivesAnotherNamespace(t *testing.T) {
	seen := map[string]string{}
	for name, ns := range map[string]string{
		"inventory-old": legacyInventoryNamespace(7, 12),
		"inventory-new": inventoryNamespace(pinnedProject, pinnedToolkit),
		"wiki-old":      legacyDeepWikiNamespace(7, "w"),
		"wiki-new":      deepWikiNamespace(pinnedProject, "w"),
		"agent-old":     legacyAgentMemoryNamespace(7, 12),
		"agent-new":     agentMemoryNamespace(pinnedProject, pinnedAgent),
		"memory-old":    legacyMemoryNamespace(12, "default"),
		"memory-new":    memoryNamespaceNow(pinnedToolkit, "default"),
		"memory-label":  memoryNamespaceNow(pinnedToolkit, "other"),
	} {
		if other, dup := seen[ns]; dup {
			t.Fatalf("%s and %s share %s", name, other, ns)
		}
		seen[ns] = name
	}
}
