package securitysignal

// Pre-authentication aggregation and row caps (ADR-0058 E0.6b, #2630):
// unit tests of the fixed-size table, the two client key levels, the buffer
// path and the in-memory row caps. The database half is
// preauth_postgres_integration_test.go.

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	browserapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/browserauth"
)

// atomicTime is a clock a test moves while the buffer's goroutine reads it.
type atomicTime struct{ ns atomic.Int64 }

func (a *atomicTime) set(t time.Time) { a.ns.Store(t.UnixNano()) }
func (a *atomicTime) get() time.Time  { return time.Unix(0, a.ns.Load()).UTC() }

var preAuthEpoch = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

// preAuthFailure is one refused pre-authentication attempt of a client.
func preAuthFailure(clientKey string, at time.Time) Input {
	return Input{
		EventID: uuid.NewString(), Time: at, Type: TypeDelegationRefused, Disposition: DispositionRejected,
		Actor:  InputActor{Type: "unknown", Role: "subject"},
		Labels: []string{LabelCode + "agent_assertion_invalid"}, API: "mcp.endpoint", ClientKey: clientKey,
		TraceID: fmt.Sprintf("%032x", at.UnixNano()),
	}
}

func newMeteredTable(t *testing.T, cfg PreAuthAggregation) (*preAuthTable, *sdkmetric.ManualReader) {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	return newPreAuthTable(cfg, sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test"), nil), reader
}

func foldCounts(t *testing.T, reader *sdkmetric.ManualReader) map[string]int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	out := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != metricPreAuthFolded {
				continue
			}
			for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
				reason, _ := dp.Attributes.Value("reason")
				out[reason.AsString()] += dp.Value
			}
		}
	}
	return out
}

func TestPreAuthTableHasDefaultsAndBounds(t *testing.T) {
	for _, c := range []struct {
		cfg              PreAuthAggregation
		size, prefixKeys int
	}{
		{PreAuthAggregation{}, DefaultPreAuthTableSize, DefaultPreAuthPrefixKeys},
		{PreAuthAggregation{Size: 1, PrefixKeys: -3}, MinPreAuthTableSize, 1},
		{PreAuthAggregation{Size: 1 << 30, PrefixKeys: 1 << 30}, MaxPreAuthTableSize, MaxPreAuthPrefixKeys},
		{PreAuthAggregation{Size: 300, PrefixKeys: 4}, 300, 4},
	} {
		tbl := newPreAuthTable(c.cfg, nil, nil)
		if tbl.size != c.size || tbl.prefixKeys != c.prefixKeys {
			t.Errorf("%+v: size %d prefix keys %d, want %d %d", c.cfg, tbl.size, tbl.prefixKeys, c.size, c.prefixKeys)
		}
	}
}

// Equal failures of one key in one second are one entry with their count;
// the next second starts a new entry and hands the first one over.
func TestPreAuthTableAggregatesPerKeyPerSecond(t *testing.T) {
	tbl, reader := newMeteredTable(t, PreAuthAggregation{})
	var first Input
	for n := range 500 {
		in := preAuthFailure("203.0.113.7", preAuthEpoch.Add(time.Duration(n)*time.Millisecond))
		if n == 0 {
			first = in
		}
		if due := tbl.add(in, in.Time); len(due) != 0 {
			t.Fatalf("offer %d handed over %d entries inside one second", n, len(due))
		}
	}
	if tbl.len() != 1 {
		t.Fatalf("one key in one second holds %d entries", tbl.len())
	}
	next := preAuthFailure("203.0.113.7", preAuthEpoch.Add(time.Second))
	due := tbl.add(next, next.Time)
	if len(due) != 1 {
		t.Fatalf("the next second handed over %d entries, want 1", len(due))
	}
	e := due[0]
	if e.EventID != first.EventID || e.TraceID != first.TraceID || weight(e) != 500 {
		t.Fatalf("entry: event %s weight %d, want the first signal standing for 500", e.EventID, weight(e))
	}
	if !e.aggregated.first.Equal(preAuthEpoch) || !e.aggregated.last.Equal(preAuthEpoch.Add(499*time.Millisecond)) {
		t.Fatalf("first/last seen %v %v", e.aggregated.first, e.aggregated.last)
	}
	if got := foldCounts(t, reader)[PreAuthFoldKey]; got != 499 {
		t.Fatalf("key folds counted %d, want 499", got)
	}
	// The handed-over entry keeps its count when the table reuses its place.
	for range 10 {
		tbl.add(next, next.Time)
	}
	if weight(e) != 500 {
		t.Fatalf("a handed-over entry changed with the next second: %d", weight(e))
	}
	if all := tbl.takeAll(); len(all) != 1 || weight(all[0]) != 11 {
		t.Fatalf("the second second: %d entries", len(all))
	}
}

