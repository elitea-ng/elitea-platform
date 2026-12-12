package auditexport

// The splunk_hec acknowledgement against a real PostgreSQL and the HEC mock
// of exporttest (ADR-0058 E4.7, issue 2394): the cursor holds while the
// acknowledgement is delayed, ack: off moves it on HTTP 200 with no ack
// request, and a relay killed between the read of true and the commit makes
// its successor send the batch again on a new channel after the bound.

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport/exporttest"
)

// hecRelaySink is a splunk_hec sink named splunk whose waits advance the
// shared clock, or end the wait (the Send's deadline) while endWaits is set.
func hecRelaySink(t *testing.T, mock *exporttest.HECReceiver, ack string, clock *hecClock, endWaits *atomic.Bool) *WebhookSink {
	t.Helper()
	sink := newHECSink(t, mock.URL(), HECOptions{Ack: ack, AckTimeout: DefaultAckTimeout}, clock, nil)
	sleep := sink.cfg.Sleep
	sink.cfg.Sleep = func(ctx context.Context, d time.Duration) error {
		if endWaits != nil && endWaits.Load() {
			return context.DeadlineExceeded
		}
		return sleep(ctx, d)
	}
	return sink
}

func ackStateOf(t *testing.T, pool *pgxpool.Pool) []byte {
	t.Helper()
	var state []byte
	if err := pool.QueryRow(context.Background(),
		`SELECT c.ack_state FROM elitea_runtime.audit_export_cursors c
		   JOIN elitea_runtime.audit_export_sinks k ON k.id = c.sink_id
		  WHERE c.stream = $1 AND k.name = 'splunk' AND c.partition_key = ''`, StreamAdminAudit).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

// drainUntilSent drains until the mock has n event requests (the relay
// reads only rows whose transaction is older than every running one).
func drainUntilSent(t *testing.T, relay *AuditEventsRelay, mock *exporttest.HECReceiver, n int) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for mock.EventRequests() < n {
		if _, err := relay.Drain(context.Background()); err != nil {
			t.Fatalf("drain: %v", err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("the mock has %d event requests, want %d", mock.EventRequests(), n)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// In mode required, a delayed acknowledgement holds the cursor; once it is
// seen, the cursor advances and the state is cleared.
func TestHECAckRequiredDelayedAcknowledgementHoldsTheCursor(t *testing.T) {
	pool := newExportPool(t)
	mock := exporttest.NewHECReceiver(t, hecTestToken)
	clock := newHECClock()
	mock.SetClock(clock.Now)
	mock.DelayAcks(30 * time.Second)
	var endWaits atomic.Bool
	endWaits.Store(true)
	relay := newRelay(t, pool, named(hecRelaySink(t, mock, AckRequired, clock, &endWaits), "splunk"), nil)
	_, _ = relay.Drain(context.Background())
	start := cursor(t, pool, "splunk")
	ids := insertAudit(t, pool, 2, 0)

	drainUntilSent(t, relay, mock, 1)
	if got := cursor(t, pool, "splunk"); got != start {
		t.Fatalf("the cursor moved to %+v before the acknowledgement", got)
	}
	if ackStateOf(t, pool) == nil {
		t.Fatal("no ack_state is persisted for the batch in flight")
	}
	// Later passes before the acknowledgement send nothing new.
	for range 3 {
		if _, err := relay.Drain(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if mock.EventRequests() != 1 || cursor(t, pool, "splunk") != start {
		t.Fatalf("event requests %d, cursor %+v", mock.EventRequests(), cursor(t, pool, "splunk"))
	}

	clock.Advance(30 * time.Second)
	if _, err := relay.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := cursor(t, pool, "splunk"); got.id != ids[len(ids)-1] {
		t.Fatalf("cursor %+v, want the last row %d", got, ids[len(ids)-1])
	}
	if ackStateOf(t, pool) != nil {
		t.Fatal("the ack_state was not cleared by the advance")
	}
	if mock.EventRequests() != 1 || len(mock.Channels()) != 1 {
		t.Fatalf("event requests %d, channels %v: the batch was sent again", mock.EventRequests(), mock.Channels())
	}
}

// In mode off, the cursor advances on HTTP 200 and no acknowledgement
// request is sent.
func TestHECAckOffAdvancesOnHTTP200(t *testing.T) {
	pool := newExportPool(t)
	mock := exporttest.NewHECReceiver(t, hecTestToken)
	mock.AckDisabled()
	relay := newRelay(t, pool, named(hecRelaySink(t, mock, AckOff, nil, nil), "splunk"), nil)
	_, _ = relay.Drain(context.Background())
	ids := insertAudit(t, pool, 4, 0)
	if n := drainUntil(t, relay, 4); n != 4 {
		t.Fatalf("drained %d", n)
	}
	if got := cursor(t, pool, "splunk"); got.id != ids[len(ids)-1] {
		t.Fatalf("cursor %+v", got)
	}
	if mock.AckRequests() != 0 {
		t.Fatalf("%d acknowledgement requests with ack: off", mock.AckRequests())
	}
	if ackStateOf(t, pool) != nil {
		t.Fatal("ack: off persisted an ack_state")
	}
}

// killedSink stands for a relay killed between the read of true and the
// cursor commit: the inner Send completed (the mock deleted the status),
// and the result never reaches the record.
type killedSink struct{ Sink }

var errKilled = errors.New("relay killed before the cursor commit")

func (k killedSink) Send(ctx context.Context, events []Event) error {
	if err := k.Sink.Send(ctx, events); err != nil {
		return err
	}
	return errKilled
}

// In mode required, the mock answers true once and the relay is killed
// before the commit: the restarted relay waits for the bound, sends the
// batch again on a new channel, and the cursor then advances. The receiver
// holds every event, the first batch's twice.
func TestHECAckRequiredKilledBeforeTheCommitResendsOnANewChannelAfterTheBound(t *testing.T) {
	pool := newExportPool(t)
	mock := exporttest.NewHECReceiver(t, hecTestToken)
	clock := newHECClock()
	mock.SetClock(clock.Now)
	var endWaits atomic.Bool

	first := newRelay(t, pool, killedSink{named(hecRelaySink(t, mock, AckRequired, clock, &endWaits), "splunk")}, nil)
	_, _ = first.Drain(context.Background())
	ids := insertAudit(t, pool, 5, 0) // batches of 3 (newRelay) and 2
	deadline := time.Now().Add(20 * time.Second)
	for mock.TrueReads() == 0 {
		_, err := first.Drain(context.Background())
		if err != nil && !errors.Is(err, errKilled) {
			t.Fatalf("drain: %v", err)
		}
		if time.Now().After(deadline) {
			t.Fatal("the first relay never read an acknowledgement")
		}
		time.Sleep(50 * time.Millisecond)
	}
	first.Close()
	start := cursor(t, pool, "splunk")
	if ackStateOf(t, pool) == nil || start.id >= ids[0] {
		t.Fatalf("after the kill: cursor %+v, ack_state %s", start, ackStateOf(t, pool))
	}
	channelsBefore := mock.Channels()

	// The restarted relay: its poll finds the status deleted; before the
	// bound it sends nothing new.
	endWaits.Store(true)
	second := newRelay(t, pool, named(hecRelaySink(t, mock, AckRequired, clock, &endWaits), "splunk"), nil)
	if _, err := second.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	if mock.EventRequests() != 1 || cursor(t, pool, "splunk") != start {
		t.Fatalf("before the bound: event requests %d, cursor %+v", mock.EventRequests(), cursor(t, pool, "splunk"))
	}

	// After the bound: sent again on a new channel, acknowledged, and the
	// cursor advances through both batches.
	endWaits.Store(false)
	clock.Advance(DefaultAckTimeout)
	deadline = time.Now().Add(20 * time.Second)
	for cursor(t, pool, "splunk").id != ids[len(ids)-1] {
		if _, err := second.Drain(context.Background()); err != nil {
			t.Fatalf("drain: %v", err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("cursor %+v, want %d", cursor(t, pool, "splunk"), ids[len(ids)-1])
		}
		time.Sleep(50 * time.Millisecond)
	}
	// The relay reads only rows older than every running transaction, so
	// how the five rows split into batches depends on the cluster's load:
	// each batch has its own channel. What must hold: the resend after the
	// bound is on a NEW channel and carries exactly the events of the
	// killed batch, in the same order; no channel is used twice; only the
	// killed batch's events arrive twice.
	byChannel := map[string][]string{}
	var order []string
	for _, e := range mock.Events() {
		if _, seen := byChannel[e.Channel]; !seen {
			order = append(order, e.Channel)
		}
		byChannel[e.Channel] = append(byChannel[e.Channel], e.EventID)
	}
	if len(channelsBefore) != 1 || len(order) < 2 || order[0] != channelsBefore[0] {
		t.Fatalf("channels before %v, after %v", channelsBefore, order)
	}
	killed := byChannel[order[0]]
	if resend := byChannel[order[1]]; !slices.Equal(resend, killed) {
		t.Fatalf("the resend on channel %s carries %v, want the killed batch %v", order[1], resend, killed)
	}
	if channels := mock.Channels(); len(channels) != len(order) {
		t.Fatalf("a channel was used for more than one run of events: %v", channels)
	}
	for _, id := range ids {
		e := FromAuditRow(AuditRow{ID: id})
		want := 1
		if slices.Contains(killed, e.EventID) {
			want = 2
		}
		if n := mock.Delivered(e.EventID); n != want {
			t.Fatalf("row %d delivered %d times, want %d", id, n, want)
		}
	}
	if ackStateOf(t, pool) != nil {
		t.Fatal("the ack_state was not cleared")
	}
}
