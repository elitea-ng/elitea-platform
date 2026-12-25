package auditexport

// Signed chain checkpoints against a real PostgreSQL (ADR-0058 E4.8b, issue
// 2663): each sink gets a checkpoint that takes its next delivery_seq and
// vouches for the sink's high-water mark and chain head; an unchanged
// partition gets none; a sink filter never removes one; a chain break is
// carried in chain_status; a missing signing key sends none and raises
// platform.signal_dropped once per episode while export goes on; and the
// receiver's script, run over what a sink received, finds a withheld range
// and passes a complete delivery.

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// keepingSink keeps every delivered event whole.
type keepingSink struct {
	name   string
	mu     sync.Mutex
	events []Event
}

func (k *keepingSink) Name() string { return k.name }
func (k *keepingSink) Send(_ context.Context, events []Event) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.events = append(k.events, events...)
	return nil
}

func (k *keepingSink) checkpoints() []Event {
	k.mu.Lock()
	defer k.mu.Unlock()
	var out []Event
	for _, e := range k.events {
		if e.EventType == EventTypeCheckpoint {
			out = append(out, e)
		}
	}
	return out
}

// records counts the audit records the sink received: no link, no
// checkpoint.
func (k *keepingSink) records() int {
	n := 0
	for _, e := range k.all() {
		if e.EventType != EventTypeChainLink && e.EventType != EventTypeCheckpoint {
			n++
		}
	}
	return n
}

func (k *keepingSink) all() []Event {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]Event(nil), k.events...)
}

func testCheckpointSigner() fixedSigner {
	return fixedSigner{id: "checkpoint-it", private: ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))}
}

func TestChainCheckpointsVouchForEachSinksDelivery(t *testing.T) {
	pool := newPreSwitchExportPool(t)
	ctx := context.Background()
	signer := testCheckpointSigner()
	published, _ := signer.PublicKeys()
	a, b := &keepingSink{name: "cp_a"}, &keepingSink{name: "cp_b"}
	relay := newRelay(t, pool, a, func(c *AuditEventsConfig) {
		c.Sinks = []Sink{a, b}
		c.FromBeginning = true
		c.BatchSize = 50
		c.Chain.Signer = signer
		c.CheckpointInterval = time.Nanosecond
	})
	insertAudit(t, pool, 4, 0)
	drainEach(t, relay, []recordSink{a, b}, 4)

	n, err := relay.Checkpoint(ctx)
	if err != nil || n != 2 {
		t.Fatalf("checkpoint pass: %d, %v; want one per sink", n, err)
	}
	for _, sink := range []*keepingSink{a, b} {
		cps := sink.checkpoints()
		if len(cps) != 1 {
			t.Fatalf("sink %s: %d checkpoints", sink.name, len(cps))
		}
		cp := cps[0]
		d := cp.Details.(CheckpointDetails)
		if cp.Source != SourceAdminAudit || d.Partition != "0" || cp.DeliverySeq == nil || *cp.DeliverySeq != 5 ||
			d.DeliverySeqHigh == nil || *d.DeliverySeqHigh != 4 || d.Length == nil || d.HeadHash == "" {
			t.Fatalf("sink %s checkpoint: %+v %+v", sink.name, cp, d)
		}
		if err := VerifyCheckpoint(published, cp, d); err != nil {
			t.Fatalf("sink %s: %v", sink.name, err)
		}
	}

	// Unchanged: nothing more. A new row: the next checkpoint follows it.
	if n, err := relay.Checkpoint(ctx); err != nil || n != 0 {
		t.Fatalf("unchanged pass: %d, %v", n, err)
	}
	insertAudit(t, pool, 1, 0)
	drainEach(t, relay, []recordSink{a, b}, 1)
	// A break in chain_status: recorded by the chain check of E4.8a.
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.audit_export_chain_state (stream, partition_key, broken_since_sequence, reason, signal_event_id)
VALUES ($1, '0', 2, 'link_mismatch', 'test-break') ON CONFLICT DO NOTHING`, StreamAdminAudit); err != nil {
		t.Fatal(err)
	}
	if n, err := relay.Checkpoint(ctx); err != nil || n != 2 {
		t.Fatalf("second pass: %d, %v", n, err)
	}
	last := a.checkpoints()[1]
	if d := last.Details.(CheckpointDetails); *last.DeliverySeq != 7 || *d.DeliverySeqHigh != 6 || d.ChainStatus != ChainStatusBrokenSince+"2" {
		t.Fatalf("second checkpoint: seq %d, %+v", *last.DeliverySeq, d)
	}

	// Never filtered: a filter that admits nothing of this stream (another
	// source, another project) still admits every checkpoint, chain status
	// included, while it refuses the stream's own events.
	narrow := Filter{Sources: []Source{SourceSecuritySignal}, Projects: []objectids.ProjectID{objectids.V4FromTestNumber[objectids.ProjectID](999)}}
	for _, e := range a.all() {
		if admitted := narrow.Admits(e); admitted != (e.EventType == EventTypeCheckpoint) {
			t.Fatalf("filter admits %s %s: %v", e.EventType, e.Ref(), admitted)
		}
	}

	// The receiver's script: sink a is complete; sink b with one event
	// withheld has a gap.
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
	complete := filepath.Join(dir, "a.ndjson")
	writeNDJSON(t, complete, a.all())
	if out, err := exec.Command(node, script, "--keys", keyFile, "--chain-links", complete).CombinedOutput(); err != nil {
		t.Fatalf("complete delivery: %v\n%s", err, out)
	}
	withheld := b.all()
	withheld = append(withheld[:1], withheld[2:]...)
	partial := filepath.Join(dir, "b.ndjson")
	writeNDJSON(t, partial, withheld)
	out, err := exec.Command(node, script, "--keys", keyFile, partial).CombinedOutput()
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 || !strings.Contains(string(out), "withheld_range") {
		t.Fatalf("withheld event: %v\n%s", err, out)
	}
}

// ADR-0068: across the switch the admin audit stream's checkpoint names the
// chain the cursor's last event is in, with that chain's length and head, the
// chain check anchors there (no false break at the join), and the receiver's
// script over what the server sent finds both chains complete.
func TestAdminCheckpointFollowsTheChainAcrossTheSwitch(t *testing.T) {
	pool := newPreSwitchExportPool(t)
	ctx := context.Background()
	const nilGUID = "00000000-0000-0000-0000-000000000000"
	signer := testCheckpointSigner()
	published, _ := signer.PublicKeys()
	a := &keepingSink{name: "cp_switch"}
	relay := newRelay(t, pool, a, func(c *AuditEventsConfig) {
		c.Sinks = []Sink{a}
		c.FromBeginning = true
		c.BatchSize = 50
		c.Chain.Signer = signer
		c.CheckpointInterval = time.Nanosecond
	})
	insertAudit(t, pool, 3, 0)
	drainEach(t, relay, []recordSink{a}, 3)
	if n, err := relay.Checkpoint(ctx); err != nil || n != 1 {
		t.Fatalf("checkpoint before the switch: %d, %v", n, err)
	}

	// What the switch does to the chain: '0' is closed to the nil GUID, whose
	// head starts at the hash of the last row of '0'.
	for _, statement := range []string{
		`UPDATE elitea_runtime.audit_events_chain_heads SET closed_to = '` + nilGUID + `' WHERE partition_key = '0'`,
		`INSERT INTO elitea_runtime.audit_events_chain_heads (partition_key, last_hash, pruned_hash)
SELECT '` + nilGUID + `', last_hash, last_hash FROM elitea_runtime.audit_events_chain_heads WHERE partition_key = '0'`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	insertAudit(t, pool, 2, 0)
	drainEach(t, relay, []recordSink{a}, 2)
	if n, err := relay.Checkpoint(ctx); err != nil || n != 1 {
		t.Fatalf("checkpoint after the switch: %d, %v", n, err)
	}
	cps := a.checkpoints()
	first, second := cps[0].Details.(CheckpointDetails), cps[len(cps)-1].Details.(CheckpointDetails)
	if first.Partition != "0" || second.Partition != nilGUID || second.Length == nil || *second.Length != 2 {
		t.Fatalf("checkpoints name %q then %q (length %v), want '0' then the nil GUID with length 2", first.Partition, second.Partition, second.Length)
	}
	if err := VerifyCheckpoint(published, cps[len(cps)-1], second); err != nil {
		t.Fatalf("the checkpoint after the switch: %v", err)
	}
	var broken int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.audit_export_chain_state WHERE stream = $1`, StreamAdminAudit).Scan(&broken); err != nil || broken != 0 {
		t.Fatalf("the chain check recorded %d breaks at the join: %v", broken, err)
	}
	for _, e := range a.all() {
		if e.EventType != EventTypeCheckpoint && e.Chain == nil {
			t.Fatalf("event %s has no chain", e.Ref())
		}
	}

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
	file := filepath.Join(dir, "a.ndjson")
	writeNDJSON(t, file, a.all())
	if out, err := exec.Command(node, script, "--keys", keyFile, "--chain-links", file).CombinedOutput(); err != nil {
		t.Fatalf("the receiver over what the server sent across the switch: %v\n%s", err, out)
	}
}

