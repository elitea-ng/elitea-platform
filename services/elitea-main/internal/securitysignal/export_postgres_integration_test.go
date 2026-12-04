package securitysignal

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Helpers the external integration tests (package securitysignal_test,
// which may import packages that import this one) share with this package.

// LedgerPoolForTest is an isolated database built from the migration corpus.
func LedgerPoolForTest(t *testing.T) *pgxpool.Pool { return newLedgerPool(t, 8) }

// KeysForTest is the fixed deployment key of the tests.
func KeysForTest() KeySource { return testKeys() }
