package migrate

import (
	"context"
	"fmt"
	"os"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
)

// throwawayDatabase makes a database for one test and returns a pool on it.
func throwawayDatabase(ctx context.Context, t *testing.T, label string) *pgxpool.Pool {
	t.Helper()
	url := testpg.DSN(os.Getenv("ELITEA_TEST_DATABASE_URL"))
	if url == "" {
		t.Skip("set ELITEA_TEST_DATABASE_URL to run the tenant project story")
	}
	adminConfig, err := pgxpool.ParseConfig(url)
	require.NoError(t, err)
	admin, err := pgxpool.NewWithConfig(ctx, adminConfig)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	name := fmt.Sprintf("elitea_tenant_projects_%s_%d_%d", label, os.Getpid(), time.Now().UnixNano())
	_, err = admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize())
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP DATABASE "+pgx.Identifier{name}.Sanitize()+" WITH (FORCE)")
	})
	childConfig := adminConfig.Copy()
	childConfig.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, childConfig)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

// The -all-tenants command lists the projects and applies the tenant history to
// each, on a database with numbers and on one that the switch command
// converted (its project ids are GUIDs and its schemas are named after them).
// The old query read the id as a number and failed on the second form.
func TestTenantProjectsServeANumberAndAGUID(t *testing.T) {
	const guid = "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	const guidSchema = "p_0a1b2c3d4e5f4a6b8c7d9e0f1a2b3c4d"
	files := fstest.MapFS{"tenant/0001_marker.sql": {Data: []byte("CREATE TABLE marker (id int);")}}
	for _, form := range []struct {
		name       string
		idType     string
		id, schema string
	}{
		{"numbers", "bigint", "7", "p_7"},
		{"guids", "uuid", "'" + guid + "'", guidSchema},
	} {
		t.Run(form.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			pool := throwawayDatabase(ctx, t, form.name)
			_, err := pool.Exec(ctx, fmt.Sprintf(`CREATE SCHEMA centry; CREATE SCHEMA elitea_runtime;
CREATE TABLE centry.project (id %s PRIMARY KEY, create_success boolean NOT NULL DEFAULT true);
INSERT INTO centry.project (id) VALUES (%s);
INSERT INTO centry.project (id, create_success) VALUES (%s, false);
CREATE SCHEMA %s;`, form.idType, form.id, otherID(form.idType), pgx.Identifier{form.schema}.Sanitize()))
			require.NoError(t, err)

			keys, err := TenantProjects(ctx, pool)
			require.NoError(t, err)
			want := form.id
			if form.idType == "uuid" {
				want = guid
			}
			require.Equal(t, []string{want}, keys)

			runner := New(pool, files)
			require.NoError(t, runner.ApplyTenantProject(ctx, keys[0]))
			var n int
			require.NoError(t, pool.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s.marker`, pgx.Identifier{form.schema}.Sanitize())).Scan(&n))
			require.Zero(t, n)
			require.NoError(t, runner.CheckHead(ctx, ScopeTenant, keys[0]))

			// A create-successful project without a schema still stops the fleet.
			_, err = pool.Exec(ctx, `DROP SCHEMA `+pgx.Identifier{form.schema}.Sanitize()+` CASCADE`)
			require.NoError(t, err)
			_, err = TenantProjects(ctx, pool)
			require.ErrorContains(t, err, "without tenant schemas")
		})
	}
}

func otherID(idType string) string {
	if idType == "uuid" {
		return "'11111111-2222-4333-8444-555555555555'"
	}
	return "8"
}