// Signals that differ in what is stored are never folded together.
func TestPreAuthTableKeepsDifferentSignalsApart(t *testing.T) {
	tbl := newPreAuthTable(PreAuthAggregation{}, nil, nil)
	base := preAuthFailure("203.0.113.7", preAuthEpoch)
	variants := []func(*Input){
		func(*Input) {},
		func(in *Input) { in.Labels = []string{LabelCode + "agent_assertion_replayed"} },
		func(in *Input) { in.API = "mcp.tools_call" },
		func(in *Input) { in.ClientKey = "203.0.113.8" },
		func(in *Input) { in.AccountIdentifier = "someone@example.test" },
		func(in *Input) { in.ProjectID = objectids.ProjectIDFromTestNumber(uint64(4)) },
		func(in *Input) {
			in.Actor = InputActor{Type: "user", UserID: objectids.UserIDFromTestNumber(9), Role: "subject"}
		},
		func(in *Input) { in.Type = TypeAuthzDenied },
	}
	for _, v := range variants {
		in := base
		in.EventID = uuid.NewString()
		v(&in)
		tbl.add(in, preAuthEpoch)
		in.EventID = uuid.NewString()
		tbl.add(in, preAuthEpoch) // an equal one folds
	}
	all := tbl.takeAll()
	if len(all) != len(variants) {
		t.Fatalf("%d entries, want %d", len(all), len(variants))
	}
	for _, e := range all {
		if weight(e) != 2 {
			t.Fatalf("entry %s %v stands for %d, want 2", e.Type, e.Labels, weight(e))
		}
	}
}

// Acceptance: an IPv4-mapped IPv6 address keys as the IPv4 address.
func TestPreAuthTableKeysAnIPv4MappedAddressAsIPv4(t *testing.T) {
	tbl := newPreAuthTable(PreAuthAggregation{}, nil, nil)
	tbl.add(preAuthFailure("203.0.113.7", preAuthEpoch), preAuthEpoch)
	tbl.add(preAuthFailure("::ffff:203.0.113.7", preAuthEpoch), preAuthEpoch)
	all := tbl.takeAll()
	if len(all) != 1 || weight(all[0]) != 2 || all[0].ClientKey != "203.0.113.7" {
		t.Fatalf("entries %d, first key %q weight %d", len(all), all[0].ClientKey, weight(all[0]))
	}
	// The same at both levels, and for a full IPv6 address (its /64).
	keys := browserapp.ClientKeyLevels(netip.MustParseAddr("::ffff:203.0.113.7"))
	if keys.Key != "203.0.113.7" || keys.Prefix != "203.0.113.0/24" {
		t.Fatalf("levels %+v", keys)
	}
	tbl.add(preAuthFailure("2001:db8:1:2::9", preAuthEpoch), preAuthEpoch)
	tbl.add(preAuthFailure("2001:db8:1:2::/64", preAuthEpoch), preAuthEpoch)
	if all := tbl.takeAll(); len(all) != 1 || all[0].ClientKey != "2001:db8:1:2::/64" {
		t.Fatalf("an IPv6 address and its /64 are %d entries", len(all))
	}
}

