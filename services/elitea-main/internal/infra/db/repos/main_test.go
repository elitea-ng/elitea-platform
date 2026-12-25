package repos

import (
	"os"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

// TestMain makes the databases of the next tests while a test runs. This
// package has over 2,000 tests that each take a private copy of the converted
// database; waiting for each copy was more than half of the package's time.
func TestMain(m *testing.M) { os.Exit(dbtest.Run(m)) }
