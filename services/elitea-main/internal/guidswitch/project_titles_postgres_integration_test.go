package guidswitch_test

import (
	"context"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// The icon and the context text of a project are found by a title that holds the
// project. After the switch the title holds its GUID, and a row that kept the
// number would be a project without an icon and without a context.
func TestTheIconAndContextOfAProjectFollowItsGUID(t *testing.T) {
	pool, _, _, _ := runtimeDatabases(t)
	ctx := context.Background()
	// realRows has put configurations 3 and 5 into project 1 with ids of their own, so these
	// rows take explicit ids above them.
	for _, n := range []int{1, 2} {
		for i, kind := range []string{"icon", "context"} {
			exec(t, pool, `INSERT INTO p_`+strconv.Itoa(n)+`.configuration (id, project_id, label, elitea_title, type, section, data, status_ok)
VALUES (`+strconv.Itoa(100+10*n+i)+`, `+strconv.Itoa(n)+`, 'x', 'project_`+kind+`_`+strconv.Itoa(n)+`', 'project_`+kind+`', 'project_`+kind+`', '{"n": `+strconv.Itoa(n)+`}', true)`)
		}
	}
	// A title that has the shape but names another thing stays as it is.
	exec(t, pool, `INSERT INTO p_1.configuration (id, project_id, label, elitea_title, type, section, data, status_ok) VALUES (200, 1, 'y', 'project_icon_backup', 'project_icon', 'project_icon', '{}', true)`)

	o := runtimeOptions(pool, nil)
	o.Before = nil
	o.After = []guidswitch.Step{guidswitch.ProjectTitlesStep{}}
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, o))

	for _, n := range []int64{1, 2} {
		guid := scalar[string](t, pool, `SELECT guid::text FROM elitea_switch.guid_map WHERE kind = 'project' AND project_id = $1 AND old_id = $1`, n)
		schema, err := tenantschema.GUIDName(guid)
		require.NoError(t, err)
		table := pgx.Identifier{schema, "configuration"}.Sanitize()
		require.Equal(t, 1, scalar[int](t, pool, `SELECT count(*) FROM `+table+` WHERE elitea_title = $1 AND data->>'n' = $2`, "project_icon_"+guid, strconv.Itoa(int(n))), "the icon of project %d", n)
		require.Equal(t, 1, scalar[int](t, pool, `SELECT count(*) FROM `+table+` WHERE elitea_title = $1 AND data->>'n' = $2`, "project_context_"+guid, strconv.Itoa(int(n))), "the context of project %d", n)
		require.Zero(t, scalar[int](t, pool, `SELECT count(*) FROM `+table+` WHERE elitea_title ~ '^project_(icon|context)_[0-9]+$'`), "no title keeps a number")
	}
	guid := scalar[string](t, pool, `SELECT guid::text FROM elitea_switch.guid_map WHERE kind = 'project' AND project_id = 1 AND old_id = 1`)
	schema, err := tenantschema.GUIDName(guid)
	require.NoError(t, err)
	require.Equal(t, 1, scalar[int](t, pool, `SELECT count(*) FROM `+pgx.Identifier{schema, "configuration"}.Sanitize()+` WHERE elitea_title = 'project_icon_backup'`))

	// A second run changes nothing.
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, o))
}
