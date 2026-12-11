package securitysignal_test

// The test SIEM of the P0 exit proofs (ADR-0058 E1.20b issue 2653, E2.10
// issue 2657): the audit export composed as Main composes it
// (auditexport.ConfigFromEnv, Build, Service.Run) over the ledger database,
// with the in-process receivers of E0.19 (exporttest) behind the two
// environment sinks (OTLP and the signed webhook). When an event does not
// arrive, diagnose names the stage that lost it by reading each: the ledger
// row, the relay's position for that row's partition per sink, and each
// receiver.

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport/exporttest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/keys"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/ocsf"
)

// siemKey is the webhook's signing key, shared by the sink and the receiver.
var siemKey = exporttest.SigningKey{ID: "siem-1", Secret: []byte("p0-exit-proof-webhook-secret-0001"), Created: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}

// siemBound is the P0 exit's bound: a signal reaches the SIEM within 30
// seconds. It is the only wall-clock bound of these tests, a bounded wait on
// the receiver, never a sleep.
const siemBound = 30 * time.Second

// siemConfig is the export's configuration: the whole-feature gate
// (ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED), the per-sink switch
// (ELITEA_AUDIT_EXPORT_SIGNALS_ENABLED, "" unset), the install fact the
// sink records take, and whether the two environment sinks are configured.
type siemConfig struct {
	gate    bool
	signals string
	fresh   bool
	noSinks bool
	// pseudonymous gives both environment sinks a record in pseudonymous
	// mode before the first pass and a pseudonym key each (siemPseudonymKeys).
	pseudonymous bool
}

// siemOn is the P0 exit's configuration: the gate and the switch set.
var siemOn = siemConfig{gate: true, signals: "true", fresh: false}

type syncLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *syncLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *syncLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

type testSIEM struct {
	pool    *pgxpool.Pool
	otlp    *exporttest.OTLPReceiver
	webhook *exporttest.WebhookReceiver
	svc     *auditexport.Service
	logs    *syncLog
	cfg     siemConfig
}

