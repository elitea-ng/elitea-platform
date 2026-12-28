package securitysignal

// The scheduled chain verifier honours a chain re-anchor (ADR-0058 E4.15b,
// issue 2665, and the input from E3.12, issue 2386): after a break is
// acknowledged with a signed link no pass raises platform.chain_broken for
// it, in full or by the newest rows, while a second, unacknowledged break
// after it still raises; a forged link, or one that names another
// sequence, leaves the break raising. Runs when ELITEA_TEST_DATABASE_URL is
// set.

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/chainlink"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/chainlink/chainlinktest"
)

// passesWith runs one pass in each hour of a day with keys and answers the
// breaks each found.
func passesWith(t *testing.T, pool *pgxpool.Pool, keys LinkKeySource) []int {
	t.Helper()
	day := time.Date(2026, 12, 9, 0, 5, 0, 0, time.UTC)
	out := make([]int, 0, ChainSliceCount)
	for hour := range ChainSliceCount {
		at := day.Add(time.Duration(hour) * time.Hour)
		v, err := NewChainVerifier(ChainVerifierConfig{
			DB: pool, Keys: keys, Ingester: newTestIngester(), Now: func() time.Time { return at }, Logger: quietChainLogger(),
		})
		if err != nil {
			t.Fatal(err)
		}
		// Every hour checks in full once and by the newest rows otherwise;
		// no record keeps a full check from being due.
		v.State = nil
		p, err := v.Pass(context.Background())
		if err != nil || p.Errors != 0 {
			t.Fatalf("pass at hour %d: %s %v", hour, p, err)
		}
		out = append(out, p.Broken)
	}
	return out
}

func allEqual(got []int, want int) bool {
	for _, n := range got {
		if n != want {
			return false
		}
	}
	return true
}

func clearLinks(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `DELETE FROM elitea_runtime.audit_chain_links`); err != nil {
		t.Fatal(err)
	}
}

