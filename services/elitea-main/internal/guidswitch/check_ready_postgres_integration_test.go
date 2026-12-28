package guidswitch_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
)

// The check reports, without failing, that the guard trigger of the releases is
// off (a run lifts it and puts it back).
func TestReleaseGuardOffReadsTheTrigger(t *testing.T) {
	pool, _ := newEmptyDatabase(t)
	ctx := context.Background()
	off, err := guidswitch.ReleaseGuardOff(ctx, pool)
	require.NoError(t, err)
	require.False(t, off, "no table, no guard to be off")

	exec(t, pool, `CREATE SCHEMA elitea_lifecycle;
CREATE TABLE elitea_lifecycle.application_releases (id int);
CREATE FUNCTION elitea_lifecycle.refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END $$;
CREATE TRIGGER application_releases_immutable BEFORE UPDATE ON elitea_lifecycle.application_releases FOR EACH ROW EXECUTE FUNCTION elitea_lifecycle.refuse();`)
	off, err = guidswitch.ReleaseGuardOff(ctx, pool)
	require.NoError(t, err)
	require.False(t, off)

	exec(t, pool, `ALTER TABLE elitea_lifecycle.application_releases DISABLE TRIGGER application_releases_immutable`)
	off, err = guidswitch.ReleaseGuardOff(ctx, pool)
	require.NoError(t, err)
	require.True(t, off)
}
