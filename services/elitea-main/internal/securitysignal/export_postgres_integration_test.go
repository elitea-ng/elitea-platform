package securitysignal

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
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

// InstallAuditSignalsForTest installs the audit observer with an ingester on
// the test keys (and overrides, when given) for the rest of the test.
func InstallAuditSignalsForTest(t *testing.T, overrides SeverityOverrides) *Ingester {
	t.Helper()
	ing := NewIngester(IngesterConfig{Keys: testKeys(), Overrides: overrides})
	t.Cleanup(InstallAuditSignals(ing))
	return ing
}

// ControlDisabledChangesForTest answers the change label of every stored
// platform.control_disabled signal, in ledger order.
func ControlDisabledChangesForTest(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	var out []string
	for _, s := range signalsOf(t, pool, TypeControlDisabled) {
		for _, l := range s.Labels {
			if change, ok := strings.CutPrefix(l, LabelChange); ok {
				out = append(out, change)
			}
		}
	}
	return out
}

// SignalTypesForTest answers the type of every stored signal, in ledger
// order.
func SignalTypesForTest(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `SELECT signal_type FROM elitea_runtime.security_signals ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return out
}
