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

// A database failure while raising rolls the pass back: nothing is marked
// or counted, and the next pass raises it. A refused signal still marks
// and counts the row.
func TestLossMonitorRetriesAFailedPassAndPassesARefusal(t *testing.T) {
	pool := newExportPool(t)
	ctx := context.Background()
	id := insertLoss(t, pool, StreamRunSteps, "otlp", 4)
	failing := newMonitor(t, pool, func(context.Context, pgx.Tx, securitysignal.ExportLoss) error {
		return errors.New("connection reset")
	})
	if _, err := failing.Poll(ctx); err == nil {
		t.Fatal("a failed signal did not fail the pass")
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
