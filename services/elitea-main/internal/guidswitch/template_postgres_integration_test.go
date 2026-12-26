package guidswitch_test

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	bootstrapschema "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// migratedTemplate is one database with every migration and two projects. The
// tests get copies of it: a copy takes a moment and the migrations take seconds,
// and with a run of the migrations per test this package reached the time limit
// of go test.
var migratedTemplate struct {
	sync.Mutex
	name string
}

// migratedDatabase is a new database with every migration and the projects 1
// and 2, before the switch.
func migratedDatabase(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	return createDatabase(t, migratedTemplateName(t))
}

func migratedTemplateName(t *testing.T) string {
	t.Helper()
	dsn := adminURL(t)
	migratedTemplate.Lock()
	defer migratedTemplate.Unlock()
	if migratedTemplate.name != "" {
		return migratedTemplate.name
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	require.NoError(t, err)
	defer admin.Close()
	name := fmt.Sprintf("elitea_gswitch_template_%d_%d", os.Getpid(), time.Now().UnixNano())
	_, err = admin.Exec(ctx, "CREATE DATABASE "+name)
	require.NoError(t, err)
	ready := false
	defer func() {
		if !ready {
			_, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		}
	}()
	migrateTemplate(t, dsn, name)
	// PostgreSQL copies only a database that nobody is connected to.
	_, err = admin.Exec(ctx, "ALTER DATABASE "+name+" ALLOW_CONNECTIONS false")
	require.NoError(t, err)
	ready = true
	migratedTemplate.name = name
	return name
}

func migrateTemplate(t *testing.T, dsn, name string) {
	t.Helper()
	ctx := context.Background()
	config, err := pgxpool.ParseConfig(dsn)
	require.NoError(t, err)
	config.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, config)
	require.NoError(t, err)
	defer pool.Close()
	exec(t, pool, bootstrapschema.Initial)
	runner := migrate.New(pool, platformmigrations.Files)
	require.NoError(t, runner.ApplyShared(ctx))
	exec(t, pool, `INSERT INTO centry.project (id, name, owner_id, create_success) VALUES (2, 'two', 1, true)`)
	exec(t, pool, `SELECT create_tenant_schema('p_2')`)
	for _, id := range []int64{1, 2} {
		require.NoError(t, runner.ApplyTenantProject(ctx, strconv.FormatInt(id, 10)))
	}
}

func TestMain(m *testing.M) {
	code := m.Run()
	dropMigratedTemplate()
	os.Exit(code)
}

func dropMigratedTemplate() {
	if migratedTemplate.name == "" {
		return
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, testpg.DSN(os.Getenv("ELITEA_TEST_DATABASE_URL")))
	if err != nil {
		return
	}
	defer admin.Close()
	_, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+migratedTemplate.name+" WITH (FORCE)")
}
