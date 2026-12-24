package repos

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

// auditedProject is the project of the tests whose code appends to the
// security audit chain. The chain accepts only the nil GUID (the platform) and
// version 4 GUIDs, as a real project has; the default project of the test
// catalogue, 00000000-0000-0000-0000-000000000001, is neither. The project is
// the same test number 1, in the version 4 form.
var auditedProject = objectids.V4FromTestNumber[objectids.ProjectID](1)

// auditedSchema is the quoted tenant schema of auditedProject (the name is made
// of digits and letters only, so it also works unquoted in SQL text).
const auditedSchema = "p_00000000000040008000000000000001"

// auditedProjectText is auditedProject as the text of a GUID.
const auditedProjectText = "00000000-0000-4000-8000-000000000001"

// createAuditedProject makes auditedProject (a clone of the default tenant) and
// returns it.
func createAuditedProject(t *testing.T, pool *pgxpool.Pool) objectids.ProjectID {
	t.Helper()
	return dbtest.On(pool).CreateProject(t, auditedProject, "audited project")
}

// newAuditedPool is newMigratedPostgresIntegrationPool with auditedProject
// made, for a test whose fixtures live in that project.
func newAuditedPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := newMigratedPostgresIntegrationPool(t)
	createAuditedProject(t, pool)
	return pool
}

// auditedProjectOf is the version 4 form of the project with the test number n
// (auditedProject is auditedProjectOf(1)), for the helpers of the audited tests
// that take a project number.
func auditedProjectOf(n uint64) objectids.ProjectID {
	return objectids.V4FromTestNumber[objectids.ProjectID](n)
}