// One prefix gets PrefixKeys entries of its own keys per second; every
// further key folds into the prefix's entry (the /48 or the /24).
func TestPreAuthTableFoldsRotatingKeysIntoTheirPrefix(t *testing.T) {
	tbl, reader := newMeteredTable(t, PreAuthAggregation{PrefixKeys: 4})
	for n := range 1000 {
		tbl.add(preAuthFailure(fmt.Sprintf("2001:db8:7:%x::/64", n), preAuthEpoch), preAuthEpoch)
		tbl.add(preAuthFailure(fmt.Sprintf("198.51.100.%d", n%256), preAuthEpoch), preAuthEpoch)
	}
	all := tbl.takeAll()
	byKey := map[string]int64{}
	for _, e := range all {
		byKey[e.ClientKey] += weight(e)
		if e.ClientKey == "2001:db8:7::/48" || e.ClientKey == "198.51.100.0/24" {
			if e.Labels[0] != LabelAggregation+AggregationLevelPrefix {
				t.Fatalf("a prefix entry is labelled %v", e.Labels)
			}
		}
	}
	if len(all) != 2*(4+1) {
		t.Fatalf("%d entries, want 4 keys and the prefix per family: %v", len(all), byKey)
	}
	// The IPv4 keys repeat (n%256): the first four keep their own entries,
	// each seen four times; every other address folds into the /24.
	if byKey["2001:db8:7::/48"] != 996 || byKey["198.51.100.0/24"] != 984 || byKey["198.51.100.3"] != 4 {
		t.Fatalf("prefix entries %v", byKey)
	}
	if got := foldCounts(t, reader)[PreAuthFoldPrefix]; got != 996+984 {
		t.Fatalf("prefix folds counted %d", got)
	}
}

// Acceptance: the table never exceeds its fixed size and counts overflow.
func TestPreAuthTableNeverExceedsItsSizeAndCountsOverflow(t *testing.T) {
	const size = MinPreAuthTableSize
	tbl, reader := newMeteredTable(t, PreAuthAggregation{Size: size})
	const offers = 10000
	var passed []Input
	for n := range offers {
		// Distinct /24s, so the prefix level folds nothing.
		key := fmt.Sprintf("10.%d.%d.1", n/256, n%256)
		passed = append(passed, tbl.add(preAuthFailure(key, preAuthEpoch), preAuthEpoch)...)
		if tbl.len() > size || len(tbl.index) > size || len(tbl.prefixes) > size || len(tbl.overflowIdx) > tbl.overflowPlaces {
			t.Fatalf("offer %d: %d entries, %d index keys, %d prefix keys, over %d", n, tbl.len(), len(tbl.index), len(tbl.prefixes), size)
		}
	}
	all := tbl.takeAll()
	own := size - tbl.overflowPlaces
	if len(all) != own+1 || len(passed) != 0 {
		t.Fatalf("%d entries (want %d own keys and one overflow), %d passed through", len(all), own, len(passed))
	}
	overflow := all[len(all)-1]
	if len(overflow.Labels) != 1 || overflow.Labels[0] != LabelAggregation+AggregationLevelOverflow || overflow.API != "" ||
		overflow.ClientKey != fmt.Sprintf("10.0.%d.0/24", own) {
		t.Fatalf("overflow entry %q %v api %q", overflow.ClientKey, overflow.Labels, overflow.API)
	}
	if weightOf(all) != offers {
		t.Fatalf("the entries stand for %d signals, want %d", weightOf(all), offers)
	}
	if got, want := foldCounts(t, reader)[PreAuthFoldOverflow], int64(offers-own); got != want {
		t.Fatalf("overflow counted %d, want %d", got, want)
	}
	if cap(tbl.entries) != size || len(tbl.aggs) != size {
		t.Fatalf("the table grew: entries cap %d, aggs %d", cap(tbl.entries), len(tbl.aggs))
	}
}

