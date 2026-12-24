package guidswitch

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacypgvector"
)

// The server finds the number of a project in the table the upgrade writes
// (decision 5). The reader keeps its own copy of the table name, because it
// must not import this package; the two must stay the same.
func TestTheServerReadsTheTableTheUpgradeWrites(t *testing.T) {
	if legacypgvector.NumberMapTable != MappingQualified {
		t.Fatalf("legacypgvector reads %q, the upgrade writes %q", legacypgvector.NumberMapTable, MappingQualified)
	}
}
