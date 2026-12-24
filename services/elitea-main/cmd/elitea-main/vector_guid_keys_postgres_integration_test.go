package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

func TestVectorGUIDKeysCommandExitsZeroWhenCompleteAndThreeWhenNot(t *testing.T) {
	databaseURL := testpg.DSN(os.Getenv("ELITEA_TEST_DATABASE_URL"))
	if databaseURL == "" {
		t.Skip("set ELITEA_TEST_DATABASE_URL to run the vector GUID command test")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, databaseURL)
	require.NoError(t, err)
	defer admin.Close()
	name := fmt.Sprintf("elitea_vectorguidcmd_%d_%d", os.Getpid(), time.Now().UnixNano())
	_, err = admin.Exec(ctx, "CREATE DATABASE "+name)
	require.NoError(t, err)
	defer func() { _, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)") }()
	config, err := pgxpool.ParseConfig(databaseURL)
	require.NoError(t, err)
	config.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, config)
	require.NoError(t, err)
	defer pool.Close()
	migration, err := platformmigrations.Files.ReadFile("shared/0416_vector_guid_keys.sql")
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `CREATE SCHEMA centry; CREATE SCHEMA elitea_runtime;
CREATE TABLE centry.project (id serial PRIMARY KEY, uuid uuid NOT NULL UNIQUE DEFAULT gen_random_uuid());
INSERT INTO centry.project (id) VALUES (7);`+string(migration))
	require.NoError(t, err)
	parsed, err := url.Parse(databaseURL)
	require.NoError(t, err)
	parsed.Path = "/" + name
	dsn := parsed.String()
	lookup := func(key string) (string, bool) {
		if key == "DATABASE_URL" {
			return dsn, true
		}
		return "", false
	}
	run := func(args ...string) (int, map[string]any) {
		var stdout, stderr bytes.Buffer
		code := runVectorGUIDKeys(ctx, args, lookup, &stdout, &stderr)
		status := map[string]any{}
		if stdout.Len() > 0 {
			require.NoError(t, json.Unmarshal(stdout.Bytes(), &status), stderr.String())
		}
		return code, status
	}

	// Nothing has run: not complete.
	code, status := run()
	require.Equal(t, vectorGUIDKeysExitNotEqual, code)
	require.Equal(t, false, status["equal"])
	require.EqualValues(t, 1, status["projects"])

	// A pass that checked every project and ended: complete.
	_, err = pool.Exec(ctx, `
INSERT INTO elitea_runtime.vector_guid_projects (project_id, guid, verified_started_at) SELECT id, uuid, clock_timestamp() FROM centry.project;
INSERT INTO elitea_runtime.vector_guid_pass (singleton, started_at, finished_at) VALUES (true, clock_timestamp(), clock_timestamp())`)
	require.NoError(t, err)
	code, status = run()
	require.Equal(t, vectorGUIDKeysExitEqual, code)
	require.Equal(t, true, status["equal"])
	require.EqualValues(t, 1, status["equal_projects"])

	// Plain 0 does not cover a server of the previous release that wrote after
	// the comparison: --since does. A moment before the comparison is covered, a
	// moment after it is not.
	code, status = run("--since", time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))
	require.Equal(t, vectorGUIDKeysExitEqual, code)
	require.Equal(t, true, status["equal_since"])
	code, status = run("--since", time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	require.Equal(t, vectorGUIDKeysExitNotEqual, code)
	require.Equal(t, false, status["equal_since"])
	require.Contains(t, status["proves"], "--run --since")
	code, _ = run("--since", "yesterday")
	require.Equal(t, vectorGUIDKeysExitUsage, code)

	// A project with an error is not complete.
	_, err = pool.Exec(ctx, `UPDATE elitea_runtime.vector_guid_projects SET last_error = 'the vector store is unavailable'`)
	require.NoError(t, err)
	code, status = run()
	require.Equal(t, vectorGUIDKeysExitNotEqual, code)
	require.Len(t, status["errors"], 1)

	// --run without the vector client settings is refused before it writes.
	code, _ = run("--run")
	require.Equal(t, vectorGUIDKeysExitFailure, code)
	code, _ = run("--bogus")
	require.Equal(t, vectorGUIDKeysExitUsage, code)
}
