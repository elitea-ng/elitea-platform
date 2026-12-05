package auditexport

// The expiry loss monitor against a real PostgreSQL and the real ingester
// (ADR-0058 E4.9, issue 2396): every loss row the sweepers wrote raises
// platform.export_degraded once and adds its exact count to
// elitea_audit_export_expired_unexported_total{stream,sink}.

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

func insertLoss(t *testing.T, pool *pgxpool.Pool, stream, sink string, rows int64) int64 {
	t.Helper()
	var id int64
	at := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	if err := pool.QueryRow(context.Background(), `
INSERT INTO elitea_runtime.audit_export_expiry_losses (stream, sink_id, sink_name, rows, oldest_at, newest_at)
VALUES ($1, gen_random_uuid(), $2, $3, $4, $5) RETURNING id`, stream, sink, rows, at, at.Add(time.Hour)).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func exportDegradedSignals(t *testing.T, pool *pgxpool.Pool) [][]string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT canonical FROM elitea_runtime.security_signals WHERE signal_type = 'platform.export_degraded' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	raws, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatal(err)
	}
	var out [][]string
	for _, raw := range raws {
		row, err := FromSignalRow(SignalRow{ID: 1, Canonical: raw, PrevHash: make([]byte, 32), Hash: make([]byte, 32)})
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, row.Signal.Labels)
	}
	return out
}

