package dbtest

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
)

// DefaultProject is the one project that a converted database has: the default
// project of the legacy-era schema, with the test GUID of number 1. Its tenant
// schema is migrated and empty.
var DefaultProject = objectids.ProjectIDFromTestNumber(1)

// DefaultUserID is the one user that a converted database has (the dev user,
// with the test GUID of number 1).
var DefaultUserID = objectids.UserIDFromTestNumber(1)

// ServerURLEnv names the PostgreSQL server of the tests.
const ServerURLEnv = "ELITEA_TEST_DATABASE_URL"

// ServerURL is the connection string of the server the tests run against, with
// the test session time zone (internal/testpg), or "" when none is configured.
// ELITEA_TEST_USE_SERVICE_DATABASE_URL=1 takes DATABASE_URL, as the older
// harnesses do.
func ServerURL() string {
	url := testpg.DSN(os.Getenv(ServerURLEnv))
	if url == "" && os.Getenv("ELITEA_TEST_USE_SERVICE_DATABASE_URL") == "1" {
		url = testpg.DSN(os.Getenv("DATABASE_URL"))
	}
	return url
}

// ConvertedSpec is the spec of the converted catalog. A harness that keeps its
// own pools uses it with EnsureTemplate and CreateFromTemplate; a test that
// only needs a database calls New.
func ConvertedSpec() Spec { return Spec{Converted: true} }

// Database is a private converted database: a copy of the converted template
// that the test owns and that is dropped when the test ends.
type Database struct {
	// Pool is the connection pool of the test, as the owner of every object.
	Pool *pgxpool.Pool
	// Name is the name of the database on the server.
	Name string
	// URL is the connection string of this database.
	URL string
}

var (
	convertedMu       sync.Mutex
	convertedTemplate string
)

// New returns a private converted database for the test, or skips the test when
// no server is configured. The template is built once for each fingerprint on
// the server and is kept; a process finds it with one query and copies it, which
// takes a fraction of a second.
func New(t testing.TB) *Database {
	t.Helper()
	server := ServerURL()
	if server == "" {
		t.Skipf("set %s to run the PostgreSQL tests", ServerURLEnv)
	}
	ctx, cancel := context.WithTimeout(context.Background(), convertedBuildDeadline)
	defer cancel()
	adminConfig, err := pgxpool.ParseConfig(server)
	if err != nil {
		t.Fatalf("dbtest: parse %s: %v", ServerURLEnv, err)
	}
	name, drop := privateCopy(ctx, t, adminConfig)
	config := adminConfig.Copy()
	config.ConnConfig.Database = name
	config.MaxConns = 12
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err == nil {
		err = pool.Ping(ctx)
		if err != nil {
			pool.Close()
		}
	}
	if err != nil {
		drop()
		t.Fatalf("dbtest: open %s: %v", name, err)
	}
	t.Cleanup(func() {
		pool.Close()
		drop()
	})
	url, err := databaseDSN(adminConfig.ConnString(), name)
	if err != nil {
		t.Fatalf("dbtest: %v", err)
	}
	return &Database{Pool: pool, Name: name, URL: url}
}

// privateCopy returns the name of a copy that only this test has, and the
// function that drops it. In a package that uses Run the copy was made ahead.
func privateCopy(ctx context.Context, t testing.TB, server *pgxpool.Config) (string, func()) {
	t.Helper()
	if p := activePreparer.Load(); p != nil {
		name, err := p.take(ctx)
		if err != nil {
			t.Fatalf("dbtest: %v", err)
		}
		return name, func() { p.drop(name) }
	}
	config := server.Copy()
	config.MaxConns = 4
	admin, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("dbtest: open the admin pool: %v", err)
	}
	template, err := convertedTemplateName(ctx, admin)
	if err != nil {
		admin.Close()
		t.Fatalf("dbtest: build the converted template: %v", err)
	}
	name := newDatabaseName()
	if err := CreateFromTemplate(ctx, admin, template, name); err != nil {
		admin.Close()
		t.Fatalf("dbtest: %v", err)
	}
	return name, func() {
		dropContext, dropCancel := context.WithTimeout(context.Background(), copyDeadline)
		defer dropCancel()
		if err := dropDatabase(dropContext, admin, name); err != nil {
			t.Errorf("dbtest: %v", err)
		}
		admin.Close()
	}
}

// convertedTemplateName makes sure the converted template exists and caches its
// name for the process.
func convertedTemplateName(ctx context.Context, admin *pgxpool.Pool) (string, error) {
	convertedMu.Lock()
	defer convertedMu.Unlock()
	if convertedTemplate != "" {
		return convertedTemplate, nil
	}
	name, err := EnsureTemplate(ctx, admin, ConvertedSpec())
	if err != nil {
		return "", err
	}
	convertedTemplate = name
	return name, nil
}

// On wraps the pool of a converted database, so that the helpers of Database
// (CreateProject, the Seed functions) work for a harness that keeps only a pool.
func On(pool *pgxpool.Pool) *Database { return &Database{Pool: pool} }

// Schema is the quoted tenant schema of a project, for the text of a statement:
// fmt.Sprintf("INSERT INTO %s.tags ...", db.Schema(project)).
func (d *Database) Schema(project objectids.ProjectID) string {
	quoted, err := tenantschema.Quote(project.String())
	if err != nil {
		// The project is a typed id: only the nil GUID can fail here.
		panic(fmt.Sprintf("dbtest: %v", err))
	}
	return quoted
}

// Exec runs a statement and fails the test on an error.
func (d *Database) Exec(t testing.TB, sql string, args ...any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := d.Pool.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("dbtest: %v\n%s", err, sql)
	}
}
