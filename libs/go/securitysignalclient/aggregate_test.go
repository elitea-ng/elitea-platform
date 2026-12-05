package securitysignalclient

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"time"

	securityv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/security/v1"
)

type recordingReporter struct {
	mu  sync.Mutex
	got []Signal
}

func (r *recordingReporter) Report(s Signal) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, s)
	return true
}

func (r *recordingReporter) signals() []Signal {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Signal(nil), r.got...)
}

// counted is the number of occurrences a reported signal stands for.
func counted(s Signal) int64 {
	if s.Count > 1 {
		return s.Count
	}
	return 1
}

func total(signals []Signal) int64 {
	var n int64
	for _, s := range signals {
		n += counted(s)
	}
	return n
}

// clock is a settable test clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time  { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) set(t time.Time) { c.mu.Lock(); defer c.mu.Unlock(); c.t = t }

var t0 = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

func refused(key string) Signal {
	return Signal{Type: "access.authn_failed", Disposition: "rejected", Labels: []string{"reason:peer_unverified"}, ClientKey: key}
}

func newTestAggregator(t *testing.T, out Reporter, cfg AggregatorConfig) (*Aggregator, *clock) {
	t.Helper()
	c := &clock{t: t0}
	cfg.Now, cfg.Tick = c.now, time.Hour
	a := NewAggregator(out, cfg)
	t.Cleanup(func() { _ = a.Close(context.Background()) })
	return a, c
}

func TestEqualSignalsOfOneSecondBecomeOneSummary(t *testing.T) {
	out := &recordingReporter{}
	a, c := newTestAggregator(t, out, AggregatorConfig{})
	c.set(t0.Add(900 * time.Millisecond)) // the offered times are not ahead of the clock
	for n := range 5 {
		s := refused("203.0.113.9")
		s.OccurredAt = t0.Add(time.Duration(n*100) * time.Millisecond)
		a.Offer(s)
	}
	a.Offer(refused("203.0.113.10")) // another key: its own entry
	c.set(t0.Add(time.Second))
	a.Offer(refused("203.0.113.9")) // the next second hands the first on
	got := out.signals()
	if len(got) != 2 {
		t.Fatalf("%d signals: %+v", len(got), got)
	}
	s := got[0]
	if s.Count != 5 || !s.FirstSeen.Equal(t0) || !s.OccurredAt.Equal(t0.Add(400*time.Millisecond)) ||
		s.ClientKey != "203.0.113.9" || !slices.Equal(s.Labels, []string{"reason:peer_unverified"}) {
		t.Fatalf("summary %+v", s)
	}
	if got[1].Count != 0 || !got[1].FirstSeen.IsZero() || got[1].ClientKey != "203.0.113.10" {
		t.Fatalf("single %+v", got[1])
	}
	a.Flush()
	if got := out.signals(); len(got) != 3 || got[2].ClientKey != "203.0.113.9" || got[2].Count != 0 {
		t.Fatalf("after flush %+v", got)
	}
}

// Two key levels: one /24 gets PrefixKeys keys of its own per reason in a
// second; every further key of it folds into the /24's entry. The counts
// add up to what was offered.
func TestKeysBeyondThePrefixBoundFoldIntoThePrefix(t *testing.T) {
	out := &recordingReporter{}
	a, _ := newTestAggregator(t, out, AggregatorConfig{PrefixKeys: 4})
	for host := 1; host <= 200; host++ {
		a.Offer(refused(fmt.Sprintf("198.51.100.%d", host)))
	}
	for n := range 300 {
		a.Offer(refused(netip.MustParseAddr(fmt.Sprintf("2001:db8:7:%x::1", n)).String()))
	}
	a.Flush()
	got := out.signals()
	var own, prefixes int
	for _, s := range got {
		switch {
		case len(s.Labels) == 2 && s.Labels[0] == LabelAggregationPrefix:
			prefixes++
			if s.ClientKey != "198.51.100.0/24" && s.ClientKey != "2001:db8:7::/48" {
				t.Fatalf("prefix entry key %q", s.ClientKey)
			}
		default:
			own++
		}
	}
	if own != 8 || prefixes != 2 || total(got) != 500 || a.Dropped() != 0 {
		t.Fatalf("own %d prefixes %d total %d dropped %d: %+v", own, prefixes, total(got), a.Dropped(), got)
	}
}

// A flood from many prefixes stays inside the fixed table: at most Size
// entries a second, every further key in its reason's overflow entry, and
// no occurrence lost (one reason never needs more than one overflow place).
func TestAFloodFromManyAddressesStaysBoundedAndLosesNoCount(t *testing.T) {
	out := &recordingReporter{}
	a, _ := newTestAggregator(t, out, AggregatorConfig{Size: MinAggregateSize})
	const offered = 20000
	for n := range offered {
		a.Offer(refused(fmt.Sprintf("10.%d.%d.%d", n/65536%256, n/256%256, n%256)))
	}
	a.Flush()
	got := out.signals()
	if len(got) > MinAggregateSize {
		t.Fatalf("%d entries for one second, table holds %d", len(got), MinAggregateSize)
	}
	overflow := 0
	for _, s := range got {
		if s.Labels[0] == LabelAggregationOverflow {
			overflow++
			if s.ClientKey != "" {
				t.Fatalf("overflow entry keeps a client key %q", s.ClientKey)
			}
		}
	}
	if overflow != 1 || total(got) != offered || a.Dropped() != 0 {
		t.Fatalf("overflow entries %d, total %d, dropped %d", overflow, total(got), a.Dropped())
	}
}

