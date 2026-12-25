package signalpub

// ADR-0058 E1.20b (#2653): the gateway folds the volume types per type,
// reason and key per second, with a count, bounded in memory; content.*
// never folds. Every clock here is fake: no test waits on wall time.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// fakeClock is a settable clock.
type fakeClock struct{ ns atomic.Int64 }

func newFakeClock() *fakeClock {
	c := &fakeClock{}
	c.ns.Store(time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC).UnixNano())
	return c
}

func (c *fakeClock) Now() time.Time          { return time.Unix(0, c.ns.Load()).UTC() }
func (c *fakeClock) advance(d time.Duration) { c.ns.Add(int64(d)) }

// keyed gives a signal its own user, so it folds apart from another user's.
func keyed(s Signal, user int) Signal {
	s.UserID = objectids.UserIDFromTestNumber(uint64(user) + 1)
	return s
}

// refusal is a rate-limit refusal of user and project with its own event
// id, as Publish folds it (no notice reference).
func refusal(t *testing.T, n int, user, project int64) Signal {
	t.Helper()
	s := testSignal(t, n, "resource.rate_limited")
	s.Disposition = "throttled"
	s.UserID, s.ProjectID = objectids.UserIDFromTestNumber(uint64(user)), objectids.ProjectIDFromTestNumber(uint64(project))
	s.Labels = Labels{"code:rate_limit_exceeded", "limit:rate_limit"}
	return s
}

// shown gives a refusal the notice reference its person is shown, as the
// handler does before it calls Fold.
func shown(s Signal) Signal {
	s.NoticeReference = NewNoticeReference()
	return s
}

