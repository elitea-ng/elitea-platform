package main

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
)

// newDbInitDatabase makes a database that the service db-init of the compose stack (and the
// native stack's copy of it) has prepared: the file of the database roles
// (deploy/runtime/database-app-role.sql, which names the database `elitea`; the test database has
// another name) and, unless baseSchema is false, the base schema, 001_initial.sql, whose seed is
// one project, "Default Project". Such a database has no migration history. The native
// end-to-end stack applies the roles only (baseSchema false). More statements follow.
func newDbInitDatabase(t *testing.T, baseSchema bool, more ...string) (string, string) {
	t.Helper()
	roles, err := os.ReadFile("../../../../deploy/runtime/database-app-role.sql")
	require.NoError(t, err)
	url, db := newUpgradeDatabase(t)
	statements := []string{strings.ReplaceAll(string(roles), "DATABASE elitea ", "DATABASE "+db+" ")}
	if baseSchema {
		statements = append(statements, migrations.Initial)
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	require.NoError(t, err)
	defer func() { _ = conn.Close(ctx) }()
	for _, stmt := range append(statements, more...) {
		_, err = conn.Exec(ctx, stmt)
		require.NoError(t, err)
	}
	t.Cleanup(func() {
		admin, err := pgx.Connect(ctx, withDatabase(t, upgradeTestDSN(t), "postgres"))
		if err == nil {
			_, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+upgrade.StateDatabase+"_"+db+" WITH (FORCE)")
			_ = admin.Close(ctx)
		}
	})
	return url, db
}

func upgradeLookup(t *testing.T, databaseURL string) func(string) (string, bool) {
	t.Helper()
	return lookupOf(map[string]string{
		"DATABASE_URL":                      databaseURL,
		"ELITEA_APP_ROLE":                   "elitea_app",
		"ELITEA_UPGRADE_ADMIN_DATABASE_URL": withDatabase(t, upgradeTestDSN(t), "postgres"),
	})
}

func mustPool(t *testing.T, url string) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), url)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

// The browser-test stack and every new compose installation start like this. The command took
// such a database for an old one ("legacy") and stopped in its survey, which needs a migration
// history, when db-init had applied the base schema.
func TestUpgradeConvertsADatabaseThatDbInitPreparedInPlace(t *testing.T) {
	ctx := context.Background()
	for name, prepare := range map[string]func() (string, string){
		"db-init: the roles and the base schema":      func() (string, string) { return newDbInitDatabase(t, true) },
		"the native end-to-end stack: the roles only": func() (string, string) { return newDbInitDatabase(t, false) },
		"a first start that stopped after it made the history table": func() (string, string) {
			return newDbInitDatabase(t, true, `CREATE SCHEMA IF NOT EXISTS elitea_runtime`, `CREATE TABLE elitea_runtime.schema_migrations (target_kind TEXT NOT NULL, target_id TEXT NOT NULL, version BIGINT NOT NULL, name TEXT NOT NULL, checksum BYTEA NOT NULL,
				applied_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(), PRIMARY KEY (target_kind, target_id, version))`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			url, _ := prepare()
			lookup := upgradeLookup(t, url)
			require.NoError(t, runUpgradeWith(ctx, "upgrade", quiet, io.Discard, lookup))

			pool := mustPool(t, url)
			finished, err := guidswitch.Finished(ctx, pool)
			require.NoError(t, err)
			require.True(t, finished, "the database is converted in place")
			var guid, projectName string
			require.NoError(t, pool.QueryRow(ctx, `SELECT id::text, name FROM centry.project`).Scan(&guid, &projectName))
			require.Equal(t, "Default Project", projectName)
			var mapped string
			require.NoError(t, pool.QueryRow(ctx, `SELECT guid::text FROM elitea_audit.guid_number_map WHERE kind = 'project' AND old_number = 1`).Scan(&mapped))
			require.Equal(t, guid, mapped, "the mapping names the first project: this is where the seeds read it")
			var schemas int
			require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM pg_namespace WHERE nspname = 'p_' || replace($1::text, '-', '')`, guid).Scan(&schemas))
			require.Equal(t, 1, schemas)

			// The second run finds a converted database and runs the ordinary migrations.
			require.NoError(t, runUpgradeWith(ctx, "upgrade", quiet, io.Discard, lookup))
			var projects int
			require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM centry.project`).Scan(&projects))
			require.Equal(t, 1, projects)
		})
	}
}

// The setting of the public project names the first project. A seed that creates a project of that
// GUID itself must not hand this setting to the migration of its own stack (e2e-stack.sh clears it).
func TestTheFirstProjectTakesTheGUIDOfThePublicProjectSetting(t *testing.T) {
	ctx := context.Background()
	url, _ := newDbInitDatabase(t, true)
	const public = "00000000-0000-4000-8000-000000000099"
	lookup := upgradeLookup(t, url)
	with := func(k string) (string, bool) {
		if k == "ELITEA_AI_PROJECT_ID" {
			return public, true
		}
		return lookup(k)
	}
	require.NoError(t, runUpgradeWith(ctx, "upgrade", quiet, io.Discard, with))
	var mapped string
	require.NoError(t, mustPool(t, url).QueryRow(ctx, `SELECT guid::text FROM elitea_audit.guid_number_map WHERE kind = 'project' AND old_number = 1`).Scan(&mapped))
	require.Equal(t, public, mapped)
}

// A database with data and no history is no database that any release made: no conversion without a copy.
func TestUpgradeRefusesDataThatHasNoHistory(t *testing.T) {
	url, _ := newDbInitDatabase(t, true, `INSERT INTO centry.project (id, name, owner_id, create_success) VALUES (2, 'Mine', '00000000-0000-0000-0000-000000000001', true)`)
	err := runUpgradeWith(context.Background(), "upgrade", quiet, io.Discard, upgradeLookup(t, url))
	require.ErrorIs(t, err, upgrade.ErrRefused)
	require.ErrorContains(t, err, "no migration history")
}
