// Package signaltest lets the tests of a security audit writer prove that
// its admin.access.changed events derive security signals (ADR-0059 R1.6):
// it installs the producer with a fixed test key for one test and reads the
// stored signals back. Test code only.
package signaltest

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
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

// ledgerMigrations are the shared migrations of the signal ledger, its
// subject surrogates, its coalescing windows (the break-glass types of
// R2.4 that coalesce need the windows), the rule counters and fires of
// the rule evaluator (E1.14a, which every production ingester has as its
// counter hook), the legal hold columns every append writes (E0.7c),
// the trace id column (E8.24), the triage reviews (E5.5a) and the
// responses with the origin columns (E5.14a), each with a probe that is true once it is applied.
// Project and Application are the ids the producers of this package use.
var (
	Project     = objectids.ProjectIDFromTestNumber(7)
	Application = objectids.ApplicationIDFromTestNumber(31)
)

var ledgerMigrations = []struct{ file, probe string }{
	{"shared/0294_security_signal_ledger.sql", `SELECT to_regclass('elitea_runtime.security_signals') IS NOT NULL`},
	{"shared/0295_security_signal_subjects.sql", `SELECT to_regclass('elitea_runtime.security_signal_subjects') IS NOT NULL`},
	{"shared/0296_security_signal_coalescing.sql", `SELECT to_regclass('elitea_runtime.security_signal_windows') IS NOT NULL`},
	{"shared/0298_security_signal_rule_counters.sql", `SELECT to_regclass('elitea_runtime.security_signal_rule_fires') IS NOT NULL`},
	{"shared/0308_security_signal_legal_hold.sql", `SELECT EXISTS (SELECT 1 FROM information_schema.columns
	  WHERE table_schema = 'elitea_runtime' AND table_name = 'security_signals' AND column_name = 'actor_agent_id')`},
	// The trace id column every append writes (E8.24).
	{"shared/0323_security_signal_trace_id.sql", `SELECT EXISTS (SELECT 1 FROM information_schema.columns
	  WHERE table_schema = 'elitea_runtime' AND table_name = 'security_signals' AND column_name = 'trace_id')`},
	// The triage reviews the read API's triage state reads (E5.5a).
	{"shared/0361_security_signal_reviews.sql", `SELECT to_regclass('elitea_runtime.security_signal_reviews') IS NOT NULL`},
	// The origin columns every counted append writes and the review's
	// response id (E5.14a).
	{"shared/0379_security_signal_responses.sql", `SELECT EXISTS (SELECT 1 FROM information_schema.columns
	  WHERE table_schema = 'elitea_runtime' AND table_name = 'security_signal_counters' AND column_name = 'server_origin')`},
}

// ApplyLedger applies the signal ledger migrations to a fixture database
// built from a part of the corpus; a migration already applied is skipped.
func ApplyLedger(t testing.TB, db Executor) {
	t.Helper()
	ctx := context.Background()
	for _, m := range ledgerMigrations {
		var present bool
		if err := db.QueryRow(ctx, m.probe).Scan(&present); err != nil {
			t.Fatalf("probe %s: %v", m.file, err)
		}
		if present {
			continue
		}
		body, err := fs.ReadFile(migrations.Files, m.file)
		if err != nil {
			t.Fatalf("read %s: %v", m.file, err)
		}
		if _, err := db.Exec(ctx, string(body)); err != nil {
			t.Fatalf("apply %s: %v", m.file, err)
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

// Install installs the audit signal producers (R1.6, R2.4), with Keys, for the test and removes
// it at cleanup. A test that installs it must not run in parallel with
// another test that installs one.
func Install(t testing.TB) {
	t.Helper()
	InstallWith(t, securitysignal.NewIngester(securitysignal.IngesterConfig{Keys: Keys()}))
}

// InstallWith installs the producer with ingester for the test.
func InstallWith(t testing.TB, ingester *securitysignal.Ingester) {
	t.Helper()
	t.Cleanup(securitysignal.InstallAuditSignals(ingester))
}

// Signal is one stored signal, as a test asserts it.
type Signal struct {
	Type      string
	Severity  securitysignal.Severity
	ProjectID objectids.ProjectID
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

// Signals answers every stored signal of the three R1.6 administration
// types, in ledger order.
func Signals(t testing.TB, q Querier) []Signal {
	t.Helper()
	return SignalsOf(t, q, securitysignal.TypeAdminRoleChanged, securitysignal.TypeAdminMembershipGranted, securitysignal.TypeLLMRouteChanged)
}

// SignalsOf answers every stored ledger row of the types, in ledger order.
// A signal folded into a coalescing window has no row of its own.
func SignalsOf(t testing.TB, q Querier, types ...string) []Signal {
	t.Helper()
	rows, err := q.Query(context.Background(), `
SELECT canonical FROM elitea_runtime.security_signals
WHERE signal_type = ANY($1) ORDER BY id`, types)
	if err != nil {
		t.Fatalf("read the security signals: %v", err)
	}
	raw, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatalf("read the security signals: %v", err)
	}
	out := make([]Signal, 0, len(raw))
	for _, canonical := range raw {
		c, err := securitysignal.DecodeCanonical(canonical)
		if err != nil {
			t.Fatalf("decode a security signal: %v", err)
		}
		// A row of the new form names its project by GUID; a row of the old form
		// names a number, which names no GUID (the zero value).
		project, _ := objectids.ParseProjectID(c.ProjectGUID)
		out = append(out, Signal{
			Type: c.Signal.Type, Severity: c.Signal.Severity, ProjectID: project,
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
