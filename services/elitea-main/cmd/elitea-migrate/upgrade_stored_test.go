package main

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTheObjectStoreIsOnUnlessTheArtifactsAreSwitchedOff(t *testing.T) {
	require.False(t, artifactsEnabled(lookupOf(map[string]string{"ELITEA_ARTIFACTS_ENABLED": "false"})))
	require.True(t, artifactsEnabled(lookupOf(nil)), "the object store is on unless it is switched off")
	require.True(t, artifactsEnabled(lookupOf(map[string]string{"ELITEA_ARTIFACTS_ENABLED": "true"})))
}