// More reasons than overflow places: what has no place is dropped and
// counted, so reported plus dropped is still what was offered.
func TestATableWithNoPlaceLeftCountsTheDrop(t *testing.T) {
	out := &recordingReporter{}
	var dropped []string
	a, _ := newTestAggregator(t, out, AggregatorConfig{Size: MinAggregateSize, Dropped: func(reason string, n int) {
		for range n {
			dropped = append(dropped, reason)
		}
	}})
	const offered = 5000
	for n := range offered {
		s := refused(fmt.Sprintf("10.0.%d.%d", n/256%256, n%256))
		s.Labels = []string{fmt.Sprintf("rpc:R%d", n%50)}
		a.Offer(s)
	}
	a.Flush()
	got := out.signals()
	if len(got) > MinAggregateSize || total(got)+a.Dropped() != offered || a.Dropped() == 0 ||
		int64(len(dropped)) != a.Dropped() || dropped[0] != ReasonTableFull {
		t.Fatalf("entries %d total %d dropped %d (%v)", len(got), total(got), a.Dropped(), len(dropped))
	}
}

// A key that is not an address has no prefix level; an IPv4-mapped IPv6
// address keys as the IPv4 address, an IPv6 address as its /64 (the forms
// Main's aggregation writes, accepted byte for byte by the report service).
func TestClientKeyForms(t *testing.T) {
	for address, want := range map[string]string{
		"203.0.113.7":          "203.0.113.7",
		"::ffff:203.0.113.7":   "203.0.113.7",
		"2001:db8:1:2:3:4:5:6": "2001:db8:1:2::/64",
	} {
		if got := ClientKeyOf(netip.MustParseAddr(address)); got != want {
			t.Fatalf("ClientKeyOf(%s) = %q, want %q", address, got, want)
		}
	}
	if ClientKeyOf(netip.Addr{}) != "" {
		t.Fatal("an invalid address has a key")
	}
	if key, prefix, ok := clientKeyLevels("2001:db8:1:2::/64"); !ok || key != "2001:db8:1:2::/64" || prefix != "2001:db8:1::/48" {
		t.Fatalf("/64 levels %q %q %v", key, prefix, ok)
	}
	if _, _, ok := clientKeyLevels("spiffe://x"); ok {
		t.Fatal("a non-address key has levels")
	}
}

// Offer never waits for Main: with a service that never answers, 1 000
// offers return at once and the client's queue bounds the rest.
func TestOfferNeverWaitsForMain(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	service := &fakeService{answer: func(ctx context.Context, _ int, _ *securityv1.ReportRequestV1) error {
		select {
		case <-block:
		case <-ctx.Done():
		}
		return ctx.Err()
	}}
	client, err := New(Config{Client: service, QueueSize: 8, CallTimeout: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		_ = client.Close(ctx)
	}()
	a := NewAggregator(client, AggregatorConfig{Tick: time.Millisecond})
	defer func() { _ = a.Close(context.Background()) }()
	started := time.Now()
	for n := range 1000 {
		a.Offer(refused(fmt.Sprintf("10.9.%d.%d", n/256, n%256)))
	}
	a.Flush()
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("1 000 offers took %v", elapsed)
	}
}

// The tick hands a finished second on without a new Offer, and Close hands
// on what is left.
func TestTheTickAndCloseHandOn(t *testing.T) {
	out := &recordingReporter{}
	c := &clock{t: t0}
	a := NewAggregator(out, AggregatorConfig{Now: c.now, Tick: time.Millisecond})
	a.Offer(refused("203.0.113.1"))
	c.set(t0.Add(2 * time.Second))
	deadline := time.Now().Add(5 * time.Second)
	for len(out.signals()) == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if len(out.signals()) != 1 {
		t.Fatal("the tick did not hand the finished second on")
	}
	a.Offer(refused("203.0.113.2"))
	if err := a.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := out.signals(); len(got) != 2 || got[1].ClientKey != "203.0.113.2" {
		t.Fatalf("close: %+v", got)
	}
}

// A time ahead of the clock is taken as now, so it cannot hold the window
// open; Close hands on the table even when its context has ended, and an
// Offer after Close is handed on at once.
func TestAFutureTimeAndALateOfferAreHandedOn(t *testing.T) {
	out := &recordingReporter{}
	a, c := newTestAggregator(t, out, AggregatorConfig{})
	ahead := refused("203.0.113.1")
	ahead.OccurredAt = t0.Add(time.Hour)
	a.Offer(ahead)
	c.set(t0.Add(time.Second))
	a.Offer(refused("203.0.113.2"))
	if got := out.signals(); len(got) != 1 || !got[0].OccurredAt.Equal(t0) {
		t.Fatalf("the future signal held the window: %+v", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = a.Close(ctx)
	if got := out.signals(); len(got) != 2 || got[1].ClientKey != "203.0.113.2" {
		t.Fatalf("close with an ended context lost the table: %+v", got)
	}
	a.Offer(refused("203.0.113.3"))
	if got := out.signals(); len(got) != 3 || got[2].ClientKey != "203.0.113.3" || got[2].Count != 0 {
		t.Fatalf("an offer after close: %+v", got)
	}
}
