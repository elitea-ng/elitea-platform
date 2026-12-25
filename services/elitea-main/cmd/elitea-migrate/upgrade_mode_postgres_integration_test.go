package main

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade/upgradetest"
)

func upgradeTestDSN(t *testing.T) string {
	t.Helper()
	dsn := testpg.DSN(os.Getenv("ELITEA_TEST_DATABASE_URL"))
	if dsn == "" {
		t.Skip("set ELITEA_TEST_DATABASE_URL to run the upgrade tests")
	}
	return dsn
}

// newUpgradeDatabase makes a database, and returns its URL and its name.
func newUpgradeDatabase(t *testing.T, seed ...string) (string, string) {
	t.Helper()
	dsn := upgradeTestDSN(t)
	ctx := context.Background()
	name := fmt.Sprintf("elitea_upg_%d_%d", os.Getpid(), time.Now().UnixNano())
	admin, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	defer func() { _ = admin.Close(ctx) }()
	_, err = admin.Exec(ctx, "CREATE DATABASE "+name)
	require.NoError(t, err)
	t.Cleanup(func() {
		c, err := pgx.Connect(ctx, dsn)
		if err == nil {
			_, _ = c.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
			_ = c.Close(ctx)
		}
	})
	cfg, err := pgx.ParseConfig(dsn)
	require.NoError(t, err)
	cfg.Database = name
	conn, err := pgx.ConnectConfig(ctx, cfg)
	require.NoError(t, err)
	defer func() { _ = conn.Close(ctx) }()
	for _, stmt := range seed {
		_, err = conn.Exec(ctx, stmt)
		require.NoError(t, err, stmt)
	}
	return withDatabase(t, dsn, name), name
}

func withDatabase(t *testing.T, dsn, name string) string {
	t.Helper()
	cfg, err := pgx.ParseConfig(dsn)
	require.NoError(t, err)
	// The password travels too: a server that asks for one (CI's) refuses the URL otherwise.
	user := url.UserPassword(cfg.User, cfg.Password)
	if cfg.Password == "" {
		user = url.User(cfg.User)
	}
	return fmt.Sprintf("postgres://%s@%s:%d/%s?sslmode=disable", user.String(), cfg.Host, cfg.Port, name)
}

func TestModeIsReadFromTheDatabase(t *testing.T) {
	ctx := context.Background()
	detect := func(url string) upgrade.Mode {
		mode, err := pgMode{dsn: url}.Detect(ctx)
		require.NoError(t, err)
		return mode
	}
	empty, _ := newUpgradeDatabase(t)
	require.Equal(t, upgrade.ModeFresh, detect(empty), "no history and no legacy-era schema")

	bootstrap, _ := newUpgradeDatabase(t, `CREATE SCHEMA centry; CREATE TABLE centry.project (id bigserial PRIMARY KEY)`)
	require.Equal(t, upgrade.ModeFresh, detect(bootstrap), "the compose bootstrap makes an empty centry.project before the first migration")

	// What db-init leaves: the base schema's seed, one project, and no history.
	seeded, _ := newUpgradeDatabase(t, `CREATE SCHEMA centry; CREATE TABLE centry.project (id bigserial PRIMARY KEY, name text)`,
		`INSERT INTO centry.project (id, name) VALUES (1, 'Default Project')`)
	require.Equal(t, upgrade.ModeFresh, detect(seeded), "the project of the base schema is no data")
	seededEmptyLedger, _ := newUpgradeDatabase(t, `CREATE SCHEMA centry; CREATE TABLE centry.project (id bigserial PRIMARY KEY, name text)`,
		`INSERT INTO centry.project (id, name) VALUES (1, 'Default Project')`,
		`CREATE SCHEMA elitea_runtime; CREATE TABLE elitea_runtime.schema_migrations (version bigint)`)
	require.Equal(t, upgrade.ModeFresh, detect(seededEmptyLedger), "a first start that was interrupted before its first migration")

	for _, data := range [][]string{
		{`INSERT INTO centry.project DEFAULT VALUES`},
		{`INSERT INTO centry.project (id, name) VALUES (1, 'Default Project'), (2, 'Mine')`},
		{`INSERT INTO centry.project (id, name) VALUES (1, 'Renamed')`},
	} {
		real, _ := newUpgradeDatabase(t, append([]string{`CREATE SCHEMA centry; CREATE TABLE centry.project (id bigserial PRIMARY KEY, name text)`}, data...)...)
		_, err := pgMode{dsn: real}.Detect(ctx)
		require.ErrorIs(t, err, upgrade.ErrRefused, "data with no history is refused, not converted without a copy: %v", data)
	}

	withLedger, _ := newUpgradeDatabase(t,
		`CREATE SCHEMA elitea_runtime; CREATE TABLE elitea_runtime.schema_migrations (version bigint)`,
		`INSERT INTO elitea_runtime.schema_migrations VALUES (1)`)
	require.Equal(t, upgrade.ModeLegacy, detect(withLedger))

	emptyLedger, _ := newUpgradeDatabase(t, `CREATE SCHEMA elitea_runtime; CREATE TABLE elitea_runtime.schema_migrations (version bigint)`)
	require.Equal(t, upgrade.ModeFresh, detect(emptyLedger), "a ledger with no row is no history")

	converted, _ := newUpgradeDatabase(t,
		`CREATE SCHEMA centry; CREATE TABLE centry.project (id bigserial PRIMARY KEY)`,
		`CREATE SCHEMA elitea_switch; CREATE TABLE elitea_switch.progress (step text, unit text, finished_at timestamptz DEFAULT now(), detail jsonb DEFAULT '{}')`,
		`INSERT INTO elitea_switch.progress (step, unit) VALUES ('cleanup', 'helpers')`)
	require.Equal(t, upgrade.ModeConverted, detect(converted), "the finished marker of the switch")

	started, _ := newUpgradeDatabase(t,
		`CREATE SCHEMA centry; CREATE TABLE centry.project (id bigserial PRIMARY KEY)`,
		`INSERT INTO centry.project DEFAULT VALUES`,
		`CREATE SCHEMA elitea_switch; CREATE TABLE elitea_switch.progress (step text, unit text, finished_at timestamptz DEFAULT now(), detail jsonb DEFAULT '{}')`,
		`INSERT INTO elitea_switch.progress (step, unit) VALUES ('convert', 'p_1')`)
	require.Equal(t, upgrade.ModeLegacy, detect(started), "a switch that started and did not finish is not converted")

	guarded, guardedName := newUpgradeDatabase(t)
	admin, err := pgx.Connect(ctx, upgradeTestDSN(t))
	require.NoError(t, err)
	_, err = admin.Exec(ctx, "ALTER DATABASE "+guardedName+" WITH ALLOW_CONNECTIONS false")
	require.NoError(t, err)
	require.NoError(t, admin.Close(ctx))
	require.Equal(t, upgrade.ModeMissing, detect(guarded), "a window that was killed leaves the original refusing connections; only the run record explains it")

	missing := withDatabase(t, upgradeTestDSN(t), "elitea_upg_does_not_exist")
	require.Equal(t, upgrade.ModeMissing, detect(missing), "the middle of a swap")
}

