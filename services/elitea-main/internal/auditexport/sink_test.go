package auditexport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

type recordingSink struct {
	name string
	got  []string
	err  error
}

func (r *recordingSink) Name() string { return r.name }
func (r *recordingSink) Send(_ context.Context, events []Event) error {
	if r.err != nil {
		return r.err
	}
	for _, e := range events {
		r.got = append(r.got, e.Ref())
	}
	return nil
}

func TestSecurityExporterDeadLettersAnUndecodableRecordAloneAndSendsTheRest(t *testing.T) {
	first := securityRecord(t, securityaudit.TypeGrantChanged, nil)
	first.Seq = 1
	broken := securityRecord(t, securityaudit.TypeGrantChanged, nil)
	broken.Seq, broken.EventID, broken.Event = 2, "evt-broken", []byte(`{"truncated":`)
	last := securityRecord(t, securityaudit.TypeGrantChanged, nil)
	last.Seq = 3

	sink := &recordingSink{name: "webhook"}
	store := &memoryDeadLetters{}
	metrics := NewMetrics()
	metrics.RegisterDecodeFailures()
	exporter := SecurityExporter{Sink: sink, DeadLetters: store, Metrics: metrics, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}

	if err := exporter.Export(context.Background(), []securityaudit.Record{first, broken, last}); err != nil {
		t.Fatalf("an undecodable record must not block the stream: %v", err)
	}
	if strings.Join(sink.got, ",") != "security_audit:1,security_audit:3" {
		t.Fatalf("sent = %v; the decodable neighbours must be sent", sink.got)
	}
	if len(store.records) != 1 || store.records[0] != "decode/security_audit:2/1" {
		t.Fatalf("dead letters = %v", store.records)
	}
	if got := metrics.DeadLettered(DecodeSinkName, SourceSecurityAudit); got != 1 {
		t.Fatalf("decode dead letters metric = %d", got)
	}
	var text strings.Builder
	_ = metrics.WriteText(&text)
	if strings.Contains(text.String(), `elitea_audit_export_delivered_total{sink="decode"`) {
		t.Fatal("the decode label is a dead-letter series only")
	}

	// The dead-letter body keeps the stored bytes for the operator.
	body, err := json.Marshal(undecodableEvent(broken))
	if err != nil || !strings.Contains(string(body), `"stored_event":"{\"truncated\":"`) {
		t.Fatalf("dead-letter body = %s, %v", body, err)
	}
}

func TestSecurityExporterKeepsTheBatchWhenTheDeadLetterCannotBeRecorded(t *testing.T) {
	broken := securityRecord(t, securityaudit.TypeGrantChanged, nil)
	broken.Event = []byte(`nope`)
	sink := &recordingSink{name: "webhook"}
	exporter := SecurityExporter{Sink: sink, DeadLetters: &memoryDeadLetters{fail: true}}
	if err := exporter.Export(context.Background(), []securityaudit.Record{broken}); err == nil {
		t.Fatal("acknowledged a record whose dead letter was not recorded")
	}
	if len(sink.got) != 0 {
		t.Fatal("sent before the decision was recorded")
	}
}

func TestSecurityExporterAllUndecodableSendsNothing(t *testing.T) {
	broken := securityRecord(t, securityaudit.TypeGrantChanged, nil)
	broken.Event = []byte(`{}`)
	sink := &recordingSink{name: "webhook", err: errors.New("must not be called")}
	exporter := SecurityExporter{Sink: sink, DeadLetters: &memoryDeadLetters{}}
	if err := exporter.Export(context.Background(), []securityaudit.Record{broken}); err != nil {
		t.Fatal(err)
	}
}

func TestSettledCount(t *testing.T) {
	base := errors.New("down")
	for _, tc := range []struct {
		err  error
		n    int
		want int
	}{
		{nil, 5, 5},
		{base, 5, 0},
		{withSettled(3, base), 5, 3},
		{fmt.Errorf("wrapped: %w", withSettled(2, base)), 5, 2},
		{withSettled(9, base), 5, 5},
		{withSettled(0, base), 5, 0},
		{withSettled(2, withSettled(4, base)), 5, 2},
	} {
		if got := settledCount(tc.err, tc.n); got != tc.want {
			t.Fatalf("settledCount(%v, %d) = %d, want %d", tc.err, tc.n, got, tc.want)
		}
	}
	if !errors.Is(withSettled(2, base), base) {
		t.Fatal("a partial error must unwrap to its cause")
	}
}

func TestFanoutDoesNotReportAPartialDeliveryAsSettled(t *testing.T) {
	partial := &recordingSink{name: "a", err: withSettled(2, errors.New("down"))}
	err := Fanout{partial}.Send(context.Background(), testEvents(3, 1))
	if err == nil || settledCount(err, 3) != 0 {
		t.Fatalf("err = %v; one sink's partial delivery is no acknowledgement for the fan-out", err)
	}
}

func TestRefMemoForgetsTheOldestFirst(t *testing.T) {
	m := newRefMemo(2)
	m.add("a")
	m.add("b")
	m.add("a") // already present: no slot used
	m.add("c")
	if m.has("a") || !m.has("b") || !m.has("c") {
		t.Fatalf("memo = %v", m.set)
	}
}

