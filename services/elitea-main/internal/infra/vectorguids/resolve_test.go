package vectorguids

import (
	"testing"

	"github.com/stretchr/testify/require"

	vectorv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/vector/v1"
)

const pinnedUser = "5e5f8c1e-6c1a-4d8e-9b1a-2f6d1c3e4a5f"

func project() *Project {
	return &Project{
		Number: 7, GUID: pinnedProject,
		Toolkits: []Toolkit{
			{Number: 12, GUID: pinnedToolkit, Labels: []string{"default", "team"}},
			{Number: 13, GUID: "2d1f8c1e-6c1a-4d8e-9b1a-2f6d1c3e4a5d", Labels: []string{"default"}},
		},
		Agents: []Agent{{Number: 21, GUID: pinnedAgent}},
		Wikis:  []string{"octo-repo"},
		Users:  map[int64]string{5: pinnedUser},
	}
}

func TestEverySourceFindsItsNewNamespace(t *testing.T) {
	p := project()
	cases := []struct {
		name   string
		source vectorv1.Source
		old    string
		want   Target
	}{
		{"toolkit index keeps its namespace", vectorv1.Source_SOURCE_TOOLKIT_INDEX, "6f1e2d3c-4b5a-4968-8776-5a4b3c2d1e0f", Target{}},
		{"inventory", vectorv1.Source_SOURCE_INVENTORY, legacyInventoryNamespace(7, 12), Target{Namespace: inventoryNamespace(pinnedProject, pinnedToolkit)}},
		{"agent memory", vectorv1.Source_SOURCE_AGENT_MEMORY, legacyAgentMemoryNamespace(7, 21), Target{Namespace: agentMemoryNamespace(pinnedProject, pinnedAgent)}},
		{"wiki", vectorv1.Source_SOURCE_DEEPWIKI, legacyDeepWikiNamespace(7, "octo-repo"), Target{Namespace: deepWikiNamespace(pinnedProject, "octo-repo")}},
		{"memory, default label", vectorv1.Source_SOURCE_MEMORY, legacyMemoryNamespace(12, "default"),
			Target{Namespace: memoryNamespaceNow(pinnedToolkit, "default"), ToolkitNumber: "12", ToolkitGUID: pinnedToolkit}},
		{"memory, own label", vectorv1.Source_SOURCE_MEMORY, legacyMemoryNamespace(12, "team"),
			Target{Namespace: memoryNamespaceNow(pinnedToolkit, "team"), ToolkitNumber: "12", ToolkitGUID: pinnedToolkit}},
	}
	for _, c := range cases {
		owner := ""
		if c.source == vectorv1.Source_SOURCE_MEMORY {
			owner = "project"
		}
		got, ok := p.Target(c.source, c.old, owner)
		require.True(t, ok, c.name)
		require.Equal(t, c.want, got, c.name)
	}
}

func TestAGroupOfAnObjectThatIsGoneHasNoTarget(t *testing.T) {
	p := project()
	for name, c := range map[string]struct {
		source vectorv1.Source
		old    string
	}{
		"a deleted toolkit's graph":     {vectorv1.Source_SOURCE_INVENTORY, legacyInventoryNamespace(7, 99)},
		"a deleted agent's memory":      {vectorv1.Source_SOURCE_AGENT_MEMORY, legacyAgentMemoryNamespace(7, 99)},
		"a deleted wiki":                {vectorv1.Source_SOURCE_DEEPWIKI, legacyDeepWikiNamespace(7, "gone")},
		"a label the toolkit left":      {vectorv1.Source_SOURCE_MEMORY, legacyMemoryNamespace(12, "old-label")},
		"another project's toolkit":     {vectorv1.Source_SOURCE_INVENTORY, legacyInventoryNamespace(8, 12)},
		"a number written as a project": {vectorv1.Source_SOURCE_MEMORY, legacyMemoryNamespace(99, "default")},
	} {
		_, ok := p.Target(c.source, c.old, "project")
		require.False(t, ok, name)
	}
}

func TestTheOwnerOfAMemoryIsFoundOrTheGroupHasNoTarget(t *testing.T) {
	p := project()
	namespace := legacyMemoryNamespace(12, "default")
	for owner, want := range map[string]string{"project": "", "user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000005": pinnedUser} {
		got, ok := p.Target(vectorv1.Source_SOURCE_MEMORY, namespace, owner)
		require.True(t, ok, owner)
		require.Equal(t, want, got.UserGUID, owner)
		require.Equal(t, pinnedToolkit, got.ToolkitGUID, owner)
	}
	// A person who is gone, no owner at all, and text that nobody wrote: none of
	// them is taken for shared memory.
	for _, owner := range []string{"user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000006", "", "user:", "user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000000", "user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000005", "user:+5", "user:-5", "user:x", "5", "Project", "user:" + pinnedUser} {
		_, ok := p.Target(vectorv1.Source_SOURCE_MEMORY, namespace, owner)
		require.False(t, ok, "%q", owner)
	}
}