// A full table never counts one type as another: each type folds into its
// own overflow entry, and a type with no overflow place left takes a
// budget entry of its own.
func TestPreAuthTableOverflowKeepsTypesApart(t *testing.T) {
	const size = MinPreAuthTableSize
	tbl, reader := newMeteredTable(t, PreAuthAggregation{Size: size})
	own := size - tbl.overflowPlaces
	for n := range own {
		tbl.add(preAuthFailure(fmt.Sprintf("10.0.%d.1", n), preAuthEpoch), preAuthEpoch)
	}
	types := []string{TypeDelegationRefused, "access.authn_failed", "access.authn_throttled", TypeAuthzDenied, TypeEscalationRefused}
	var passed []Input
	for round := range 3 {
		for k, typ := range types {
			in := preAuthFailure(fmt.Sprintf("10.1.%d.%d", k, round), preAuthEpoch)
			in.Type = typ
			if typ == TypeEscalationRefused {
				in.AttributeValue = "role_self_escalation"
			}
			passed = append(passed, tbl.add(in, preAuthEpoch)...)
		}
	}
	all := tbl.takeAll()
	byType := map[string]int64{}
	for _, e := range all[own:] {
		byType[e.Type] += weight(e)
	}
	// Four overflow places for five types: the fifth passes through.
	if len(all) != size || len(byType) != tbl.overflowPlaces || len(passed) != 3 || passed[0].Type != TypeEscalationRefused {
		t.Fatalf("overflow entries %v, %d passed through (%d entries)", byType, len(passed), len(all))
	}
	for typ, n := range byType {
		if n != 3 {
			t.Fatalf("overflow of %s stands for %d, want 3", typ, n)
		}
	}
	if got := foldCounts(t, reader)[PreAuthFoldOverflow]; got != 15 {
		t.Fatalf("overflow counted %d, want 15 (each signal once)", got)
	}
}

// A full table keeps two reasons of one type in two overflow entries: a
// flood of expired sessions never absorbs failed sign-ins (#2358 review).
func TestPreAuthTableOverflowKeepsReasonsApart(t *testing.T) {
	const size = MinPreAuthTableSize
	tbl, _ := newMeteredTable(t, PreAuthAggregation{Size: size})
	own := size - tbl.overflowPlaces
	for n := range own {
		tbl.add(preAuthFailure(fmt.Sprintf("10.0.%d.1", n), preAuthEpoch), preAuthEpoch)
	}
	for round := range 6 {
		in := preAuthFailure(fmt.Sprintf("10.2.%d.1", round), preAuthEpoch)
		in.Type, in.API = "access.authn_failed", ""
		in.Labels = []string{LabelReason + []string{"session_cookie_expired", "bad_credentials"}[round%2], LabelPlane + "form"}
		if passed := tbl.add(in, preAuthEpoch); len(passed) != 0 {
			t.Fatalf("round %d passed through", round)
		}
	}
	byReason := map[string]int64{}
	for _, e := range tbl.takeAll()[own:] {
		if !slices.Equal(e.Labels[:1], []string{LabelAggregation + AggregationLevelOverflow}) || len(e.Labels) != 2 {
			t.Fatalf("overflow labels %v, want the aggregation label and the reason only", e.Labels)
		}
		byReason[e.Labels[1]] += weight(e)
	}
	if len(byReason) != 2 || byReason[LabelReason+"session_cookie_expired"] != 3 || byReason[LabelReason+"bad_credentials"] != 3 {
		t.Fatalf("overflow by reason %v, want 3 and 3", byReason)
	}
}

// Only a later second rolls the table: a clock that steps back folds into
// the current second.
func TestPreAuthTableIgnoresAClockThatStepsBack(t *testing.T) {
	tbl := newPreAuthTable(PreAuthAggregation{}, nil, nil)
	now := preAuthEpoch.Add(10 * time.Second)
	tbl.add(preAuthFailure("203.0.113.7", now), now)
	back := now.Add(-2 * time.Second)
	for range 5 {
		if due := tbl.add(preAuthFailure("203.0.113.7", back), back); len(due) != 0 {
			t.Fatal("a step back rolled the table")
		}
	}
	if due := tbl.takeDue(back); len(due) != 0 {
		t.Fatal("takeDue handed over the current second on a step back")
	}
	if all := tbl.takeAll(); len(all) != 1 || weight(all[0]) != 6 {
		t.Fatalf("%d entries", len(all))
	}
}

