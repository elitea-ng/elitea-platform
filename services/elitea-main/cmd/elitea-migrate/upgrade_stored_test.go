package main

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage/guidnames"
)

func TestADeploymentWithoutAnObjectStoreHasNothingToCopyAndSaysSo(t *testing.T) {
	require.False(t, artifactsEnabled(lookupOf(map[string]string{"ELITEA_ARTIFACTS_ENABLED": "false"})))
	require.True(t, artifactsEnabled(lookupOf(nil)), "the object store is on unless it is switched off")
	require.True(t, artifactsEnabled(lookupOf(map[string]string{"ELITEA_ARTIFACTS_ENABLED": "true"})))

	o := objectsPass{} // no pool, no set: the pass must not touch either
	require.NoError(t, o.Pass(context.Background(), guidnames.PassOptions{}))
	st, err := o.Status(context.Background())
	require.NoError(t, err)
	require.True(t, st.EqualSince(time.Now().Add(-time.Minute)), "the proof holds for a close time that is already past")
	require.False(t, st.EqualSince(time.Now().Add(time.Hour)), "and not for a time that has not come")
}
