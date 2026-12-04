package securitysignal

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Helpers the external integration tests (package securitysignal_test,
// which may import packages that import this one) share with this package.

// LedgerPoolForTest is an isolated database built from the migration corpus.
func LedgerPoolForTest(t *testing.T) *pgxpool.Pool { return newLedgerPool(t, 8) }

// KeysForTest is the fixed deployment key of the tests.
func KeysForTest() KeySource { return testKeys() }

// AppendNamingForTest appends one access.authz_denied signal of projectID
// (with the clear client key clientKey) whose actor is the person surrogate
// and, when author is set, whose provenance author is that surrogate too.
func AppendNamingForTest(t *testing.T, pool *pgxpool.Pool, projectID int64, n int, surrogate, clientKey string, author bool) Row {
	t.Helper()
	e := testEntry(projectID, n)
	e.Actor.ID = surrogate
	e.ClientKey = clientKey
	if author {
		e.Signal.Provenance = &SignalProvenance{Kind: "attachment", Author: surrogate}
	}
	return appendEntry(t, pool, e, time.Now())
}