func TestAReanchoredBreakStopsAlertingAndANewOneStillAlerts(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	keys := chainlinktest.NewKeys(t)

	// The audit trail chain: ten rows, row 3 changed behind the triggers.
	ids := make([]int64, 10)
	for i := range ids {
		if err := pool.QueryRow(ctx, `
INSERT INTO centry.audit_events (timestamp, event_type, action, duration_ms, is_error)
VALUES (now() AT TIME ZONE 'UTC', 'api', $1, 1.5, false) RETURNING id`, fmt.Sprintf("POST /r/%d", i+1)).Scan(&ids[i]); err != nil {
			t.Fatal(err)
		}
	}
	forge := func(id int64) {
		t.Helper()
		if _, err := pool.Exec(ctx, `
ALTER TABLE centry.audit_events DISABLE TRIGGER audit_events_append_only;
UPDATE centry.audit_events SET action = 'POST /forged' WHERE id = `+fmt.Sprint(id)+`;
ALTER TABLE centry.audit_events ENABLE TRIGGER audit_events_append_only`); err != nil {
			t.Fatal(err)
		}
	}
	var seq3, seq9 int64
	if err := pool.QueryRow(ctx, `SELECT partition_seq FROM elitea_runtime.audit_events_chain WHERE audit_id = $1`, ids[2]).Scan(&seq3); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT partition_seq FROM elitea_runtime.audit_events_chain WHERE audit_id = $1`, ids[8]).Scan(&seq9); err != nil {
		t.Fatal(err)
	}
	forge(ids[2])
	if got := passesWith(t, pool, keys); !allEqual(got, 1) {
		t.Fatalf("before the re-anchor: %v, want one break every hour", got)
	}
	plant := func(brk, ack int64, forged bool) {
		keys.Plant(t, pool, chainlinktest.Link{Stream: chainlink.StreamAdminAudit, Partition: PlatformPartition,
			Break: chainlink.Position{Sequence: brk}, Ack: chainlink.Position{Sequence: ack}, Forge: forged})
	}
	// A forged link, or one of another sequence: still alerting.
	plant(seq3, seq3+1, true)
	if got := passesWith(t, pool, keys); !allEqual(got, 1) {
		t.Fatalf("a forged link: %v", got)
	}
	clearLinks(t, pool)
	plant(seq3+1, seq3+2, false)
	if got := passesWith(t, pool, keys); !allEqual(got, 1) {
		t.Fatalf("a link of another sequence: %v", got)
	}
	clearLinks(t, pool)

	// Acknowledged: no pass raises, in full or by the newest rows.
	plant(seq3, seq3+1, false)
	if got := passesWith(t, pool, keys); !allEqual(got, 0) {
		t.Fatalf("after the re-anchor: %v, want no break", got)
	}
	// Without the key the link cannot be checked: the break raises.
	if got := passesWith(t, pool, nil); !allEqual(got, 1) {
		t.Fatalf("without the key: %v", got)
	}
	// A new break after the acknowledged position still raises.
	forge(ids[8])
	if got := passesWith(t, pool, keys); !allEqual(got, 1) {
		t.Fatalf("a second break: %v, want one break every hour", got)
	}
	if n := chainBreakSignals(t, pool, "chain:audit_trail", fmt.Sprintf("sequence:%d", seq9)); n == 0 {
		t.Fatal("the second break raised no platform.chain_broken at its sequence")
	}
}

func TestAReanchoredSecurityAuditBreakStopsAlerting(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	keys := chainlinktest.NewKeys(t)
	appendSecurityAudit(t, pool, 5, 6)
	if _, err := pool.Exec(ctx, `
ALTER TABLE elitea_identity.security_audit_events DISABLE TRIGGER security_audit_events_append_only;
UPDATE elitea_identity.security_audit_events SET event = jsonb_set(event, '{data,effect}', '"allow"')
 WHERE partition_key = '5' AND partition_seq = 4;
ALTER TABLE elitea_identity.security_audit_events ENABLE TRIGGER security_audit_events_append_only`); err != nil {
		t.Fatal(err)
	}
	if got := passesWith(t, pool, keys); !allEqual(got, 1) {
		t.Fatalf("before the re-anchor: %v", got)
	}
	keys.Plant(t, pool, chainlinktest.Link{Stream: chainlink.StreamSecurityAudit, Partition: "5",
		Break: chainlink.Position{Sequence: 4}, Ack: chainlink.Position{Sequence: 4}})
	if got := passesWith(t, pool, keys); !allEqual(got, 0) {
		t.Fatalf("after the re-anchor: %v", got)
	}
}

func TestAReanchoredLedgerBreakStopsAlerting(t *testing.T) {
	pool := newLedgerPool(t, 4)
	keys := chainlinktest.NewKeys(t)
	now := time.Now().UTC()
	var rows []Row
	for n := 1; n <= 8; n++ {
		rows = append(rows, appendAt(t, pool, 9, n, now))
	}
	asSuperuser(t, pool, `UPDATE elitea_runtime.security_signals SET severity = 'info' WHERE id = $1`, rows[2].ID)
	if got := passesWith(t, pool, keys); !allEqual(got, 1) {
		t.Fatalf("before the re-anchor: %v", got)
	}
	brk := chainlink.Position{Epoch: rows[2].Epoch, Sequence: rows[2].PartitionSeq}
	keys.Plant(t, pool, chainlinktest.Link{Stream: chainlink.StreamSecuritySignals, Partition: "00000000-0000-0000-0000-000000000009",
		Break: brk, Ack: chainlink.Position{Epoch: brk.Epoch, Sequence: brk.Sequence + 1}})
	if got := passesWith(t, pool, keys); !allEqual(got, 0) {
		t.Fatalf("after the re-anchor: %v", got)
	}
	asSuperuser(t, pool, `UPDATE elitea_runtime.security_signals SET severity = 'info' WHERE id = $1`, rows[6].ID)
	if got := passesWith(t, pool, keys); !allEqual(got, 1) {
		t.Fatalf("a second break: %v", got)
	}
}

// A break in a closed epoch acknowledged at a position of the next epoch:
// the full walk resumes in that epoch, and the open epoch's own check
// starts after the acknowledged position, so neither raises; a break after
// it does.
func TestALedgerReanchorAcrossAnEpochStopsAlerting(t *testing.T) {
	pool := newLedgerPool(t, 4)
	keys := chainlinktest.NewKeys(t)
	ctx := context.Background()
	first := appendAt(t, pool, 21, 0, time.Now())
	var rows []Row
	for n := 1; n <= 3; n++ {
		rows = append(rows, appendAt(t, pool, 21, n, first.RecordedAt.Add(time.Duration(n)*time.Second)))
	}
	boundary := EpochBoundary(part("21"), first.RecordedAt)
	var next []Row
	for n := 4; n <= 7; n++ {
		next = append(next, appendAt(t, pool, 21, n, boundary.Add(time.Duration(n)*time.Second)))
	}
	if next[0].Epoch != 2 {
		t.Fatalf("no rotation: %+v", next[0])
	}
	// Epoch 1's row 3 changed, and the epoch-2 link's record of epoch 1
	// no longer matches either; the operator accepts from epoch 2 seq 3.
	asSuperuser(t, pool, `UPDATE elitea_runtime.security_signals SET severity = 'info' WHERE id = $1`, rows[1].ID)
	if got := passesWith(t, pool, keys); allEqual(got, 0) {
		t.Fatalf("before the re-anchor: %v, want a break in the full checks", got)
	}
	ack := chainlink.Position{Epoch: 2, Sequence: next[1].PartitionSeq}
	keys.Plant(t, pool, chainlinktest.Link{Stream: chainlink.StreamSecuritySignals, Partition: "00000000-0000-0000-0000-000000000021",
		Break: chainlink.Position{Epoch: 1, Sequence: rows[1].PartitionSeq}, Ack: ack})
	if got := passesWith(t, pool, keys); !allEqual(got, 0) {
		t.Fatalf("after the re-anchor: %v", got)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	report, err := VerifyPartition(ctx, tx, "00000000-0000-0000-0000-000000000021", keys)
	_ = tx.Rollback(ctx)
	if err != nil || report.Break != nil || len(report.Acknowledged) != 1 || report.Acknowledged[0].Acknowledged != ack {
		t.Fatalf("VerifyPartition: %+v %+v %v", report, report.Break, err)
	}
	asSuperuser(t, pool, `UPDATE elitea_runtime.security_signals SET severity = 'info' WHERE id = $1`, next[3].ID)
	if got := passesWith(t, pool, keys); !allEqual(got, 1) {
		t.Fatalf("a break after the acknowledged position: %v", got)
	}
}