// decoded is a published message's body.
func decoded(t *testing.T, data []byte) Signal {
	t.Helper()
	var s Signal
	if err := json.Unmarshal(data, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// AC 1: 100 000 rate-limit refusals of one user in 10 seconds publish at
// most 10 messages for that key, and their counts add up to 100 000.
func TestAFloodOfOneUserPublishesOneMessageASecondWithCountsThatAddUp(t *testing.T) {
	tr := &fakeTransport{}
	clock := newFakeClock()
	p := newTestPublisher(t, Config{Transport: func() Transport { return tr }, Clock: clock.Now, FlushInterval: -1})
	const total, seconds = 100_000, 10
	for sec := range seconds {
		for n := range total / seconds {
			p.Publish(refusal(t, sec*total+n, 8, 42))
		}
		clock.advance(time.Second)
		p.Flush()
	}
	waitFor(t, func() bool { return p.Published() == seconds })
	msgs := tr.published()
	if len(msgs) > seconds {
		t.Fatalf("%d messages for one key in %d seconds, want at most %d", len(msgs), seconds, seconds)
	}
	var sum int64
	for _, m := range msgs {
		s := decoded(t, m.Data)
		if s.UserID != objectids.UserIDFromTestNumber(8) || s.ProjectID != objectids.ProjectIDFromTestNumber(42) || s.Type != "resource.rate_limited" {
			t.Fatalf("a folded message lost its key: %+v", s)
		}
		if s.LastSeen.Before(s.Time) {
			t.Fatalf("last_seen %v before time %v", s.LastSeen, s.Time)
		}
		sum += s.Count
	}
	if sum != total {
		t.Fatalf("the counts add up to %d, want %d", sum, total)
	}
	if d := p.Dropped(); len(d) != 0 {
		t.Fatalf("drops while folding: %v", d)
	}
}

// One bucket: every refusal folded into it gets the bucket's event id and
// notice reference (the first refusal's), which the published signal
// carries.
func TestAllRefusalsOfABucketShareItsEventIDAndReference(t *testing.T) {
	clock := newFakeClock()
	var got []Signal
	a := NewAggregator(clock.Now, 0, func(s []Signal) { got = append(got, s...) })
	first := shown(refusal(t, 0, 8, 42))
	for n := range 100 {
		s := shown(refusal(t, n, 8, 42))
		if n == 0 {
			s = first
		}
		f := a.Fold(s)
		if !f.Bucketed || f.EventID != first.EventID || f.NoticeReference != first.NoticeReference {
			t.Fatalf("refusal %d folded under %+v, want the bucket's %s/%s", n, f, first.EventID, first.NoticeReference)
		}
	}
	clock.advance(time.Second)
	a.Flush()
	if len(got) != 1 || got[0].Count != 100 || got[0].EventID != first.EventID || got[0].NoticeReference != first.NoticeReference {
		t.Fatalf("published %+v, want one signal of count 100 under the bucket's ids", got)
	}
	if err := got[0].Validate(); err != nil {
		t.Fatalf("the folded signal does not validate: %v", err)
	}
}

// Different keys and different seconds never share a bucket, and a bucket
// never crosses users or projects.
func TestBucketsNeverCrossKeysOrSeconds(t *testing.T) {
	clock := newFakeClock()
	var got []Signal
	a := NewAggregator(clock.Now, 0, func(s []Signal) { got = append(got, s...) })
	base := refusal(t, 0, 8, 42)
	variants := []func(Signal) Signal{
		func(s Signal) Signal { return s },
		func(s Signal) Signal { s.UserID = objectids.UserIDFromTestNumber(9); return s },
		func(s Signal) Signal { s.ProjectID = objectids.ProjectIDFromTestNumber(43); return s },
		func(s Signal) Signal { s.UserID = objectids.UserID{}; return s },
		func(s Signal) Signal { s.Route = "/llm/v1/embeddings"; return s },
		func(s Signal) Signal { s.Labels = Labels{"code:rate_limit_exceeded", "limit:loop_breaker"}; return s },
		func(s Signal) Signal { s.Type = "resource.budget_exceeded"; s.Disposition = "blocked"; return s },
	}
	ids := map[EventID]bool{}
	for n, v := range variants {
		s := v(base)
		s.EventID = refusal(t, n+1, 1, 1).EventID
		s.NoticeReference = NewNoticeReference()
		f := a.Fold(s)
		if f.EventID != s.EventID || f.NoticeReference != s.NoticeReference {
			t.Fatalf("variant %d folded into another key's bucket", n)
		}
		ids[f.EventID] = true
	}
	// The next second: the same key opens a new bucket.
	clock.advance(time.Second)
	next := base
	next.EventID = refusal(t, 99, 1, 1).EventID
	if f := a.Fold(next); f.EventID != next.EventID {
		t.Fatalf("a refusal of the next second folded into the previous second's bucket")
	}
	if len(got) != len(variants) {
		t.Fatalf("the first second closed with %d messages, want %d", len(got), len(variants))
	}
	for _, s := range got {
		if s.Count > 1 {
			t.Fatalf("a bucket of the first second counts %d, want 1 each", s.Count)
		}
	}
}

// AC 4: a content.* type never enters the aggregator: over the whole
// registry, a content type is not foldable, Fold leaves it alone and
// Publish queues it at once.
func TestAContentTypeNeverEntersTheAggregator(t *testing.T) {
	raw, err := os.ReadFile(signalTaxonomy)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Types []struct {
			Type string `json:"type"`
		} `json:"types"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	clock := newFakeClock()
	a := NewAggregator(clock.Now, 0, nil)
	content, foldable := 0, 0
	for n, entry := range doc.Types {
		s := testSignal(t, n, entry.Type)
		f := a.Fold(s)
		isContent := strings.HasPrefix(entry.Type, "content.")
		if Foldable(s.Type) {
			foldable++
		}
		if isContent {
			content++
			if Foldable(s.Type) || f.Bucketed {
				t.Errorf("%s entered the aggregator", entry.Type)
			}
		}
		if Foldable(s.Type) && s.Type.Stream() != "volume" {
			t.Errorf("%s folds but routes to the %s stream", entry.Type, s.Type.Stream())
		}
	}
	if keys, over := a.Open(); keys != foldable || over != 0 {
		t.Fatalf("open buckets %d/%d, want %d (the foldable types only)", keys, over, foldable)
	}
	if content == 0 || foldable == 0 {
		t.Fatalf("the registry has %d content and %d foldable types; the test covers nothing", content, foldable)
	}
	tr := &fakeTransport{}
	p := newTestPublisher(t, Config{Transport: func() Transport { return tr }, Clock: clock.Now, FlushInterval: -1})
	p.Publish(testSignal(t, 1, "content.prompt_injection"))
	waitFor(t, func() bool { return p.Published() == 1 }) // no flush: never folded
	// A content signal that claims a count is refused at Validate.
	s := testSignal(t, 2, "content.prompt_injection")
	s.Count = 2
	if err := s.Validate(); err == nil {
		t.Fatal("a content signal with a count validates")
	}
}

// AC 5: one million distinct keys in one second stay inside the memory
// bound, and the totals per type and reason stay exact.
func TestAMillionDistinctKeysStayBoundedAndTheTotalsExact(t *testing.T) {
	clock := newFakeClock()
	totals := map[string]int64{}
	var messages int
	a := NewAggregator(clock.Now, 0, func(sigs []Signal) {
		for _, s := range sigs {
			messages++
			var b strings.Builder
			reasonKey(&b, Signal{Type: s.Type, Disposition: s.Disposition, Confidence: s.Confidence,
				Detector: s.Detector, Labels: withoutOverflow(s.Labels), Origin: s.Origin})
			totals[b.String()] += weight(s)
		}
	})
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	const keys = 1_000_000
	want := map[string]int64{}
	limits := []Label{"limit:rate_limit", "limit:loop_breaker"}
	for n := range keys {
		s := refusal(t, n, int64(n)+1, int64(n%7)+1)
		s.NoticeReference = ""
		s.Labels = Labels{"code:rate_limit_exceeded", limits[n%2]}
		var b strings.Builder
		reasonKey(&b, s)
		want[b.String()]++
		a.Fold(s)
	}
	open, over := a.Open()
	if open > DefaultFoldKeys || over > maxOverflowBuckets {
		t.Fatalf("open buckets %d (bound %d), overflow %d (bound %d)", open, DefaultFoldKeys, over, maxOverflowBuckets)
	}
	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	// The bound: DefaultFoldKeys buckets of well under a kilobyte each.
	if grown := int64(after.HeapAlloc) - int64(before.HeapAlloc); grown > 32<<20 {
		t.Fatalf("the heap grew by %d bytes over a million keys, want under 32 MiB", grown)
	}
	if got := a.Overflowed(); got != keys-DefaultFoldKeys {
		t.Fatalf("%d signals overflowed, want %d", got, keys-DefaultFoldKeys)
	}
	clock.advance(time.Second)
	a.Flush()
	if messages > DefaultFoldKeys+maxOverflowBuckets {
		t.Fatalf("%d messages for one second, want at most %d", messages, DefaultFoldKeys+maxOverflowBuckets)
	}
	for k, n := range want {
		if totals[k] != n {
			t.Errorf("reason %q totals %d, want %d", k, totals[k], n)
		}
	}
}

func withoutOverflow(ls Labels) Labels {
	var out Labels
	for _, l := range ls {
		if l != LabelOverflow {
			out = append(out, l)
		}
	}
	return out
}

// An overflowed refusal takes the overflow bucket's event id (its row stays
// covered) and is shown NO notice reference: never another user's, and not
// its own, which would resolve to nothing.
func TestAnOverflowedRefusalShowsNoReferenceAndNeverAnotherUsers(t *testing.T) {
	clock := newFakeClock()
	var got []Signal
	a := NewAggregator(clock.Now, 2, func(s []Signal) { got = append(got, s...) })
	for u := range int64(2) {
		a.Fold(shown(refusal(t, int(u), u+1, 42)))
	}
	o1, o2 := shown(refusal(t, 10, 3, 42)), shown(refusal(t, 11, 4, 43))
	f1, f2 := a.Fold(o1), a.Fold(o2)
	if f1.EventID != o1.EventID || f2.EventID != o1.EventID {
		t.Fatalf("overflow event ids %s %s, want both the overflow bucket's %s", f1.EventID, f2.EventID, o1.EventID)
	}
	if f1.NoticeReference != "" || f2.NoticeReference != "" {
		t.Fatalf("overflowed refusals show references %q and %q, want none", f1.NoticeReference, f2.NoticeReference)
	}
	clock.advance(time.Second)
	a.Flush()
	var overflow *Signal
	for i := range got {
		if got[i].EventID == o1.EventID {
			overflow = &got[i]
		}
	}
	if overflow == nil || overflow.Count != 2 || !overflow.UserID.IsZero() || !overflow.ProjectID.IsZero() || overflow.NoticeReference != "" {
		t.Fatalf("overflow message %+v, want count 2 with no user, project or reference", overflow)
	}
	if err := overflow.Validate(); err != nil {
		t.Fatal(err)
	}
}

// Fold never blocks the request path: eight goroutines fold while the
// flusher runs (go test -race).
func TestFoldUnderEightGoroutinesCountsEverySignal(t *testing.T) {
	clock := newFakeClock()
	var mu sync.Mutex
	var sum int64
	a := NewAggregator(clock.Now, 64, func(sigs []Signal) {
		mu.Lock()
		defer mu.Unlock()
		for _, s := range sigs {
			sum += weight(s)
		}
	})
	const workers, each = 8, 5000
	var wg sync.WaitGroup
	stop := make(chan struct{})
	flushed := make(chan struct{})
	go func() {
		defer close(flushed)
		for {
			select {
			case <-stop:
				return
			default:
				clock.advance(100 * time.Millisecond)
				a.Flush()
				runtime.Gosched()
			}
		}
	}()
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := range each {
				a.Fold(refusal(t, w*each+n, int64(n%100)+1, int64(w)+1))
			}
		}()
	}
	wg.Wait()
	close(stop)
	<-flushed
	a.FlushAll()
	if sum != workers*each {
		t.Fatalf("the emitted counts add up to %d, want %d", sum, workers*each)
	}
}

// A graceful stop flushes the open second: no folded count is lost.
func TestStopFlushesTheOpenSecond(t *testing.T) {
	tr := &fakeTransport{}
	clock := newFakeClock()
	p := NewPublisher(Config{Signer: New(newTestKeys()), Transport: func() Transport { return tr }, Clock: clock.Now, FlushInterval: -1, Logger: discard()})
	for n := range 25 {
		p.Publish(refusal(t, n, 8, 42))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	p.Stop(ctx)
	msgs := tr.published()
	if len(msgs) != 1 || decoded(t, msgs[0].Data).Count != 25 {
		t.Fatalf("stop published %d messages, want one of count 25", len(msgs))
	}
	p.Publish(refusal(t, 99, 8, 42))
	if got := countOf(p.Dropped(), "resource.rate_limited", ReasonStopped); got != 1 {
		t.Fatalf("a refusal after Stop: %d stopped drops, want 1", got)
	}
}

// A dropped folded message counts every signal it stands for.
func TestADroppedFoldedMessageCountsItsWholeCount(t *testing.T) {
	tr := &fakeTransport{err: fmt.Errorf("nats: timeout")}
	clock := newFakeClock()
	p := newTestPublisher(t, Config{Transport: func() Transport { return tr }, Clock: clock.Now, FlushInterval: -1})
	for n := range 40 {
		p.Publish(refusal(t, n, 8, 42))
	}
	clock.advance(time.Second)
	p.Flush()
	waitFor(t, func() bool { return countOf(p.Failed(), "resource.rate_limited", ReasonError) == 40 })
}

// The run, the application and the stage are outside the key: a caller who
// varies them per request cannot fill the key table (and push other
// people's refusals into the overflow bucket). The bucket keeps a value only
// while every refusal folded into it agrees.
func TestFieldsACallerVariesNeverFillTheKeyTable(t *testing.T) {
	clock := newFakeClock()
	var got []Signal
	a := NewAggregator(clock.Now, 0, func(s []Signal) { got = append(got, s...) })
	for n := range 5000 {
		s := refusal(t, n, 8, 42)
		s.ExecutionID = ExecutionID(fmt.Sprintf("exec-%d", n))
		s.ApplicationID = objectids.ApplicationIDFromTestNumber(uint64(n + 1))
		s.Stage = Stage([]string{"admission", "input"}[n%2])
		a.Fold(s)
	}
	if keys, overflow := a.Open(); keys != 1 || overflow != 0 {
		t.Fatalf("5000 refusals of one user under varied runs opened %d keys and %d overflow buckets, want 1 and 0", keys, overflow)
	}
	// Another user's refusal still gets a bucket of its own.
	if f := a.Fold(refusal(t, 9000, 9, 42)); f.EventID != refusal(t, 9000, 9, 42).EventID {
		t.Fatal("another user's refusal did not get its own bucket")
	}
	// A bucket whose refusals agree keeps the run.
	same := refusal(t, 9001, 10, 42)
	same.ExecutionID = "exec-same"
	a.Fold(same)
	same.EventID = refusal(t, 9002, 10, 42).EventID
	a.Fold(same)
	clock.advance(time.Second)
	a.Flush()
	for _, s := range got {
		switch s.UserID {
		case objectids.UserIDFromTestNumber(8):
			if s.Count != 5000 || s.ExecutionID != "" || !s.ApplicationID.IsZero() || s.Stage != "" {
				t.Fatalf("the mixed bucket %+v, want count 5000 with no run, application or stage", s)
			}
		case objectids.UserIDFromTestNumber(10):
			if s.Count != 2 || s.ExecutionID != "exec-same" {
				t.Fatalf("the agreeing bucket %+v, want count 2 that keeps its run", s)
			}
		}
		if err := s.Validate(); err != nil {
			t.Fatalf("%+v: %v", s, err)
		}
	}
}

// A bucket's times are its refusals' own: time is the first signal's,
// last_seen the latest folded, whatever the fold clock says.
func TestABucketCarriesItsRefusalsOwnTimes(t *testing.T) {
	clock := newFakeClock()
	var got []Signal
	a := NewAggregator(clock.Now, 0, func(s []Signal) { got = append(got, s...) })
	decided := clock.Now().Add(-900 * time.Millisecond)
	for n, off := range []time.Duration{0, 400 * time.Millisecond, 200 * time.Millisecond} {
		s := refusal(t, n, 8, 42)
		s.Time = decided.Add(off)
		a.Fold(s)
	}
	clock.advance(time.Second)
	a.Flush()
	if len(got) != 1 || !got[0].Time.Equal(decided) || !got[0].LastSeen.Equal(decided.Add(400*time.Millisecond)) || got[0].Count != 3 {
		t.Fatalf("bucket %+v, want time %v, last_seen %v, count 3", got, decided, decided.Add(400*time.Millisecond))
	}
}

// Publish folds a foldable signal only when it carries no notice reference:
// one that was shown to someone goes as it is, so no shown reference is
// ever replaced by another refusal's.
func TestPublishNeverFoldsASignalThatCarriesAReference(t *testing.T) {
	tr := &fakeTransport{}
	clock := newFakeClock()
	p := newTestPublisher(t, Config{Transport: func() Transport { return tr }, Clock: clock.Now, FlushInterval: -1})
	for n := range 3 {
		p.Publish(shown(refusal(t, n, 8, 42)))
	}
	waitFor(t, func() bool { return p.Published() == 3 })
	for _, m := range tr.published() {
		if s := decoded(t, m.Data); s.Count > 1 || s.NoticeReference == "" {
			t.Fatalf("a shown refusal was folded through Publish: %+v", s)
		}
	}
	if keys, _ := p.agg.Open(); keys != 0 {
		t.Fatalf("%d open buckets after publishing shown refusals", keys)
	}
}
