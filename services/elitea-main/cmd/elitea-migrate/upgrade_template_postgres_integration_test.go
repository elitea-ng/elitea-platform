package main

// What this file exists to catch.
//
// The databases of the PostgreSQL tests are copies of a template that the
// dbtest package builds with the fresh install of the upgrade program on an
// empty database (dbtest/templateconv). An empty database hides every step that
// only acts on rows: closing the signal chains, the legal holds, the keys that
// keep numbers, the columns that are converted only when they hold data. The
// template is a second source of truth; this test compares it with the real
// upgrade of a database that the legacy runtime left, with rows in it.
//
// The real upgrade is the converter of this command (Migrate, Prepare, Convert).
// Both sides are read with the same catalog probes (dbtest.SchemaProbes). Rows
// and the current value of a sequence are left out of the comparison: the one
// side has rows and the other has none.

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	bootstrapschema "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
)

// filledLegacyRows are rows of the old form, written after the migrations of
// the release and before the conversion: one project (its number is 1), an
// agent with versions, a toolkit, a skill, a chat, a head and a row of the
// signal ledger, a run with a step, and a hold on an agent. Every table here is
// one that a step of the conversion treats on its own.
const filledLegacyRows = `
INSERT INTO p_1.applications (name, owner_id) VALUES ('a1', 1), ('a2', 1);
INSERT INTO p_1.application_versions (application_id, name, author_id) VALUES (1, 'v1', '00000000-0000-0000-0000-000000000001'), (2, 'v2', '00000000-0000-0000-0000-000000000001');
INSERT INTO p_1.elitea_tools (name, type, owner_id, author_id) VALUES ('t1', 'x', 1, '00000000-0000-0000-0000-000000000001');
INSERT INTO p_1.chat_conversations (name, author_id) VALUES ('c1', '00000000-0000-0000-0000-000000000001');
INSERT INTO p_1.skills (name, description, owner_id, author_id) VALUES ('s1', 'd', 1, '00000000-0000-0000-0000-000000000001');
INSERT INTO elitea_runtime.security_signal_heads (partition) VALUES ('1');
INSERT INTO elitea_runtime.security_signals (partition, epoch, partition_seq, event_id, project_id, signal_type, category, severity, occurred_at, canonical, prev_hash, hash)
VALUES ('1', 1, 1, gen_random_uuid(), 1, 'access.authz_denied', 'access', 'low', now(), '\x7b7d',
        decode(repeat('00', 32), 'hex'), decode(repeat('22', 32), 'hex'));
UPDATE elitea_runtime.security_signal_heads SET last_seq = 1, last_hash = decode(repeat('22', 32), 'hex') WHERE partition = '1';
INSERT INTO elitea_runtime.run_step_heads (run_id, project_id, application_id, actor_user_id) VALUES ('run-1', 1, 1, '00000000-0000-0000-0000-000000000001');
INSERT INTO elitea_runtime.run_steps (run_id, seq, step_id, generation, project_id, application_id, kind, actor, started_at, ended_at, prev_hash, hash)
VALUES ('run-1', 1, gen_random_uuid(), 1, 1, 1, 'output', 'user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000001', now(), now(), decode(repeat('00', 32), 'hex'), decode(repeat('11', 32), 'hex'));
INSERT INTO elitea_runtime.legal_holds (scope, project_id, agent_id, reason, created_by) VALUES ('agent', 1, 1, 'hold', '00000000-0000-0000-0000-000000000001');
`

