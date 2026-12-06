package auditexport

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// NewExportPoolForTest gives the external test package (which may import
// securitysignal/ocsf, itself an importer of this package) the isolated
// migrated database of the integration tests.
func NewExportPoolForTest(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return newExportPool(t)
}
