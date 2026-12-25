package auditexport

// Per-sink delivery_seq on the security_audit stream (issue 3331), against a
// real PostgreSQL: every delivered security_audit event carries delivery_seq,
// gap-free per sink across the admin_audit and security_audit streams; a
// sink that was down receives the batch on the retry without the healthy
// sink receiving it twice; the checkpoint relay signs security_audit
// checkpoints over these positions; and the receiver's script finds a
// withheld security_audit range and a truncated tail in the produced files.

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// downableSink is a keepingSink that can refuse every send.
type downableSink struct {
	keepingSink
	down bool
}

func (d *downableSink) Send(ctx context.Context, events []Event) error {
	if d.down {
		return errDownForTest
	}
	return d.keepingSink.Send(ctx, events)
}

var errDownForTest = errors.New("the receiver is down")

func appendSecurityEvents(t *testing.T, pool *pgxpool.Pool, project int64, n int) {
	t.Helper()
	ctx := context.Background()
	appender, err := securityaudit.NewPostgresAppender("elitea-main/integration")
	if err != nil {
		t.Fatal(err)
	}
	for range n {
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			return appender.Append(ctx, tx, securityaudit.SecurityEvent{
				Type: securityaudit.TypeGrantChanged, Action: "grant.revoke", PrincipalRef: "user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000007",
			}.InProject(uuid.UUID(testProject(project))))
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func seqsOf(events []Event) []int64 {
	var out []int64
	for _, e := range events {
		if e.DeliverySeq != nil {
			out = append(out, *e.DeliverySeq)
		}
	}
	return out
}

func assertSeqsGapFree(t *testing.T, name string, events []Event) {
	t.Helper()
	seqs := seqsOf(events)
	slices.Sort(seqs)
	for i, s := range seqs {
		if s != int64(i)+1 {
			t.Fatalf("sink %s: delivery_seq %v is not gap-free from 1", name, seqs)
		}
	}
}

func TestSecurityAuditCarriesGapFreeDeliverySeqPerSink(t *testing.T) {
	pool := newExportPool(t)
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	signer := testCheckpointSigner()
	one := &downableSink{keepingSink: keepingSink{name: "one"}}
	two := &downableSink{keepingSink: keepingSink{name: "two"}}

	// The admin_audit stream shares each sink's counter.
	tableRelay := newRelay(t, pool, one, func(c *AuditEventsConfig) {
		c.Sinks, c.FromBeginning, c.BatchSize, c.CheckpointInterval = []Sink{one, two}, true, 50, -1
	})
	insertAudit(t, pool, 2, 0)
	drainEach(t, tableRelay, []recordSink{one, two}, 2)

	exporter := SecurityExporter{
		Sink: Fanout{one, two}, DeadLetters: DeadLetterRecorder{DB: pool},
		delivery: &securityDelivery{db: pool, timeout: 5 * time.Second, logger: logger},
	}
	relay, err := securityaudit.NewRelay(pool, securityaudit.RelayConfig{
		BacklogAlertThreshold: 100, Exporter: exporter, BatchSize: 3, Logger: logger,
	})
	if err != nil {
		t.Fatal(err)
	}
	appendSecurityEvents(t, pool, 42, 4)
	appendSecurityEvents(t, pool, 43, 2)

	// Sink two is down: the rows stay pending; sink one settles them.
	two.down = true
	if _, err := relay.Drain(ctx); err == nil {
		t.Fatal("a pass with a sink down reported success")
	}
	two.down = false
	if stats, err := relay.Drain(ctx); err != nil || stats.Exported != 6 {
		t.Fatalf("drain: %+v %v", stats, err)
	}
	// Sink one did not receive the retried rows again: it skips them by
	// its position (the count below is exact).
	insertAudit(t, pool, 1, 0)
	drainEach(t, tableRelay, []recordSink{one, two}, 1)

	for _, sink := range []*downableSink{one, two} {
		var security int
		for _, e := range sink.all() {
			if e.Source == SourceSecurityAudit {
				security++
				if e.DeliverySeq == nil {
					t.Fatalf("sink %s: a security_audit event without delivery_seq", sink.name)
				}
			}
		}
		if security != 6 {
			t.Fatalf("sink %s received %d security_audit events, want 6", sink.name, security)
		}
		assertSeqsGapFree(t, sink.name, sink.all())
	}

	// The checkpoint relay signs the security_audit positions.
	cpRelay, err := newTableRelay(pool, AuditEventsConfig{
		Sinks: []Sink{one, two}, Chain: ChainCheck{Signer: signer}, CheckpointInterval: time.Nanosecond, Logger: logger,
	}, securityAuditCheckpointSpec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cpRelay.Close)
	if n, err := cpRelay.Checkpoint(ctx); err != nil || n != 4 {
		t.Fatalf("security_audit checkpoints: %d %v, want one per partition and sink", n, err)
	}
	published, _ := signer.PublicKeys()
	for _, cp := range one.checkpoints() {
		d := cp.Details.(CheckpointDetails)
		if cp.Source != SourceSecurityAudit || d.DeliverySeqHigh == nil || d.Length == nil || d.HeadHash == "" {
			t.Fatalf("checkpoint %+v", d)
		}
		if err := VerifyCheckpoint(published, cp, d); err != nil {
			t.Fatal(err)
		}
	}
	assertSeqsGapFree(t, "one", one.all())

	// The receiver's script over the produced files.
	node, err := exec.LookPath("node")
	if err != nil {
		t.Log("node not on PATH: the receiver script is tested by tools/audit-export-verify/verify.test.mjs")
		return
	}
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "keys.json")
	writeJSON(t, keyFile, map[string]any{"keys": []map[string]string{{
		"id": signer.id, "created": "2026-12-01T00:00:00Z", "public_key": publicPEM(t, published[0].Key),
	}}})
	script := filepath.Join("..", "..", "..", "..", "tools", "audit-export-verify", "verify.mjs")
	complete := filepath.Join(dir, "complete.ndjson")
	writeNDJSON(t, complete, one.all())
	if out, err := exec.Command(node, script, "--keys", keyFile, complete).CombinedOutput(); err != nil {
		t.Fatalf("complete delivery: %v\n%s", err, out)
	}
	all := one.all()
	middle, last := -1, -1
	for i, e := range all {
		if e.Source == SourceSecurityAudit && e.EventType != EventTypeCheckpoint {
			if middle < 0 && i > 0 {
				middle = i
			}
			last = i
		}
	}
	withheld := append(append([]Event(nil), all[:middle]...), all[middle+1:]...)
	writeNDJSON(t, filepath.Join(dir, "withheld.ndjson"), withheld)
	out, err := exec.Command(node, script, "--keys", keyFile, filepath.Join(dir, "withheld.ndjson")).CombinedOutput()
	if !strings.Contains(string(out), "withheld_range") || err == nil {
		t.Fatalf("a withheld security_audit event: %v\n%s", err, out)
	}
	// The tail: drop the last security_audit event of its partition (and
	// everything after it but the checkpoints, so no gap names it).
	var tail []Event
	for i, e := range all {
		if i < last || e.EventType == EventTypeCheckpoint {
			tail = append(tail, e)
		}
	}
	writeNDJSON(t, filepath.Join(dir, "tail.ndjson"), tail)
	out, err = exec.Command(node, script, "--keys", keyFile, filepath.Join(dir, "tail.ndjson")).CombinedOutput()
	if !strings.Contains(string(out), "truncated_tail") || err == nil {
		t.Fatalf("a truncated security_audit tail: %v\n%s", err, out)
	}
}
