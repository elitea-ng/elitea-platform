package eliteacore_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/publicproject"
)

// projectOf is the project the tests call number n: the test GUID of that
// number. Project 1 is dbtest.DefaultProject, the public project of these tests.
func projectOf(n int) objectids.ProjectID { return objectids.ProjectIDFromTestNumber(uint64(n)) }

// schemaOf is the tenant schema of project number n, in the form the converted
// catalog uses (p_ and the 32 hexadecimal digits).
func schemaOf(n int) string {
	return "p_" + strings.ReplaceAll(projectOf(n).String(), "-", "")
}

// schemaIDOf is schemaOf for a typed id.
func schemaIDOf(id objectids.ProjectID) string {
	return "p_" + strings.ReplaceAll(id.String(), "-", "")
}

// guidText is the text of an object id the way a route or a column takes it.
func guidText(id fmt.Stringer) string { return id.String() }

// newConvertedPool is a private database cloned from the converted (GUID)
// catalog. Project 1 (dbtest.DefaultProject) exists and is the public project;
// every number in extra is made as a further project.
func newConvertedPool(t *testing.T, extra ...int) *pgxpool.Pool {
	t.Helper()
	t.Setenv(publicproject.Canonical, dbtest.DefaultProject.String())
	database := dbtest.New(t)
	for _, n := range extra {
		database.CreateProject(t, projectOf(n), fmt.Sprintf("project %d", n))
	}
	return database.Pool
}

// app is the application id of test number n; appText is its text, for SQL.
func app(n uint64) objectids.ApplicationID { return objectids.ApplicationIDFromTestNumber(n) }

func appText(n uint64) string { return app(n).String() }
