package main

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// `elitea-main storage-guid-copies` on a database after the switch to GUIDs
// (issue 4765): --run is refused with a message, and the status is printed
// without comparing the project's uuid to the numbers of the state tables.
func TestStorageGUIDCopiesOnAConvertedDatabase(t *testing.T) {
	root := testpg.DSN(os.Getenv("ELITEA_TEST_DATABASE_URL"))
	if root == "" {
		t.Skip("set ELITEA_TEST_DATABASE_URL to run the PostgreSQL integration test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	admin, err := pgx.Connect(ctx, root)
	require.NoError(t, err)
	defer func() { _ = admin.Close(context.Background()) }()
	name := fmt.Sprintf("elitea_guidcopies_cli_%d_%d", os.Getpid(), time.Now().UnixNano())
	_, err = admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize())
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
	})
	u, err := url.Parse(root)
	require.NoError(t, err)
	u.Path = "/" + name
	conn, err := pgx.Connect(ctx, u.String())
	require.NoError(t, err)
	defer func() { _ = conn.Close(context.Background()) }()
	migration, err := platformmigrations.Files.ReadFile("shared/0408_storage_guid_copies.sql")
	require.NoError(t, err)
	_, err = conn.Exec(ctx, `CREATE SCHEMA centry; CREATE SCHEMA elitea_storage;
CREATE TABLE centry.project (id uuid PRIMARY KEY);
INSERT INTO centry.project VALUES ('31c3ce65-0000-4000-8000-000000000001');`+string(migration))
	require.NoError(t, err)
	_, err = conn.Exec(ctx, `INSERT INTO elitea_storage.guid_projects (store, project_id, guid) VALUES ('s3:b/', 1, '31c3ce65-0000-4000-8000-000000000001')`)
	require.NoError(t, err)

	env := map[string]string{"DATABASE_URL": u.String(), "STORAGE_GUID_COPIES": "copy"}
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }

	var out, errOut bytes.Buffer
	code := runStorageGUIDCopies(ctx, []string{"--run"}, lookup, &out, &errOut)
	require.Equal(t, storageGUIDCopiesExitUsage, code)
	require.Contains(t, errOut.String(), "switched to GUIDs")
	require.Empty(t, out.String())

	out.Reset()
	errOut.Reset()
	code = runStorageGUIDCopies(ctx, nil, lookup, &out, &errOut)
	require.Equal(t, storageGUIDCopiesExitEqual, code, errOut.String())
	require.True(t, strings.Contains(out.String(), `"converted": true`), out.String())
}
