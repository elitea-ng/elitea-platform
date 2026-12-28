package upgradesettings_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgradesettings"
)

func TestAPlatformThatWasNeverUpgradedHasNoProjectNumbers(t *testing.T) {
	for _, withTable := range []bool{false, true} {
		got, err := upgradesettings.LoadProjectNumbers(context.Background(), scratch(t, withTable))
		require.NoError(t, err)
		require.Empty(t, got)
	}
}

func TestProjectNumbersAreReadBackAndASecondSaveReplacesThem(t *testing.T) {
	ctx := context.Background()
	conn := scratch(t, true)
	require.NoError(t, upgradesettings.SaveProjectNumbers(ctx, conn, map[int64]string{1: guid, 7: "0f8a6c1e-3b52-4d7a-9c04-5e1b2a7d8f60"}))
	require.NoError(t, upgradesettings.SaveProjectNumbers(ctx, conn, map[int64]string{7: "0f8a6c1e-3b52-4d7a-9c04-5e1b2a7d8f60"}))
	got, err := upgradesettings.LoadProjectNumbers(ctx, conn)
	require.NoError(t, err)
	require.Equal(t, map[int64]string{7: "0f8a6c1e-3b52-4d7a-9c04-5e1b2a7d8f60"}, got)
	// The map is not a stored setting: Load never meets it.
	settings, err := upgradesettings.Load(ctx, conn)
	require.NoError(t, err)
	require.Empty(t, settings)
}

func TestAStoredEntryThatIsNoNumberAndGUIDIsAnError(t *testing.T) {
	ctx := context.Background()
	conn := scratch(t, true)
	_, err := conn.Exec(ctx, `INSERT INTO centry.platform_config (section, key, value) VALUES ($1, 'projects', '{"x":"y"}'::jsonb)`, upgradesettings.NumbersSection)
	require.NoError(t, err)
	_, err = upgradesettings.LoadProjectNumbers(ctx, conn)
	require.Error(t, err)
}