// A prefix fold is counted only for a signal that did not get its own
// key's entry, once.
func TestPreAuthFoldCountsEachSignalOnce(t *testing.T) {
	tbl, reader := newMeteredTable(t, PreAuthAggregation{PrefixKeys: 2})
	for n := range 5 {
		tbl.add(preAuthFailure(fmt.Sprintf("198.51.100.%d", n), preAuthEpoch), preAuthEpoch)
	}
	tbl.add(preAuthFailure("198.51.100.0", preAuthEpoch), preAuthEpoch)
	got := foldCounts(t, reader)
	// Keys .0 and .1 have entries; .2, .3, .4 go to the prefix entry (the
	// first creates it); the repeat of .0 folds into its key's entry.
	if got[PreAuthFoldPrefix] != 3 || got[PreAuthFoldKey] != 1 || got[PreAuthFoldOverflow] != 0 {
		t.Fatalf("fold counts %v", got)
	}
}

// What must stay its own is never aggregated.
func TestPreAuthAggregationPassesThroughWhatMustStayItsOwn(t *testing.T) {
	base := preAuthFailure("203.0.113.7", preAuthEpoch)
	for name, mutate := range map[string]func(*Input){
		"notice reference": func(in *Input) { in.NoticeReference = NewReference() },
		"execution":        func(in *Input) { in.ExecutionID = "exec-1" },
		"conversation":     func(in *Input) { in.ConversationID = uuid.NewString() },
		"evidence":         func(in *Input) { in.Evidence = &InputEvidence{Ref: "x"} },
		"provenance":       func(in *Input) { in.Provenance = &InputProvenance{Kind: "attachment"} },
		"locator":          func(in *Input) { in.Locator = &SignalLocator{} },
		"target":           func(in *Input) { in.Target = &Target{Type: "application", ID: "4"} },
		"summary":          func(in *Input) { in.Summary = &Summary{Count: 2} },
		"cross tenant":     func(in *Input) { in.crossTenant = &crossTenantCheck{} },
	} {
		in := base
		mutate(&in)
		if aggregatable(in) {
			t.Errorf("%s: aggregatable", name)
		}
	}
	if !aggregatable(base) {
		t.Fatal("a plain pre-authentication failure is not aggregatable")
	}
}

// The fold path, a flood's hot path, allocates nothing.
func TestPreAuthTableFoldAllocatesNothing(t *testing.T) {
	tbl := newPreAuthTable(PreAuthAggregation{PrefixKeys: 1}, nil, nil)
	now := time.Now()
	in := preAuthFailure("2001:db8:1:2::/64", now)
	tbl.add(in, now)
	other := preAuthFailure("2001:db8:1:3::/64", now)
	tbl.add(other, now) // makes the prefix entry
	if allocs := testing.AllocsPerRun(1000, func() {
		at := time.Now()
		tbl.add(in, at)
		tbl.add(other, at)
	}); allocs > 0 {
		t.Fatalf("a fold allocates %.1f per call", allocs)
	}
	if allocs := testing.AllocsPerRun(1000, func() { browserapp.ParseClientKey("::ffff:203.0.113.7") }); allocs > 0 {
		t.Fatalf("ParseClientKey allocates %.1f", allocs)
	}
}