// The command on a real PostgreSQL: the real mode detection, the real state
// store with the admin DSN from the environment, and fakes for the parts that
// other work packages write.
func TestUpgradeCommandOnAPostgresqlStateStore(t *testing.T) {
	adminDSN := upgradeTestDSN(t)
	// An old database has a project and a migration history (the ledger of an earlier release).
	mainURL, mainName := newUpgradeDatabase(t, `CREATE SCHEMA centry; CREATE TABLE centry.project (id bigserial PRIMARY KEY)`,
		`INSERT INTO centry.project DEFAULT VALUES`,
		`CREATE SCHEMA elitea_runtime; CREATE TABLE elitea_runtime.schema_migrations (version bigint)`,
		`INSERT INTO elitea_runtime.schema_migrations VALUES (1)`)
	agentURL, agentName := newUpgradeDatabase(t)
	ctx := context.Background()
	t.Cleanup(func() {
		c, err := pgx.Connect(ctx, adminDSN)
		if err == nil {
			_, _ = c.Exec(ctx, "DROP DATABASE IF EXISTS "+upgrade.StateDatabaseFor([]upgrade.Database{{Role: upgrade.RoleMain, Name: mainName}})+" WITH (FORCE)")
			_ = c.Close(ctx)
		}
	})

	w := upgradetest.NewWorld()
	w.Names = map[string]bool{mainName: true, agentName: true}
	w.Allow = map[string]bool{mainName: true, agentName: true}
	saved, savedStore := factories, newUpgradeStore
	t.Cleanup(func() { factories, newUpgradeStore = saved, savedStore })
	withFakes(t, w, nil)
	newUpgradeStore = savedStore // the real store
	factories.Mode = saved.Mode  // the real mode detection
	env := map[string]string{
		"DATABASE_URL": mainURL, "AGENTSTATE_DATABASE_URL": agentURL,
		envUpgradeAdminURL: adminDSN,
	}
	err := runUpgradeWith(ctx, "upgrade", quiet, discard{}, lookupOf(env))
	require.NoError(t, err)
	require.True(t, w.Called("DB.Swap"))
	require.Equal(t, 1, w.Count("Fence.Stop:2"))

	// The record is in the state database, and a second call finds nothing to open
	// before the pre step ... it is finished, so open runs.
	err = runUpgradeWith(ctx, "open", quiet, discard{}, lookupOf(env))
	require.NoError(t, err)
	require.True(t, w.Called("Opener.Open"))

	// No admin DSN: a converted deployment needs none, and an unconverted one is refused.
	delete(env, envUpgradeAdminURL)
	err = runUpgradeWith(ctx, "upgrade", quiet, discard{}, lookupOf(env))
	require.Equal(t, upgrade.ExitRefused, upgrade.ExitCode(err), "%v", err)
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }
