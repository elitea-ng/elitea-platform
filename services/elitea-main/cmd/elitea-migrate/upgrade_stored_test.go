package main

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
)

func TestTheObjectStoreIsOnUnlessTheArtifactsAreSwitchedOff(t *testing.T) {
	require.False(t, artifactsEnabled(lookupOf(map[string]string{"ELITEA_ARTIFACTS_ENABLED": "false"})))
	require.True(t, artifactsEnabled(lookupOf(nil)), "the object store is on unless it is switched off")
	require.True(t, artifactsEnabled(lookupOf(map[string]string{"ELITEA_ARTIFACTS_ENABLED": "true"})))
}

func TestTheVectorPassReadsTheWikisFromTheCopyOfADeepWikiDatabase(t *testing.T) {
	shared := upgrade.Run{Databases: []upgrade.Database{{Role: upgrade.RoleMain, Name: "app"}}}
	require.Empty(t, deepWikiDatabase(shared, upgrade.OnCopy), "a DeepWiki that shares the main database has none of its own")

	apart := upgrade.Run{Databases: []upgrade.Database{{Role: upgrade.RoleMain, Name: "app"}, {Role: upgrade.RoleDeepWiki, Name: "wiki"}}}
	require.Equal(t, "wiki"+upgrade.CopySuffix, deepWikiDatabase(apart, upgrade.OnCopy), "the pass works on the copy: nothing is converted yet")
	require.Equal(t, "wiki", deepWikiDatabase(apart, upgrade.InPlace))
}