// Through the buffer: a flood costs one budget entry per key per second,
// the drain tick hands a finished second over, and the shutdown drain takes
// the current one.
func TestBufferAggregatesAPreAuthFlood(t *testing.T) {
	ing := &fakeBatchIngester{}
	ticker := newManualTicker()
	clock := preAuthEpoch
	b, reader := newTestBuffer(t, ing, BufferConfig{PreAuthBudget: MinBufferBudget, Ticker: ticker.seam,
		Now: func() time.Time { return clock }})
	b.preauth = newPreAuthTable(PreAuthAggregation{}, nil, nil)
	for n := range 10000 {
		clock = preAuthEpoch.Add(time.Duration(n) * time.Millisecond) // 10 seconds
		if !b.Offer(BudgetPreAuth, preAuthFailure("203.0.113.7", clock)) {
			t.Fatalf("offer %d refused", n)
		}
	}
	// Nine seconds handed over by the offers; the tenth is in the table.
	if got := b.Len(BudgetPreAuth); got != 9 {
		t.Fatalf("budget holds %d entries, want 9 (one per finished second)", got)
	}
	if got := droppedCounts(t, reader); len(got) != 0 {
		t.Fatalf("dropped %v", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.Run(ctx)
	if err := b.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	stored := ing.snapshot()
	if len(stored) != 10 || weightOf(stored) != 10000 {
		t.Fatalf("stored %d entries for %d signals, want 10 for 10000", len(stored), weightOf(stored))
	}
	for _, in := range stored {
		if !in.preAuth {
			t.Fatal("a pre-authentication entry was not marked for the row caps")
		}
	}
}

// The drain tick hands over a second that ended with no further offer.
func TestBufferTickHandsOverAFinishedSecond(t *testing.T) {
	ing := &fakeBatchIngester{}
	ticker := newManualTicker()
	var clock atomicTime
	clock.set(preAuthEpoch)
	b, _ := newTestBuffer(t, ing, BufferConfig{Ticker: ticker.seam, Now: clock.get})
	b.preauth = newPreAuthTable(PreAuthAggregation{}, nil, nil)
	for range 3 {
		b.Offer(BudgetPreAuth, preAuthFailure("203.0.113.7", preAuthEpoch))
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.Run(ctx)
	ticker.c <- time.Time{} // same second: nothing handed over
	clock.set(preAuthEpoch.Add(1500 * time.Millisecond))
	ticker.c <- time.Time{}
	deadline := time.Now().Add(5 * time.Second)
	for len(ing.snapshot()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the tick did not hand the finished second over")
		}
		time.Sleep(time.Millisecond)
	}
	if s := ing.snapshot(); len(s) != 1 || weight(s[0]) != 3 {
		t.Fatalf("stored %d entries", len(s))
	}
	if err := b.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
}

// A full budget drops an aggregation entry and counts every signal it
// stands for; a shutdown deadline counts the table's signals too.
func TestBufferCountsEverySignalAnEntryStandsFor(t *testing.T) {
	ing := &fakeBatchIngester{block: make(chan struct{}), entered: make(chan struct{}, 1)}
	defer close(ing.block)
	ticker := newManualTicker()
	clock := preAuthEpoch
	b, reader := newTestBuffer(t, ing, BufferConfig{PreAuthBudget: MinBufferBudget, Ticker: ticker.seam,
		Now: func() time.Time { return clock }})
	b.preauth = newPreAuthTable(PreAuthAggregation{}, nil, nil)
	// MinBufferBudget+1 seconds of 5 signals: the last finished second's
	// entry finds the budget full.
	for s := range MinBufferBudget + 2 {
		clock = preAuthEpoch.Add(time.Duration(s) * time.Second)
		for range 5 {
			b.Offer(BudgetPreAuth, preAuthFailure("203.0.113.7", clock))
		}
	}
	if got := droppedCounts(t, reader)[DropBufferFullPreAuth]; got != 5 {
		t.Fatalf("buffer_full_preauth %d, want 5 (one entry of 5 signals)", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.Run(ctx)
	<-ing.entered
	short, stop := context.WithTimeout(ctx, 20*time.Millisecond)
	defer stop()
	if err := b.Shutdown(short); err == nil {
		t.Fatal("the shutdown of a stuck drain met its deadline")
	}
	// Queued and in the table: everything but the batch the stuck drain
	// holds (counted by the writer if it fails) is counted.
	got := droppedCounts(t, reader)[DropShutdownDeadline]
	if got%5 != 0 || got < 5 {
		t.Fatalf("shutdown_deadline %d: not whole entries of 5 signals", got)
	}
}

// The row caps: per dedup key and per prefix per minute, a fresh minute,
// and the shared slot of keys past the tracked ones.
func TestRowCapperCapsPerKeyAndPerPrefixPerMinute(t *testing.T) {
	c := newRowCapper(RowCaps{PerKey: 2, PerPrefix: 3, Keys: MinRowCapKeys})
	at := preAuthEpoch
	if r := c.admit(at, "", "k1", "203.0.113.0/24"); r != "" {
		t.Fatal(r)
	}
	if r := c.admit(at, "", "k1", "203.0.113.0/24"); r != "" {
		t.Fatal(r)
	}
	if r := c.admit(at, "", "k1", "203.0.113.0/24"); r != RowCapKey {
		t.Fatalf("third row of a key: %q", r)
	}
	if r := c.admit(at, "", "k2", "203.0.113.0/24"); r != "" {
		t.Fatal(r)
	}
	if r := c.admit(at, "", "k3", "203.0.113.0/24"); r != RowCapPrefix {
		t.Fatalf("fourth row of a prefix: %q", r)
	}
	// A refused row took nothing: k3 in another prefix is admitted.
	if r := c.admit(at, "", "k3", "198.51.100.0/24"); r != "" {
		t.Fatal(r)
	}
	// No prefix level: only the key cap.
	for range 2 {
		if r := c.admit(at, "", "k4", ""); r != "" {
			t.Fatal(r)
		}
	}
	if r := c.admit(at, "", "k4", ""); r != RowCapKey {
		t.Fatal(r)
	}
	// The next minute starts empty.
	if r := c.admit(at.Add(time.Minute), "", "k1", "203.0.113.0/24"); r != "" {
		t.Fatalf("a fresh minute: %q", r)
	}

	// Past the tracked keys, the rest share one slot of PerPrefix rows.
	c = newRowCapper(RowCaps{PerKey: 1, PerPrefix: 5, Keys: MinRowCapKeys})
	for n := range MinRowCapKeys {
		if r := c.admit(at, "", fmt.Sprintf("key-%d", n), ""); r != "" {
			t.Fatalf("tracked key %d: %q", n, r)
		}
	}
	admitted := 0
	for n := range 100 {
		if c.admit(at, "", fmt.Sprintf("extra-%d", n), "") == "" {
			admitted++
		}
	}
	if admitted != 5 || len(c.byKey) != MinRowCapKeys {
		t.Fatalf("untracked keys admitted %d (want 5), tracked %d", admitted, len(c.byKey))
	}
}

func TestRowCapsHaveDefaultsAndBounds(t *testing.T) {
	c := newRowCapper(RowCaps{})
	if c.perKey != DefaultRowCapPerKey || c.perPrefix != DefaultRowCapPerPrefix || c.keys != DefaultRowCapKeys {
		t.Fatalf("defaults %+v", c)
	}
	c = newRowCapper(RowCaps{PerKey: -1, PerPrefix: 1 << 30, Keys: 1})
	if c.perKey != 1 || c.perPrefix != MaxRowCapPerPrefix || c.keys != MinRowCapKeys {
		t.Fatalf("bounds %+v", c)
	}
}

// An aggregation entry is a raw signal for the rules: only a summary (a
// count with folded ids) is not.
func TestAnAggregationEntryCarriesItsCountOnTheRow(t *testing.T) {
	in := preAuthFailure("203.0.113.7", preAuthEpoch)
	in.aggregated = &aggregate{count: 7, first: preAuthEpoch, last: preAuthEpoch.Add(900 * time.Millisecond)}
	ing := NewIngester(IngesterConfig{Keys: testKeys()})
	tx := &recordingTx{}
	p, err := ing.prepare(context.Background(), tx, in)
	if err != nil {
		t.Fatal(err)
	}
	e, _, err := ing.entry(context.Background(), tx, p, runFacts{})
	if err != nil {
		t.Fatal(err)
	}
	if e.Signal.Count != 7 || e.Signal.FirstSeen == "" || e.Signal.LastSeen == "" || len(e.Signal.Folded) != 0 {
		t.Fatalf("signal %+v", e.Signal)
	}
}

// Authenticated signals never enter the aggregation table and are never
// marked for the row caps: a flood of equal access.authz_denied and of
// access.cross_tenant candidates from one client takes one budget entry
// per signal, each of weight 1.
func TestAuthenticatedSignalsAreNeitherAggregatedNorCapped(t *testing.T) {
	ing := &fakeBatchIngester{}
	b, _ := newTestBuffer(t, ing, BufferConfig{AuthenticatedBudget: 4096, Ticker: newManualTicker().seam})
	b.preauth = newPreAuthTable(PreAuthAggregation{}, nil, nil)
	sink := AccessRefusalSignals{Buffer: b}
	const flood = 500
	for range flood {
		sink.AccessRefused(accesssignal.Refusal{Kind: accesssignal.KindAuthzDenied, UserGUID: objectids.UserIDFromTestNumber(7), ProjectID: objectids.ProjectIDFromTestNumber(uint64(5)),
			Mode: "project", Code: "missing_permission", Route: "/api/v2/x", ClientKey: "203.0.113.7"})
		sink.AccessRefused(accesssignal.Refusal{Kind: accesssignal.KindCrossTenant, UserGUID: objectids.UserIDFromTestNumber(7), ProjectID: objectids.ProjectIDFromTestNumber(uint64(5)),
			Check: accesssignal.CheckEntityOwner, Reason: "foreign_entity", EntityKind: accesssignal.EntityConversation,
			EntityID: uuid.NewString(), ClientKey: "203.0.113.7"})
	}
	if b.preauth.len() != 0 {
		t.Fatalf("the aggregation table holds %d authenticated signals", b.preauth.len())
	}
	if got := b.Len(BudgetAuthenticated); got != 2*flood {
		t.Fatalf("authenticated budget holds %d entries, want %d", got, 2*flood)
	}
	for range 2 * flood {
		e := <-b.queues[BudgetAuthenticated]
		if e.in.preAuth || e.in.aggregated != nil || weight(e.in) != 1 {
			t.Fatalf("an authenticated %s was marked pre-auth %v or aggregated %v", e.in.Type, e.in.preAuth, e.in.aggregated)
		}
	}
	// The ingester's cap never applies to it, however full the minute.
	capper := newRowCapper(RowCaps{PerKey: 1, PerPrefix: 1})
	capper.admit(preAuthEpoch, "", "x", "203.0.113.0/24")
	i := &Ingester{caps: capper, now: func() time.Time { return preAuthEpoch }}
	in := preAuthFailure("203.0.113.7", preAuthEpoch)
	if r, err := i.capRow(context.Background(), nil, prepared{in: in}, Entry{}, windowSpec{}, true); err != nil || r != "" {
		t.Fatalf("an authenticated signal was capped: %q %v", r, err)
	}
	in.preAuth = true
	if r, _ := i.capRow(context.Background(), nil, prepared{in: in}, Entry{}, windowSpec{}, true); r != RowCapPrefix {
		t.Fatalf("the same signal pre-auth: %q, want %s", r, RowCapPrefix)
	}
}

// The same signal decided twice in a minute (a batch that falls back to one
// store per input, a retried transaction) takes one row of the caps.
func TestRowCapperTakesOneRowPerEvent(t *testing.T) {
	c := newRowCapper(RowCaps{PerKey: 2, PerPrefix: 100})
	at := preAuthEpoch
	for range 5 {
		if r := c.admit(at, "event-1", "k", "203.0.113.0/24"); r != "" {
			t.Fatalf("a repeat of an admitted event: %q", r)
		}
	}
	if r := c.admit(at, "event-2", "k", "203.0.113.0/24"); r != "" {
		t.Fatalf("the second event of the key: %q", r)
	}
	if r := c.admit(at, "event-3", "k", "203.0.113.0/24"); r != RowCapKey {
		t.Fatalf("the third event of the key: %q", r)
	}
	// A clock that steps back stays in the minute.
	if r := c.admit(at.Add(-time.Minute), "event-4", "k", "203.0.113.0/24"); r != RowCapKey {
		t.Fatalf("a step back reset the minute: %q", r)
	}
}