func TestAMissingCheckpointKeyRaisesOneDropAndExportGoesOn(t *testing.T) {
	pool := newExportPool(t)
	ctx := context.Background()
	sink := &keepingSink{name: "cp_missing"}
	var drops []int64
	relay := newRelay(t, pool, sink, func(c *AuditEventsConfig) {
		c.FromBeginning = true
		c.Chain.Signer = fixedSigner{missing: true}
		c.Chain.Dropped = func(_ context.Context, _ pgx.Tx, _ string, count int64, _, _ time.Time) error {
			drops = append(drops, count)
			return nil
		}
		c.CheckpointInterval = time.Nanosecond
	})
	insertAudit(t, pool, 2, 0)
	drainUntil(t, relay, 2)
	for range 2 {
		if n, err := relay.Checkpoint(ctx); err != nil || n != 0 {
			t.Fatalf("pass without a key: %d, %v", n, err)
		}
	}
	if len(drops) != 1 || drops[0] != 1 {
		t.Fatalf("platform.signal_dropped raises %v, want one for one checkpoint", drops)
	}
	insertAudit(t, pool, 1, 0)
	if got := drainUntil(t, relay, 1); got != 1 || len(sink.checkpoints()) != 0 {
		t.Fatalf("export after the drop: %d events, %d checkpoints", got, len(sink.checkpoints()))
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.audit_export_checkpoints`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("checkpoint rows %d, %v; want none", rows, err)
	}
}

func writeJSON(t *testing.T, path string, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeNDJSON(t *testing.T, path string, events []Event) {
	t.Helper()
	var out []byte
	for _, e := range events {
		raw, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		out = append(append(out, raw...), '\n')
	}
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatal(err)
	}
}

func publicPEM(t *testing.T, key ed25519.PublicKey) string {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}
