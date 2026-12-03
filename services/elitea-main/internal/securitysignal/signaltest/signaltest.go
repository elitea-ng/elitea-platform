// Package signaltest lets the tests of a security audit writer prove that
// its admin.access.changed events derive security signals (ADR-0059 R1.6):
// it installs the producer with a fixed test key for one test and reads the
// stored signals back. Test code only.
package signaltest

import (
	"context"
	"encoding/json"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	migrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// Executor is a pool, a connection or a transaction.
type Executor interface {
	Querier
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// ledgerMigrations are the shared migrations of the signal ledger and its
// subject surrogates.
var ledgerMigrations = []string{"shared/0294_security_signal_ledger.sql", "shared/0295_security_signal_subjects.sql"}

// ApplyLedger applies the signal ledger migrations to a fixture database
// built from a part of the corpus; a database that has the ledger already
// is left as it is.
func ApplyLedger(t testing.TB, db Executor) {
	t.Helper()
	ctx := context.Background()
	var present bool
	if err := db.QueryRow(ctx, `SELECT to_regclass('elitea_runtime.security_signal_subjects') IS NOT NULL`).Scan(&present); err != nil {
		t.Fatalf("probe the signal ledger: %v", err)
	}
	if present {
		return
	}
	for _, name := range ledgerMigrations {
		body, err := fs.ReadFile(migrations.Files, name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if _, err := db.Exec(ctx, string(body)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
}

// Querier is a pool or a transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

type staticKeys []securitysignal.DigestKey

func (k staticKeys) DigestKeys() ([]securitysignal.DigestKey, error) { return k, nil }

// Keys is a fixed deployment key for tests.
func Keys() securitysignal.KeySource {
	return staticKeys{{ID: "test", Secret: []byte(strings.Repeat("k", 32)), Created: time.Unix(1, 0)}}
}

// Install installs the R1.6 producer, with Keys, for the test and removes
// it at cleanup. A test that installs it must not run in parallel with
// another test that installs one.
func Install(t testing.TB) {
	t.Helper()
	InstallWith(t, securitysignal.NewIngester(securitysignal.IngesterConfig{Keys: Keys()}))
}

// InstallWith installs the producer with ingester for the test.
func InstallWith(t testing.TB, ingester *securitysignal.Ingester) {
	t.Helper()
	t.Cleanup(securitysignal.InstallAdminAccessSignals(ingester))
}

// Signal is one stored signal, as a test asserts it.
type Signal struct {
	Type      string
	Severity  securitysignal.Severity
	ProjectID int64
	Actor     securitysignal.Actor
	Labels    []string
}

// Label answers the value of the label with prefix, and whether it is set.
func (s Signal) Label(prefix string) (string, bool) {
	for _, label := range s.Labels {
		if value, ok := strings.CutPrefix(label, prefix); ok {
			return value, true
		}
	}
	return "", false
}

// Signals answers every stored signal of the administration types, in
// ledger order.
func Signals(t testing.TB, q Querier) []Signal {
	t.Helper()
	rows, err := q.Query(context.Background(), `
SELECT canonical FROM elitea_runtime.security_signals
WHERE signal_type = ANY($1) ORDER BY id`,
		[]string{securitysignal.TypeAdminRoleChanged, securitysignal.TypeAdminMembershipGranted, securitysignal.TypeLLMRouteChanged})
	if err != nil {
		t.Fatalf("read the security signals: %v", err)
	}
	raw, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatalf("read the security signals: %v", err)
	}
	out := make([]Signal, 0, len(raw))
	for _, canonical := range raw {
		var c securitysignal.Canonical
		if err := json.Unmarshal(canonical, &c); err != nil {
			t.Fatalf("decode a security signal: %v", err)
		}
		out = append(out, Signal{
			Type: c.Signal.Type, Severity: c.Signal.Severity, ProjectID: c.ProjectID,
			Actor: c.Actor, Labels: slices.Clone(c.Signal.Labels),
		})
	}
	return out
}

// ForAuditEvent answers the stored signals that name the audit event id.
func ForAuditEvent(t testing.TB, q Querier, auditEventID string) []Signal {
	t.Helper()
	var out []Signal
	for _, s := range Signals(t, q) {
		if id, ok := s.Label(securitysignal.LabelAuditEvent); ok && id == auditEventID {
			out = append(out, s)
		}
	}
	return out
}
