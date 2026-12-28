package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
)

// The databases of the clean-up are listed by a name prefix in which the
// underscore is a letter, and dropped with their open sessions.
func TestTheCleanUpListsAndDropsDatabasesByNamePrefix(t *testing.T) {
	ctx := context.Background()
	dsn := upgradeTestDSN(t)
	stamp := fmt.Sprintf("%d_%d", os.Getpid(), time.Now().UnixNano())
	base := "elitea_cl_" + stamp
	names := []string{base, base + "_failed_r1", base + "_failed_r2", base + "xfailed_r3", "other_" + base + "_failed_r4"}
	admin, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	defer func() { _ = admin.Close(ctx) }()
	for _, name := range names {
		_, err = admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize())
		require.NoError(t, err)
	}
	t.Cleanup(func() {
		for _, name := range names {
			_, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
		}
	})

	a := &adminDatabases{lookup: lookupOf(map[string]string{envUpgradeAdminURL: dsn})}
	got, err := a.WithPrefix(ctx, base+"_failed_")
	require.NoError(t, err)
	require.Equal(t, []string{base + "_failed_r1", base + "_failed_r2"}, got, "a prefix with an underscore matches the underscore, not any letter")
	got, err = a.WithPrefix(ctx, "100%_never_"+stamp)
	require.NoError(t, err)
	require.Empty(t, got, "a percent sign in a prefix is a letter")

	ok, err := a.Exists(ctx, base)
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = a.Exists(ctx, base+"_nothing")
	require.NoError(t, err)
	require.False(t, ok)

	// A session that is still open does not keep the database.
	cfg, err := pgx.ParseConfig(withDatabase(t, dsn, base+"_failed_r1"))
	require.NoError(t, err)
	open, err := pgx.ConnectConfig(ctx, cfg)
	require.NoError(t, err)
	defer func() { _ = open.Close(ctx) }()
	require.NoError(t, a.Drop(ctx, base+"_failed_r1"))
	ok, err = a.Exists(ctx, base+"_failed_r1")
	require.NoError(t, err)
	require.False(t, ok)
	require.NoError(t, a.Drop(ctx, base+"_failed_r1"), "a database that is gone is not an error")
	ok, err = a.Exists(ctx, base+"xfailed_r3")
	require.NoError(t, err)
	require.True(t, ok, "a neighbour is not touched")
}

func TestTheCleanUpNeedsAnAdminRole(t *testing.T) {
	a := &adminDatabases{lookup: lookupOf(nil)}
	_, err := a.Exists(context.Background(), "x")
	require.ErrorIs(t, err, upgrade.ErrRefused)
	require.NotContains(t, err.Error(), "postgres://")
}

func TestTheProjectGUIDsOfTheStateTableAreTheLiveOnesAndGoneTablesAreSaid(t *testing.T) {
	ctx := context.Background()
	url, name := newUpgradeDatabase(t, `CREATE SCHEMA elitea_storage`)
	live := uuid.NewString()
	cleaner := &objectCleaner{
		lookup:   lookupOf(map[string]string{upgrade.EnvMainDatabaseURL: url}),
		database: name, onClose: func(func()) {},
	}
	// Before the state tables exist, or after they were dropped.
	_, err := cleaner.LiveGUIDs(ctx)
	// The store settings come first in open(); without them the cleaner says so.
	require.Error(t, err)
	require.False(t, strings.Contains(err.Error(), "postgres://"))

	pool, err := openPool(ctx, cleaner.lookup, upgrade.EnvMainDatabaseURL, name)
	require.NoError(t, err)
	defer pool.Close()
	cleaner.pool = pool // the store is not needed to read the table
	_, err = cleaner.LiveGUIDs(ctx)
	require.ErrorIs(t, err, upgrade.ErrStateGone)

	_, err = pool.Exec(ctx, `CREATE TABLE elitea_storage.guid_projects (store text, project_id bigint, guid uuid)`)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO elitea_storage.guid_projects VALUES ('a', 1, $1), ('b', 1, $1)`, live)
	require.NoError(t, err)
	got, err := cleaner.LiveGUIDs(ctx)
	require.NoError(t, err)
	require.Equal(t, map[string]bool{live: true}, got)
}
