package signalpub

// Flood aggregation of the volume types (ADR-0058 decision 4, "A flood must
// not bury a detection", story E1.20b, issue #2653).
//
// A rate-limit refusal costs the caller nothing, so one client can drive
// tens of thousands a second. The aggregator folds the signals of a foldable
// type (Foldable: resource.rate_limited, resource.budget_exceeded and the
// edge identity refusals access.authn_*) that are equal in their type, their
// reason and their key inside one second into ONE message with a count,
// published on the second boundary. content.* and every other type are never
// folded: each blocked injection is its own fact.
//
//   - The reason is everything a refusal says about why: the disposition,
//     the confidence, the detector and the labels (code, limit, scope, class,
//     bucket). The key is who and where: the project, the user, the actor
//     role and the route (a route pattern, a bounded set). A bucket
//     therefore never crosses users or projects; a signal with no user is
//     keyed by the rest, and an edge identity refusal by its client key
//     (Signal.ClientKey, E2.4c #2362). The run (execution id), the application and the stage
//     are NOT in the key: a caller can vary them per request and would
//     otherwise fill the key table and push other people's refusals into the
//     overflow bucket. The bucket keeps the first signal's value of each and
//     clears it as soon as a folded refusal differs.
//   - A bucket owns ONE event id and ONE notice reference: the first
//     signal's. Every refusal folded into it reuses both (Fold returns them):
//     the refusal text shows the bucket's reference, which resolves at Main to
//     the folded signal, and the request-log row carries the bucket's event
//     id, so reconcile (E1.9a) rebuilds a lost folded message as one signal
//     whose count is the number of its rows. "The reference of the hundredth
//     refusal still resolves": to the bucket it was folded into.
//   - Bounded memory: at most maxKeys buckets per second. Past that, a new
//     key folds into the overflow bucket of its type and reason, which keeps
//     the totals per type and reason exact and loses the key (no user, no
//     project, no run, no route, no client key; label aggregation:overflow).
//     An overflowed
//     refusal reuses the overflow bucket's event id (its row stays covered)
//     and is shown NO notice reference (Fold returns none): a reference is
//     never shared across users, and one that would resolve to nothing is
//     not shown. The
//     overflow table has its own cap; past it a type folds into one bucket
//     per type. A caller that rotates keys cannot grow either table.
//   - Time: the second a refusal folds into is the aggregator's clock when
//     Fold runs (the injectable clock), and the flush of a second runs on the
//     next Fold or the flusher's tick (Publisher), whichever comes first. A
//     refusal is therefore published up to about one second late, which
//     these types accept. The published times are the refusals' own: the
//     bucket's time is its first signal's, last_seen the latest signal time
//     folded into it (the clock only for a signal without a time).
//   - Crash: the open second lives in memory only. A gateway killed without a
//     shutdown loses at most the current second of folded counts; the
//     refused request-log rows are the table backstop (reconcile). There is
//     no second durable store. A graceful stop flushes the open second
//     (Publisher.Stop).
//
// Fold takes one short mutex and returns at once; the emit callback runs
// outside it.