// TestSinkTypeMatchesTheMigrationSeed keeps sinkType and the two CASE
// expressions with which migration 0305 seeds sink records equal.
func TestSinkTypeMatchesTheMigrationSeed(t *testing.T) {
	body, err := fs.ReadFile(platformmigrations.Files, "shared/0305_audit_export_sink_records.sql")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`CASE [a-z]+\.sink WHEN 'otlp' THEN 'otlp' WHEN 'decode' THEN 'internal' ELSE 'webhook' END`)
	if n := len(re.FindAllString(string(body), -1)); n != 2 || strings.Count(string(body), "CASE ") != 2 {
		t.Fatalf("0305 seeds types with %d expressions of the expected mapping; update sinkType and this test together", n)
	}
	for name, want := range map[string]string{"otlp": "otlp", DecodeSinkName: "internal", "webhook": "webhook", "other": "webhook"} {
		if got := sinkType(name); got != want {
			t.Errorf("sinkType(%q) = %q, want %q (the 0305 mapping)", name, got, want)
		}
	}
}

// The memo and the webhook delivery id tell a re-stamped event apart: a batch
// re-sent with new delivery_seq values after a lost counter race reaches the
// receiver again (E11.2b, issue 2711).
func TestMemoAndBatchKeyFollowTheDeliverySeq(t *testing.T) {
	one, two := int64(1), int64(2)
	first := Event{EventID: "e1", ref: "admin_audit:1", DeliverySeq: &one}
	again := first
	again.DeliverySeq = &two
	if memoKey(first) == memoKey(again) {
		t.Fatal("memo key ignores the delivery_seq")
	}
	if batchKey([]Event{first}) == batchKey([]Event{again}) {
		t.Fatal("webhook delivery id ignores the delivery_seq")
	}
	retry := first
	retry.DeliverySeq = &one
	if batchKey([]Event{first}) != batchKey([]Event{retry}) {
		t.Fatal("webhook delivery id is not stable for a retry")
	}
	inner := &sendCounter{}
	sink := Wrap(inner, PipelineConfig{})
	for _, e := range []Event{first, first, again} {
		if err := sink.Send(context.Background(), []Event{e}); err != nil {
			t.Fatal(err)
		}
	}
	if inner.n != 2 {
		t.Fatalf("receiver got %d sends; want 2 (a retry of the same value is not resent, a new value is)", inner.n)
	}
	unstamped := Event{EventID: "e2", ref: "security_audit:1"}
	if memoKey(unstamped) != "security_audit:1" {
		t.Fatalf("memo key of an unstamped event = %q", memoKey(unstamped))
	}
}

type sendCounter struct{ n int }

func (*sendCounter) Name() string { return "counting" }
func (c *sendCounter) Send(context.Context, []Event) error {
	c.n++
	return nil
}

// Every source the relays export maps to a relay stream, and every such
// stream is in Streams, the list whose dead-letter classes the integration
// test checks (issue 2483).
func TestEverySourceStreamIsARelayStream(t *testing.T) {
	for source, stream := range sourceStreams {
		if !slices.Contains(Streams, stream) {
			t.Errorf("source %s maps to stream %q, which is not in Streams", source, stream)
		}
		if StreamOf(source) != stream {
			t.Errorf("StreamOf(%s) = %q", source, StreamOf(source))
		}
	}
	for _, stream := range Streams {
		found := false
		for _, s := range sourceStreams {
			found = found || s == stream
		}
		if !found {
			t.Errorf("stream %q carries no source", stream)
		}
	}
}

// seqDeadLetters records the delivery_seq each dead letter was stored with.
type seqDeadLetters struct{ seqs []int64 }

func (s *seqDeadLetters) RecordDeadLetters(_ context.Context, _ string, events []Event, _ string, _ int) error {
	for _, e := range events {
		s.seqs = append(s.seqs, *e.DeliverySeq)
	}
	return nil
}

// refusingAll refuses every event permanently and counts the offers.
type refusingAll struct{ offers int }

func (*refusingAll) Name() string { return "refusing" }
func (r *refusingAll) Send(_ context.Context, events []Event) error {
	r.offers += len(events)
	return &PermanentError{Err: errors.New("422"), Events: events[:1]}
}

// A dead-lettered event that comes back re-stamped (its batch lost a counter
// race) is not offered to the receiver again; its dead letter is recorded
// again with the new value, so the stored envelope names the gap the
// receiver sees (review of #3255).
func TestARestampedDeadLetterIsReRecordedNotResent(t *testing.T) {
	five, eight := int64(5), int64(8)
	first := Event{EventID: "e1", ref: "admin_audit:7", DeliverySeq: &five}
	again := first
	again.DeliverySeq = &eight
	inner := &refusingAll{}
	store := &seqDeadLetters{}
	sink := Wrap(inner, PipelineConfig{DeadLetters: store, MaxPermanentAttempts: 1})
	if err := sink.Send(context.Background(), []Event{first}); err != nil {
		t.Fatal(err)
	}
	if err := sink.Send(context.Background(), []Event{again}); err != nil {
		t.Fatal(err)
	}
	if inner.offers != 1 {
		t.Fatalf("the receiver was offered the dead-lettered event %d times, want 1", inner.offers)
	}
	if !slices.Equal(store.seqs, []int64{5, 8}) {
		t.Fatalf("dead letter recorded with %v, want [5 8]", store.seqs)
	}
}