func newMonitor(t *testing.T, pool *pgxpool.Pool, signal LossSignaller) *LossMonitor {
	t.Helper()
	m, err := NewLossMonitor(pool, signal, time.Minute, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestLossMonitorRaisesOneSignalPerLossAndCountsTheExactRows(t *testing.T) {
	pool := newExportPool(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO elitea_runtime.audit_export_sinks (name, type, origin) VALUES ('webhook', 'webhook', 'operator')`); err != nil {
		t.Fatal(err)
	}
	ingester := securitysignal.NewIngester(securitysignal.IngesterConfig{Keys: signaltest.Keys()})
	// Each loss row is ingested once, with its own event id; repeats of
	// platform.export_degraded coalesce in the ledger as every signal type
	// does (E0.5a), so the ingests are counted here, not the ledger rows.
	ingested := map[string]securitysignal.Outcome{}
	monitor := newMonitor(t, pool, func(ctx context.Context, tx pgx.Tx, l securitysignal.ExportLoss) error {
		in := securitysignal.DeriveExportLoss(l)
		_, out, err := ingester.IngestWithOutcome(ctx, tx, in)
		if _, seen := ingested[in.EventID]; seen {
			t.Errorf("loss %d ingested twice", l.ID)
		}
		ingested[in.EventID] = out
		return err
	})

	// Before any loss, every enabled sink's series exists at 0.
	if n, err := monitor.Poll(ctx); err != nil || n != 0 {
		t.Fatalf("first poll: %d %v", n, err)
	}
	for _, stream := range lossStreams {
		if v, ok := monitor.Lost(stream, "webhook"); !ok || v != 0 {
			t.Fatalf("series %s/webhook = %d, %v; want registered at 0", stream, v, ok)
		}
	}

	insertLoss(t, pool, StreamAdminAudit, "webhook", 7)
	insertLoss(t, pool, StreamAdminAudit, "webhook", 5)
	insertLoss(t, pool, StreamSecuritySignals, "webhook", 3)
	if n, err := monitor.Poll(ctx); err != nil || n != 3 {
		t.Fatalf("poll: %d %v", n, err)
	}
	if v, _ := monitor.Lost(StreamAdminAudit, "webhook"); v != 12 {
		t.Fatalf("admin_audit/webhook = %d, want 12", v)
	}
	if v, _ := monitor.Lost(StreamSecuritySignals, "webhook"); v != 3 {
		t.Fatalf("security_signal/webhook = %d, want 3", v)
	}
	if len(ingested) != 3 {
		t.Fatalf("%d platform.export_degraded ingests, want one per loss row (3)", len(ingested))
	}
	for id, out := range ingested {
		if out.Duplicate {
			t.Fatalf("ingest %s was a duplicate", id)
		}
	}
	signals := exportDegradedSignals(t, pool)
	if len(signals) == 0 {
		t.Fatal("no platform.export_degraded in the ledger")
	}
	for _, labels := range signals {
		joined := strings.Join(labels, ",")
		if !strings.Contains(joined, "sink:webhook") || !strings.Contains(joined, "reason:expired_unexported") {
			t.Fatalf("labels %v", labels)
		}
	}
	// A second pass raises nothing again and counts nothing again.
	if n, err := monitor.Poll(ctx); err != nil || n != 0 || len(ingested) != 3 {
		t.Fatalf("second poll: %d %v", n, err)
	}
	if v, _ := monitor.Lost(StreamAdminAudit, "webhook"); v != 12 {
		t.Fatalf("recounted: %d", v)
	}
	var text strings.Builder
	if err := monitor.WriteTextContext(ctx, &text); err != nil ||
		!strings.Contains(text.String(), `elitea_audit_export_expired_unexported_total{stream="admin_audit",sink="webhook"} 12`) {
		t.Fatalf("exposition %q %v", text.String(), err)
	}
}

// A failure while raising rolls the row back: nothing is marked or counted,
// and the next pass raises it again. A refused signal still marks and
// counts the row.
func TestLossMonitorRetriesAFailedSignalAndPassesARefusal(t *testing.T) {
	pool := newExportPool(t)
	ctx := context.Background()
	id := insertLoss(t, pool, StreamRunSteps, "otlp", 4)
	failing := newMonitor(t, pool, func(context.Context, pgx.Tx, securitysignal.ExportLoss) error {
		return errors.New("connection reset")
	})
	if n, err := failing.Poll(ctx); err != nil || n != 0 {
		t.Fatalf("a failed signal handled the row: %d %v", n, err)
	}
	if v, _ := failing.Lost(StreamRunSteps, "otlp"); v != 0 {
		t.Fatalf("a failed pass counted %d", v)
	}
	var signalled bool
	if err := pool.QueryRow(ctx, `SELECT signalled_at IS NOT NULL FROM elitea_runtime.audit_export_expiry_losses WHERE id = $1`, id).Scan(&signalled); err != nil || signalled {
		t.Fatalf("marked after a failed pass: %v %v", signalled, err)
	}
	refusing := newMonitor(t, pool, func(context.Context, pgx.Tx, securitysignal.ExportLoss) error {
		return &securitysignal.RejectError{Reason: "test", Err: errors.New("refused")}
	})
	if n, err := refusing.Poll(ctx); err != nil || n != 1 {
		t.Fatalf("refused signal: %d %v", n, err)
	}
	if v, _ := refusing.Lost(StreamRunSteps, "otlp"); v != 4 {
		t.Fatalf("a refused signal's loss counted %d, want 4", v)
	}
}

// One row whose signal keeps failing does not hold back the rest of its
// batch: its savepoint is rolled back alone (its partial writes with it),
// the other rows are marked and counted, and after maxLossSignalAttempts
// failed passes it is marked and counted without its signal.
func TestLossMonitorIsolatesARowWhoseSignalKeepsFailing(t *testing.T) {
	pool := newExportPool(t)
	ctx := context.Background()
	bad := insertLoss(t, pool, StreamAdminAudit, "webhook", 2)
	insertLoss(t, pool, StreamAdminAudit, "webhook", 9)
	if _, err := pool.Exec(ctx, `CREATE TABLE public.loss_probe (loss_id bigint)`); err != nil {
		t.Fatal(err)
	}
	monitor := newMonitor(t, pool, func(ctx context.Context, tx pgx.Tx, l securitysignal.ExportLoss) error {
		if _, err := tx.Exec(ctx, `INSERT INTO public.loss_probe VALUES ($1)`, l.ID); err != nil {
			return err
		}
		if l.ID == bad {
			return errors.New("the ledger refused this row")
		}
		return nil
	})
	signalled := func(id int64) bool {
		t.Helper()
		var done bool
		if err := pool.QueryRow(ctx, `SELECT signalled_at IS NOT NULL FROM elitea_runtime.audit_export_expiry_losses WHERE id = $1`, id).Scan(&done); err != nil {
			t.Fatal(err)
		}
		return done
	}
	if n, err := monitor.Poll(ctx); err != nil || n != 1 {
		t.Fatalf("first pass: %d %v; want the good row handled", n, err)
	}
	if v, _ := monitor.Lost(StreamAdminAudit, "webhook"); v != 9 {
		t.Fatalf("counted %d after the first pass, want the good row's 9", v)
	}
	if signalled(bad) {
		t.Fatal("the failing row was marked on its first failure")
	}
	var probes int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM public.loss_probe WHERE loss_id = $1`, bad).Scan(&probes); err != nil || probes != 0 {
		t.Fatalf("the failing row's writes survived its savepoint: %d %v", probes, err)
	}
	for pass := 2; pass < maxLossSignalAttempts; pass++ {
		if n, err := monitor.Poll(ctx); err != nil || n != 0 {
			t.Fatalf("pass %d: %d %v", pass, n, err)
		}
	}
	if signalled(bad) {
		t.Fatal("the failing row was marked before its last attempt")
	}
	if n, err := monitor.Poll(ctx); err != nil || n != 1 {
		t.Fatalf("last attempt: %d %v; want the row marked without its signal", n, err)
	}
	if !signalled(bad) {
		t.Fatal("the failing row was never marked")
	}
	if v, _ := monitor.Lost(StreamAdminAudit, "webhook"); v != 11 {
		t.Fatalf("counted %d, want 11", v)
	}
}

// A replica that starts after a loss was counted elsewhere (or by itself
// before a restart) still shows the losses signalled in the alert window,
// once; older ones are not repeated.
func TestLossMonitorSeedsTheLossesOfTheAlertWindowOnStart(t *testing.T) {
	pool := newExportPool(t)
	ctx := context.Background()
	recent := insertLoss(t, pool, StreamRunSteps, "otlp", 6)
	old := insertLoss(t, pool, StreamRunSteps, "otlp", 50)
	if _, err := pool.Exec(ctx, `
UPDATE elitea_runtime.audit_export_expiry_losses
   SET signalled_at = clock_timestamp() - CASE WHEN id = $1 THEN interval '5 minutes' ELSE interval '2 hours' END
 WHERE id = ANY($2::bigint[])`, recent, []int64{recent, old}); err != nil {
		t.Fatal(err)
	}
	monitor := newMonitor(t, pool, func(context.Context, pgx.Tx, securitysignal.ExportLoss) error {
		t.Error("a signalled row was raised again")
		return nil
	})
	for range 2 {
		if n, err := monitor.Poll(ctx); err != nil || n != 0 {
			t.Fatalf("poll: %d %v", n, err)
		}
		if v, _ := monitor.Lost(StreamRunSteps, "otlp"); v != 6 {
			t.Fatalf("seeded %d, want the recent row's 6 once", v)
		}
	}
}