// startSIEM starts the export over pool and returns once its first relay
// pass ran: with signals on, every configured sink holds its start
// position, so every partition the ledger gains later is exported from its
// first row (a sink's first pass starts the partitions that exist at their
// head, as at a real boot).
func startSIEM(t *testing.T, pool *pgxpool.Pool, cfg siemConfig) *testSIEM {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.audit_export_install SET fresh = $1`, cfg.fresh); err != nil {
		t.Fatal(err)
	}
	s := &testSIEM{pool: pool, otlp: exporttest.NewOTLPReceiver(t), webhook: exporttest.NewWebhookReceiver(t, siemKey), logs: &syncLog{}, cfg: cfg}
	keys := filepath.Join(t.TempDir(), "keys.json")
	raw := fmt.Sprintf(`{"keys":[{"id":%q,"secret":%q,"created":%q}]}`, siemKey.ID, siemKey.Secret, siemKey.Created.Format(time.RFC3339))
	if err := os.WriteFile(keys, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		auditexport.EnvEgressAllowlist: "127.0.0.1", auditexport.EnvInterval: "1s",
		auditexport.EnvSecuritySignals: fmt.Sprint(cfg.gate),
	}
	if !cfg.noSinks {
		env[auditexport.EnvOTLPEndpoint] = s.otlp.URL()
		env[auditexport.EnvWebhookURL] = s.webhook.URL()
		env[auditexport.EnvWebhookKeysFile] = keys
	}
	if cfg.signals != "" {
		env[auditexport.EnvSignalsEnabled] = cfg.signals
	}
	conf, err := auditexport.ConfigFromEnv(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	if err != nil {
		t.Fatal(err)
	}
	if !conf.Enabled() {
		// No sink configured: Main starts no export at all.
		return s
	}
	deps := auditexport.Deps{DB: pool, Logger: slog.New(slog.NewJSONHandler(s.logs, nil))}
	if cfg.pseudonymous {
		if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.audit_export_sinks (name, type, origin, identity_mode)
VALUES ('otlp', 'otlp', 'operator', 'pseudonymous'), ('webhook', 'webhook', 'operator', 'pseudonymous')
ON CONFLICT (name) DO UPDATE SET identity_mode = 'pseudonymous'`); err != nil {
			t.Fatalf("set the sinks pseudonymous: %v", err)
		}
		deps.PseudonymKeys = siemPseudonymKeys{}
	}
	if err := ocsf.RegisterWebhookFormat(); err != nil {
		t.Fatal(err)
	}
	svc, err := auditexport.Build(ctx, conf, deps)
	if err != nil {
		t.Fatal(err)
	}
	s.svc = svc
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = svc.Run(runCtx, false)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		_ = svc.Close(context.Background())
	})
	if !cfg.gate {
		return s
	}
	// The first pass made the sink records and, for a sink with signals on,
	// its start position; for one with signals off, its notice.
	deadline := time.Now().Add(siemBound)
	for {
		var records, starts int
		if err := pool.QueryRow(ctx, `
SELECT (SELECT count(*) FROM elitea_runtime.audit_export_sinks WHERE origin = 'operator'),
       (SELECT count(*) FROM elitea_runtime.audit_export_cursors WHERE stream = $1 AND partition_key = '')`,
			auditexport.StreamSecuritySignals).Scan(&records, &starts); err != nil {
			t.Fatal(err)
		}
		on := cfg.signals == "true" || (cfg.signals == "" && cfg.fresh)
		if records == 2 && (!on || starts == 2) && (on || strings.Count(s.logs.String(), "security signals are off for this sink") == 2) {
			return s
		}
		if time.Now().After(deadline) {
			t.Fatalf("the export's first pass did not run within %v: %d sink records, %d start positions; log:\n%s", siemBound, records, starts, s.logs.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// siemPseudonymKeys gives each environment sink its own pseudonym key, as
// the per-sink key files do.
type siemPseudonymKeys struct{}

func (siemPseudonymKeys) PseudonymKeys(sink string) ([]keys.SymmetricKey, error) {
	return []keys.SymmetricKey{{ID: "pk-" + sink, Secret: []byte("pseudonym-key-of-sink-" + sink + "-0123456789"), Created: siemKey.Created}}, nil
}

// requireDelivered waits until every event reaches both receivers, within
// what is left of the bound that started at since. A miss fails naming the
// stage that lost the event.
func (s *testSIEM) requireDelivered(t *testing.T, since time.Time, eventIDs ...string) {
	t.Helper()
	if err := s.delivered(since, eventIDs...); err != nil {
		t.Fatal(err)
	}
}

// delivered is requireDelivered's check, returned as an error that names
// the stage, for the negative controls.
func (s *testSIEM) delivered(since time.Time, eventIDs ...string) error {
	for _, id := range eventIDs {
		for _, r := range []struct {
			name string
			wait func(string, time.Duration) error
		}{{"otlp", s.otlp.WaitForEvent}, {"webhook", s.webhook.WaitForEvent}} {
			if err := r.wait(id, max(time.Until(since.Add(siemBound)), time.Millisecond)); err != nil {
				return fmt.Errorf("event %s did not reach the %s sink within %v: %s", id, r.name, siemBound, s.diagnose(id))
			}
		}
	}
	return nil
}

// diagnose names the stage that holds eventID: the ledger row (absent:
// lost before the ledger), each sink's position in the row's partition
// (behind the row: the relay has not served it), each receiver.
func (s *testSIEM) diagnose(eventID string) string {
	ctx := context.Background()
	var b strings.Builder
	var partition, typ string
	var epoch, seq int64
	err := s.pool.QueryRow(ctx, `SELECT partition, signal_type, epoch, partition_seq FROM elitea_runtime.security_signals WHERE event_id = $1::uuid`,
		eventID).Scan(&partition, &typ, &epoch, &seq)
	if err != nil {
		return fmt.Sprintf("stage: ledger row: no ledger row (%v); the signal was lost before the ledger", err)
	}
	fmt.Fprintf(&b, "ledger row: %s in partition %s at (%d, %d)", typ, partition, epoch, seq)
	if s.svc == nil {
		b.WriteString("; stage: sink: no export sink is configured")
		return b.String()
	}
	if !s.cfg.gate {
		b.WriteString("; stage: relay: the signal relay does not run (ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED is false)")
		return b.String()
	}
	var variable *bool
	if s.cfg.signals != "" {
		v := s.cfg.signals == "true"
		variable = &v
	}
	rows, err := s.pool.Query(ctx, `
SELECT k.name, k.signals_enabled, k.seeded_fresh, c.last_txid, c.last_id
  FROM elitea_runtime.audit_export_sinks AS k
  LEFT JOIN elitea_runtime.audit_export_cursors AS c
         ON c.sink_id = k.id AND c.stream = $1 AND c.partition_key = $2
 WHERE k.origin = 'operator' ORDER BY k.name`, auditexport.StreamSecuritySignals, partition)
	if err != nil {
		fmt.Fprintf(&b, "; relay cursor: unreadable (%v)", err)
		return b.String()
	}
	defer rows.Close()
	sinks := 0
	for rows.Next() {
		sinks++
		var name string
		var column, fresh *bool
		var txid, id *int64
		if err := rows.Scan(&name, &column, &fresh, &txid, &id); err != nil {
			fmt.Fprintf(&b, "; relay cursor: unreadable (%v)", err)
			return b.String()
		}
		on, why := auditexport.SignalSwitch(variable, column, fresh)
		switch {
		case !on:
			fmt.Fprintf(&b, "; stage: relay cursor: sink %s has signals off (%s)", name, why)
		case txid == nil:
			fmt.Fprintf(&b, "; stage: relay cursor: sink %s holds no position in partition %s", name, partition)
		case *txid < epoch || (*txid == epoch && *id < seq):
			fmt.Fprintf(&b, "; stage: relay cursor: sink %s is at (%d, %d), behind the row", name, *txid, *id)
		default:
			fmt.Fprintf(&b, "; relay cursor: sink %s is past the row at (%d, %d)", name, *txid, *id)
		}
	}
	if sinks == 0 {
		b.WriteString("; stage: relay cursor: no sink record: the signal relay never ran (gate off?)")
	}
	fmt.Fprintf(&b, "; sink: otlp delivered %d, webhook delivered %d", s.otlp.Delivered(eventID), s.webhook.Delivered(eventID))
	return b.String()
}

// bodies is every body both receivers recorded.
func (s *testSIEM) bodies() [][]byte {
	return append(s.otlp.AllBodies(), s.webhook.AllBodies()...)
}