func TestTheUpgradeOfAFilledLegacyDatabaseGivesTheCatalogOfTheTemplate(t *testing.T) {
	adminDSN := upgradeTestDSN(t)
	f := newConvertFixture(t)
	ctx := context.Background()

	// The legacy-era schema first, then the migrations of this release, then
	// rows of the old form. The shape the legacy runtime built (legacyshape) is
	// not used: it lacks tables and columns on purpose and keeps another column
	// order, so its catalog can never equal the template's; the upgrade of that
	// shape is proven by its own tests (the repair migrations and the comparison
	// of the converter).
	pool := f.copyPool()
	_, err := pool.Exec(ctx, bootstrapschema.Initial)
	require.NoError(t, err)
	require.NoError(t, f.c.Migrate(ctx, f.env, upgrade.OnCopy))
	_, err = pool.Exec(ctx, filledLegacyRows)
	require.NoError(t, err, "the rows of the old form")
	// The template names its one project by the GUID of test number 1, and so
	// do the schema and the objects that carry it. The real upgrade makes a GUID
	// of its own; the project takes the same one here, so the names match.
	_, err = pool.Exec(ctx, `UPDATE centry.project SET uuid = $1 WHERE id = 1`, objectids.ProjectIDFromTestNumber(1))
	require.NoError(t, err)

	require.NoError(t, f.c.Prepare(ctx, f.env, upgrade.OnCopy))
	require.NoError(t, f.c.Convert(ctx, f.env, upgrade.OnCopy))
	require.NoError(t, f.c.Verify(ctx, f.env))

	// The conversion did act on the rows: this comparison is worth nothing if a
	// step skipped them.
	var closed, steps, holds, version string
	require.NoError(t, pool.QueryRow(ctx, `SELECT coalesce(closed_to, 'open') FROM elitea_runtime.security_signal_heads WHERE partition = '1'`).Scan(&closed))
	require.Equal(t, objectids.ProjectIDFromTestNumber(1).String(), closed, "the signal chain of the project is closed to its GUID")
	require.NoError(t, pool.QueryRow(ctx, `SELECT data_type FROM information_schema.columns WHERE table_schema = 'p_00000000000000000000000000000001' AND table_name = 'applications' AND column_name = 'id'`).Scan(&version))
	require.Equal(t, "uuid", version)
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*)::text FROM elitea_runtime.run_steps`).Scan(&steps))
	require.Equal(t, "1", steps)
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(project_guid)::text FROM elitea_runtime.legal_holds`).Scan(&holds))
	require.Equal(t, "1", holds, "the hold names the GUID of its project")

	// The template: a copy of what the helper builds on an empty database, with
	// the same options as this database (no probe of the session clock).
	spec := dbtest.ConvertedSpec()
	spec.WithoutNaiveClockProbe = true
	admin, err := pgxpool.New(ctx, adminDSN)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	buildCtx, cancel := dbtest.BuildContext(ctx)
	defer cancel()
	template, err := dbtest.EnsureTemplate(buildCtx, admin, spec)
	require.NoError(t, err)
	name := fmt.Sprintf("elitea_upg_tmpl_%d_%d", os.Getpid(), time.Now().UnixNano())
	require.NoError(t, dbtest.CreateFromTemplate(ctx, admin, template, name))
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), `DROP DATABASE IF EXISTS `+pgx.Identifier{name}.Sanitize()+` WITH (FORCE)`)
	})
	cfg, err := pgxpool.ParseConfig(adminDSN)
	require.NoError(t, err)
	cfg.ConnConfig.Database = name
	copied, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(copied.Close)

	upgraded := dbtest.WithoutRowState(dbtest.ReadSchemaSnapshot(t, pool))
	fresh := dbtest.WithoutRowState(dbtest.ReadSchemaSnapshot(t, copied))
	for _, probe := range dbtest.SchemaProbes {
		if probe.Name == "row counts" {
			continue
		}
		if probe.MustFind {
			require.NotEmpty(t, upgraded[probe.Name], "probe %q read nothing from the upgraded database", probe.Name)
		}
		if difference := dbtest.FirstDifference(upgraded[probe.Name], fresh[probe.Name]); difference != "" {
			t.Errorf("probe %q: the upgrade of a filled legacy database differs from the template:\n%s", probe.Name, difference)
		}
	}
}