import (
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

const (
	// DefaultFoldKeys bounds the buckets of one second (Config.FoldKeys).
	DefaultFoldKeys = 4096
	// maxOverflowBuckets bounds the overflow buckets of one second, one per
	// type and reason; past it a type folds into one bucket of its own.
	maxOverflowBuckets = 64
	// LabelOverflow marks an overflow bucket's signal.
	LabelOverflow Label = "aggregation:overflow"
)

// Foldable reports whether the gateway folds signals of type t: the two
// resource refusals and the edge identity refusals (ADR-0058 decision 4).
// A content.* type is never foldable.
func Foldable(t Type) bool {
	switch {
	case t == "resource.rate_limited", t == "resource.budget_exceeded":
		return true
	case strings.HasPrefix(string(t), "access.authn_"):
		return true
	}
	return false
}

// Folded is what Fold tells the caller: the event id and the notice
// reference the refusal's signal is published under. For a folded refusal
// they are the bucket's; the caller writes them into the refusal text and
// the request-log row. A refusal that is not folded keeps its own.
type Folded struct {
	EventID EventID
	// NoticeReference is the reference the refusal shows: its bucket's, or
	// none for a refusal folded into an overflow bucket.
	NoticeReference NoticeReference
	// Bucketed is true when the signal went into a bucket (it is published
	// at the second boundary, not now).
	Bucketed bool
}

// bucket is one open fold: the first signal and how many it stands for.
type bucket struct {
	sig   Signal
	count int64
	last  time.Time
}

// Aggregator folds the foldable signals of one second.
type Aggregator struct {
	now     func() time.Time
	maxKeys int
	emit    func([]Signal)

	mu       sync.Mutex
	second   int64
	open     map[string]*bucket
	overflow map[string]*bucket
	// overflowed is the number of signals folded into an overflow bucket
	// since the start (tests and the overflow counter).
	overflowed int64
}

// NewAggregator builds an aggregator. emit receives each closed second's
// folded signals; now is the clock (time.Now when nil); maxKeys <= 0 means
// DefaultFoldKeys.
func NewAggregator(now func() time.Time, maxKeys int, emit func([]Signal)) *Aggregator {
	if now == nil {
		now = time.Now
	}
	if maxKeys <= 0 {
		maxKeys = DefaultFoldKeys
	}
	if emit == nil {
		emit = func([]Signal) {}
	}
	return &Aggregator{now: now, maxKeys: maxKeys, emit: emit, open: map[string]*bucket{}, overflow: map[string]*bucket{}}
}

// reasonKey is the reason part of a fold key.
func reasonKey(b *strings.Builder, s Signal) {
	b.WriteString(string(s.Type))
	b.WriteByte('|')
	b.WriteString(string(s.Disposition))
	b.WriteByte('|')
	b.WriteString(string(s.Confidence))
	b.WriteByte('|')
	if d := s.Detector; d != nil {
		b.WriteString(string(d.Component))
		b.WriteByte('/')
		b.WriteString(string(d.Name))
		b.WriteByte('/')
		b.WriteString(string(d.Type))
	}
	for _, l := range s.Labels {
		b.WriteByte('|')
		b.WriteString(string(l))
	}
	b.WriteByte('|')
	b.WriteString(string(s.Origin))
}

// foldKey is the full key of a signal: its reason and who and where.
func foldKey(s Signal) string {
	var b strings.Builder
	b.Grow(160)
	reasonKey(&b, s)
	b.WriteString("#p")
	b.WriteString(s.ProjectID.String())
	b.WriteString("#u")
	b.WriteString(strconv.FormatInt(s.UserID, 10))
	b.WriteString("#r")
	b.WriteString(string(s.Route))
	b.WriteString("#o")
	b.WriteString(string(s.ActorRole))
	// An edge identity refusal has no user: its client key (the socket
	// peer, E2.4c #2362) keeps one client's refusals apart from another's.
	b.WriteString("#k")
	b.WriteString(string(s.ClientKey))
	return b.String()
}

// overflowKey is the key of the overflow bucket of a signal's type and
// reason, or of its type alone when the overflow table is full.
func overflowKey(s Signal, typeOnly bool) string {
	if typeOnly {
		return string(s.Type)
	}
	var b strings.Builder
	reasonKey(&b, s)
	return b.String()
}

// overflowSignal is a signal stripped to its type and reason (or its type
// alone), marked as an overflow bucket's.
func overflowSignal(s Signal, typeOnly bool) Signal {
	o := Signal{
		Version: s.Version, EventID: s.EventID, Type: s.Type, Disposition: s.Disposition,
		Confidence: s.Confidence, Detector: s.Detector, Time: s.Time, Origin: s.Origin,
	}
	if !typeOnly {
		o.Labels = append(Labels(nil), s.Labels...)
	}
	if len(o.Labels) < MaxLabels {
		o.Labels = append(o.Labels, LabelOverflow)
	}
	return o
}

// Fold adds one foldable signal to its bucket of the current second and
// returns the event id and the notice reference it is published under. A
// signal that is not foldable, or already carries a count, is not taken
// (Bucketed false): the caller publishes it as it is.
func (a *Aggregator) Fold(s Signal) Folded {
	own := Folded{EventID: s.EventID, NoticeReference: s.NoticeReference}
	if a == nil || !Foldable(s.Type) || s.Count > 1 {
		return own
	}
	at := a.now()
	key := foldKey(s)
	a.mu.Lock()
	closed := a.rollLocked(at.Unix())
	out := a.addLocked(key, s, at)
	a.mu.Unlock()
	if len(closed) > 0 {
		a.emit(closed)
	}
	return out
}

// signalTime is a signal's own time, or at when it has none.
func signalTime(s Signal, at time.Time) time.Time {
	if s.Time.IsZero() {
		return at.UTC()
	}
	return s.Time.UTC()
}

// fold adds one signal of time t to b.
func (b *bucket) fold(t time.Time) {
	b.count++
	if t.After(b.last) {
		b.last = t
	}
}

// addLocked folds s into its bucket, opening one when there is room.
func (a *Aggregator) addLocked(key string, s Signal, at time.Time) Folded {
	t := signalTime(s, at)
	if b, ok := a.open[key]; ok {
		b.fold(t)
		// Outside the key: kept only while every folded refusal agrees.
		if b.sig.ExecutionID != s.ExecutionID {
			b.sig.ExecutionID = ""
		}
		if b.sig.ApplicationID != s.ApplicationID {
			b.sig.ApplicationID = objectids.ApplicationID{}
		}
		if b.sig.Stage != s.Stage {
			b.sig.Stage = ""
		}
		return Folded{EventID: b.sig.EventID, NoticeReference: b.sig.NoticeReference, Bucketed: true}
	}
	if len(a.open) < a.maxKeys {
		first := s
		first.Time = t
		first.Count, first.LastSeen = 0, time.Time{}
		a.open[key] = &bucket{sig: first, count: 1, last: t}
		return Folded{EventID: s.EventID, NoticeReference: s.NoticeReference, Bucketed: true}
	}
	// Overflow: the key is lost, the type and reason are kept.
	a.overflowed++
	typeOnly := false
	okey := overflowKey(s, false)
	if _, ok := a.overflow[okey]; !ok && len(a.overflow) >= maxOverflowBuckets {
		typeOnly = true
		okey = overflowKey(s, true)
	}
	b, ok := a.overflow[okey]
	if !ok {
		first := overflowSignal(s, typeOnly)
		first.Time = t
		b = &bucket{sig: first, last: t}
		a.overflow[okey] = b
	}
	b.fold(t)
	// The overflow bucket's event id covers the row. No reference: the
	// overflow signal is many people's and carries none, and the refusal's
	// own would resolve to nothing.
	return Folded{EventID: b.sig.EventID, Bucketed: true}
}

// rollLocked closes the open second when sec is later and returns its
// signals.
func (a *Aggregator) rollLocked(sec int64) []Signal {
	if sec <= a.second {
		return nil
	}
	a.second = sec
	return a.takeLocked()
}

// takeLocked empties both tables and returns their signals with counts.
func (a *Aggregator) takeLocked() []Signal {
	if len(a.open) == 0 && len(a.overflow) == 0 {
		return nil
	}
	out := make([]Signal, 0, len(a.open)+len(a.overflow))
	for _, table := range []map[string]*bucket{a.open, a.overflow} {
		for _, b := range table {
			s := b.sig
			if b.count > 1 {
				s.Count = b.count
				s.LastSeen = b.last.UTC()
				if s.LastSeen.Before(s.Time) {
					s.LastSeen = s.Time
				}
			}
			out = append(out, s)
		}
	}
	clear(a.open)
	clear(a.overflow)
	return out
}

// Flush closes the open second when the clock has moved past it and emits
// its signals; the flusher calls it on every tick.
func (a *Aggregator) Flush() {
	if a == nil {
		return
	}
	at := a.now()
	a.mu.Lock()
	closed := a.rollLocked(at.Unix())
	a.mu.Unlock()
	if len(closed) > 0 {
		a.emit(closed)
	}
}

// FlushAll emits every open bucket now, whatever the clock says (a graceful
// stop).
func (a *Aggregator) FlushAll() {
	if a == nil {
		return
	}
	a.mu.Lock()
	closed := a.takeLocked()
	a.mu.Unlock()
	if len(closed) > 0 {
		a.emit(closed)
	}
}

// Open is the number of open buckets of the current second, overflow
// buckets included (tests).
func (a *Aggregator) Open() (keys, overflow int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.open), len(a.overflow)
}

// Overflowed is the number of signals folded into an overflow bucket.
func (a *Aggregator) Overflowed() int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.overflowed
}
