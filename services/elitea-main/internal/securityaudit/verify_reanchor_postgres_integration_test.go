package securityaudit

// The security audit verifier resumes from a chain re-anchor (ADR-0058
// E4.15b, issue 2665) against a real PostgreSQL: after a planted break and a
// signed link the walk passes from the link and lists the acknowledged
// break, the CLI prints it and exits 0; a second break after it still
// fails; a forged link, or one that names another sequence, fails. Runs
// when ELITEA_TEST_DATABASE_URL is set.

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/chainlink"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/chainlink/chainlinktest"
)

// poolConn hands the CLI the test pool, which it must not close.
type poolConn struct {
	Querier
	rowQuerier
}

func (poolConn) Close(context.Context) error { return nil }

func TestIntegrationVerifyResumesFromAReanchor(t *testing.T) {
	pool := newOutboxPool(t, 4)
	ctx := context.Background()
	appender := integrationAppender(t)
	for range 10 {
		if err := appendOne(ctx, pool, appender, 6, "reanchor"); err != nil {
			t.Fatal(err)
		}
	}
	tamper := func(seq int) {
		t.Helper()
		if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.security_audit_outbox
		   SET event = jsonb_set(event, '{data,effect}', '"allow"') WHERE partition_key = '6' AND partition_seq = $1`, seq); err != nil {
			t.Fatal(err)
		}
	}
	verify := func(keys chainlink.KeySource) VerifyReport {
		t.Helper()
		report, err := VerifyAcknowledging(ctx, pool, SourceOutbox, 6, 1, keys)
		if err != nil {
			t.Fatal(err)
		}
		return report
	}
	clear := func() {
		t.Helper()
		if _, err := pool.Exec(ctx, `DELETE FROM elitea_runtime.audit_chain_links`); err != nil {
			t.Fatal(err)
		}
	}
	keys := chainlinktest.NewKeys(t)
	link := func(brk, ack int64, forge bool) int64 {
		return keys.Plant(t, pool, chainlinktest.Link{Stream: chainlink.StreamSecurityAudit, Partition: "6",
			Break: chainlink.Position{Sequence: brk}, Ack: chainlink.Position{Sequence: ack}, Forge: forge})
	}
	tamper(4)
	if r := verify(keys); r.Break == nil || r.Break.PartitionSeq != 4 {
		t.Fatalf("before the re-anchor: %+v", r.Break)
	}
	link(5, 6, false)
	if r := verify(keys); r.Break == nil || r.Break.PartitionSeq != 4 || len(r.Acknowledged) != 0 {
		t.Fatalf("a link of another sequence: %+v", r)
	}
	clear()
	link(4, 5, true)
	if r := verify(keys); r.Break == nil || !strings.Contains(r.Break.Reason, "does not verify") {
		t.Fatalf("a forged link: %+v", r.Break)
	}
	clear()
	id := link(4, 5, false)
	r := verify(keys)
	if r.Break != nil || r.Checked != 8 || len(r.Acknowledged) != 1 || r.Acknowledged[0].LinkID != id {
		t.Fatalf("after the re-anchor: %+v %+v", r, r.Break)
	}
	if r := verify(nil); r.Break == nil || r.Break.PartitionSeq != 4 {
		t.Fatalf("without the key: %+v", r.Break)
	}
	// The verify CLI on the durable store: the relay stores the rows,
	// then the CLI prints the acknowledged break and passes.
	relay, err := NewRelay(pool, RelayConfig{BacklogAlertThreshold: 100, Logger: quietLogger()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	connect := func(context.Context, string) (VerifyDB, error) { return poolConn{pool, pool}, nil }
	lookup := envLookup(map[string]string{"DATABASE_URL": "postgres://ignored"})
	var stdout, stderr bytes.Buffer
	if code := runVerify(ctx, []string{"--tenant", "6"}, lookup, &stdout, &stderr, connect, keys); code != VerifyExitOK ||
		!strings.Contains(stdout.String(), "acknowledged break at partition_seq 4: re-anchored at partition_seq 5") {
		t.Fatalf("CLI exit %d: %s %s", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	if code := runVerify(ctx, []string{"--tenant", "6"}, lookup, &stdout, &stderr, connect, nil); code != VerifyExitBroken {
		t.Fatalf("CLI without the key: exit %d: %s", code, stdout.String())
	}

	// A second, unacknowledged break after the link still fails.
	tamper(8)
	if r := verify(keys); r.Break == nil || r.Break.PartitionSeq != 8 || len(r.Acknowledged) != 1 {
		t.Fatalf("a second break: %+v", r.Break)
	}
}
