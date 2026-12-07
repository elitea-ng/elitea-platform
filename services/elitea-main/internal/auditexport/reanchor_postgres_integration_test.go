package auditexport

// The chain re-anchor against a real PostgreSQL (ADR-0058 section 6, story
// E4.15a, issue 2571): after a planted admin_audit break, a re-anchor writes
// one signed link row with the acknowledger's surrogate, raises
// platform.control_disabled (change chain_reanchored) in the same
// transaction, the next pass sends a chain.link event to every sink ahead of
// the batch with its own delivery_seq, events after the acknowledged
// position carry no chain.status, and a new break after it raises and marks
// again. A missing key refuses and writes nothing.

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

func reanchorUser(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(),
		`INSERT INTO public.auth_core__user (email, name) VALUES ('anchor@example.test', 'anchor') RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func countRows(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func linksOf(sink *keepingSink) []Event {
	var out []Event
	for _, e := range sink.all() {
		if e.EventType == EventTypeChainLink {
			out = append(out, e)
		}
	}
	return out
}

func TestReanchorSignsALinkAndStopsMarkingAfterTheAcknowledgedPosition(t *testing.T) {
	signaltest.Install(t)
	pool := newExportPool(t)
	ctx := context.Background()
	user := reanchorUser(t, pool)

	ids := insertAudit(t, pool, 6, 0)
	planted := chainSeqOf(t, pool, ids[3])
	asReplica(t, pool, `UPDATE elitea_runtime.audit_events_chain SET prev_hash = $1 WHERE audit_id = $2`, wrongHash, ids[3])

	raises := &chainRaises{}
	check := raises.check(t)
	signer := testCheckpointSigner()
	check.Signer = signer
	one, two := &keepingSink{name: "one"}, &keepingSink{name: "two"}
	relay := newRelay(t, pool, one, func(c *AuditEventsConfig) {
		c.Sinks, c.FromBeginning, c.Chain, c.CheckpointInterval = []Sink{one, two}, true, check, -1
	})
	drainUntil(t, relay, 6)
	if len(raises.all()) != 1 {
		t.Fatalf("%d raises before the re-anchor", len(raises.all()))
	}

	// A missing key refuses and writes nothing; so does a missing reason.
	recorder := &recordingAudit{}
	svc := &ReanchorService{DB: pool, Signer: fixedSigner{missing: true}, AdminAudit: recorder}
	ack := chainSeqOf(t, pool, ids[5])
	req := ReanchorRequest{Stream: StreamAdminAudit, Partition: "0", AcknowledgedSequence: ack, Reason: "restored from backup", ActorUserID: user}
	noReason := req
	noReason.Reason = " "
	if _, err := svc.Reanchor(ctx, noReason); !errors.Is(err, ErrReanchorReasonRequired) {
		t.Fatalf("no reason: %v", err)
	}
	if _, err := svc.Reanchor(ctx, req); !errors.Is(err, ErrReanchorKeyMissing) {
		t.Fatalf("missing key: %v", err)
	}
	if n := countRows(t, pool, `SELECT count(*) FROM elitea_runtime.audit_chain_links`); n != 0 {
		t.Fatalf("a refused re-anchor wrote %d links", n)
	}
	// No open break on another partition.
	other := req
	other.Partition = "9"
	if _, err := svc.Reanchor(ctx, other); !errors.Is(err, ErrReanchorNoOpenBreak) {
		t.Fatalf("a partition with no break: %v", err)
	}
	// Out of range: before the break, or past the head.
	svc.Signer = signer
	for _, at := range []int64{planted - 1, ack + 1} {
		bad := req
		bad.AcknowledgedSequence = at
		if _, err := svc.Reanchor(ctx, bad); !errors.Is(err, ErrReanchorOutOfRange) {
			t.Fatalf("acknowledging %d: %v", at, err)
		}
	}

	link, err := svc.Reanchor(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if link.BreakSequence != planted || link.AcknowledgedAtSequence != ack || link.KeyID != signer.id {
		t.Fatalf("link %+v", link)
	}
	// One link, the acknowledger a surrogate (never the user id), the state
	// row acknowledged, and one platform.control_disabled in the same
	// transaction.
	if n := countRows(t, pool, `
SELECT count(*) FROM elitea_runtime.audit_chain_links l
  JOIN elitea_runtime.security_signal_subjects s ON s.surrogate = l.acknowledged_by_surrogate
 WHERE s.user_id = $1`, user); n != 1 {
		t.Fatalf("%d links name the acknowledger's surrogate", n)
	}
	if n := countRows(t, pool, `SELECT count(*) FROM elitea_runtime.audit_export_chain_state
	 WHERE stream = 'admin_audit' AND acknowledged_at_sequence = $1 AND link_id = $2`, ack, link.ID); n != 1 {
		t.Fatal("the break is not acknowledged")
	}
	disabled := signaltest.SignalsOf(t, pool, securitysignal.TypeControlDisabled)
	if len(disabled) != 1 {
		t.Fatalf("%d platform.control_disabled, want 1", len(disabled))
	}
	if got, _ := disabled[0].Label("change"); got != securitysignal.ChangeChainReanchored {
		t.Fatalf("change label %q", got)
	}
	// A floor type: a filter that excludes everything still admits it.
	if !securitysignal.IsFloorType(securitysignal.TypeControlDisabled) {
		t.Fatal("platform.control_disabled is not a floor type")
	}
	// The admin audit trail holds the re-anchor with its reason.
	if rows := recorder.all(); len(rows) != 1 || !strings.Contains(rows[0].Action, "restored from backup") ||
		rows[0].EntityType != "audit_export_chain" {
		t.Fatalf("admin audit rows %+v", rows)
	}
	// A second re-anchor of the same break: no open break.
	if _, err := svc.Reanchor(ctx, req); !errors.Is(err, ErrReanchorNoOpenBreak) {
		t.Fatalf("again: %v", err)
	}

	// The next pass sends the link alone (no new row), with delivery_seq,
	// and it verifies.
	before := len(one.all())
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	for _, sink := range []*keepingSink{one, two} {
		links := linksOf(sink)
		if len(links) != 1 || links[0].DeliverySeq == nil {
			t.Fatalf("sink %s received %d links", sink.name, len(links))
		}
		d := links[0].Details.(ChainLinkDetails)
		public, _ := signer.PublicKeys()
		if err := VerifyLink(public, links[0], d); err != nil {
			t.Fatalf("sink %s: the link does not verify: %v", sink.name, err)
		}
		if d.AcknowledgedBy != strconv.FormatInt(user, 10) || d.BreakSequence != planted || d.AcknowledgedAtSequence != ack {
			t.Fatalf("sink %s: link details %+v", sink.name, d)
		}
	}
	if got := len(one.all()) - before; got != 1 {
		t.Fatalf("the pass after the re-anchor sent %d events, want the link", got)
	}
	// Re-sent never: the cursor moved past it.
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if len(linksOf(one)) != 1 {
		t.Fatal("the link was sent twice")
	}

	// Rows after the acknowledged position carry no status (and the ones
	// up to it kept the mark).
	insertAudit(t, pool, 2, 0)
	drainUntil(t, relay, 2)
	for _, e := range one.all() {
		if e.Chain == nil {
			continue
		}
		seq := e.Chain.Sequence
		want := ""
		if seq >= planted && seq <= ack {
			want = ChainStatusBrokenSince + strconv.FormatInt(planted, 10)
		}
		if e.Chain.Status != want {
			t.Fatalf("sequence %d carries %q, want %q", seq, e.Chain.Status, want)
		}
	}

	// A new break after the re-anchor raises and marks again.
	newer := insertAudit(t, pool, 3, 0)
	second := chainSeqOf(t, pool, newer[1])
	asReplica(t, pool, `UPDATE elitea_runtime.audit_events_chain SET prev_hash = $1 WHERE audit_id = $2`, wrongHash, newer[1])
	drainUntil(t, relay, 3)
	if len(raises.all()) != 2 {
		t.Fatalf("%d raises after a new break, want 2", len(raises.all()))
	}
	if n := countRows(t, pool, `SELECT count(*) FROM elitea_runtime.audit_export_chain_state
	 WHERE stream = 'admin_audit' AND status = 'broken' AND acknowledged_at_sequence IS NULL`); n != 1 {
		t.Fatalf("%d open breaks after the new break, want 1", n)
	}
	for _, e := range one.all() {
		if e.Chain != nil && e.Chain.Sequence >= second &&
			e.Chain.Status != ChainStatusBrokenSince+strconv.FormatInt(second, 10) {
			t.Fatalf("sequence %d after the new break carries %q", e.Chain.Sequence, e.Chain.Status)
		}
	}
}

// recordingAudit keeps the admin audit rows a service records.
type recordingAudit struct {
	mu   sync.Mutex
	rows []audit.Event
}

func (r *recordingAudit) Record(_ context.Context, e audit.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rows = append(r.rows, e)
}

func (r *recordingAudit) all() []audit.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]audit.Event(nil), r.rows...)
}
