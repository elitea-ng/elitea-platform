package securitysignalclient

// Reporter-side aggregation (ADR-0058 decision 4, the rule of E0.6b #2630,
// for the reporters of E2.4d #2363).
//
// A reported signal skips Main's own pre-authentication aggregation and its
// ledger row caps: it reaches ingest as the reporter sent it. A reporter
// that reports refusals of callers it has not authenticated (the
// sub-application host) therefore folds them itself, with the same rule:
//
//   - Equal signals (equal type, disposition, project, actor, labels and
//     client key) of one second become ONE signal carrying their count, its
//     first and last occurrence (Count, FirstSeen, OccurredAt).
//   - Two client key levels: the key (an IPv4 address, an IPv6 /64) and the
//     prefix above it (the /24, the /48). In one second, one prefix gets at
//     most PrefixKeys keys of its own per reason; every further key of that
//     prefix folds into one entry of the prefix itself (client key the /24
//     or the /48, label aggregation:prefix). A client key that is not an
//     address has no prefix level.
//   - The table is fixed-size: Size entries per second, a sixteenth of them
//     (at least 4) kept for overflow entries. When the rest is full, every
//     new key folds into the overflow entry of its reason (no client key,
//     label aggregation:overflow). A reason with no overflow place left is
//     dropped and counted (reason table_full); so is the part of an entry's
//     count above the service's MaxCount bound.
//   - The window of a second is handed to the Reporter when the next second
//     starts: by the next Offer, or by the flush tick, whichever comes
//     first, and at Close. A signal time ahead of the clock is taken as
//     now; after Close every signal is handed on at once.
//
// Offer never blocks on Main: it takes a mutex, and the Reporter (a
// *Client) only queues.

import (
	"context"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Aggregation defaults and bounds.
const (
	DefaultAggregateSize       = 256
	MinAggregateSize           = 16
	MaxAggregateSize           = 65536
	DefaultAggregatePrefixKeys = 16
	MaxAggregatePrefixKeys     = 1024
	// MaxCount is the service's bound on one summary's count.
	MaxCount = 1_000_000
)

// The aggregation labels (first, so the service's 16-label bound keeps
// them; a caller's labels plus this one must stay within it).
const (
	LabelAggregationPrefix   = "aggregation:prefix"
	LabelAggregationOverflow = "aggregation:overflow"
)

// ReasonTableFull: the aggregation table had no place for the signal.
const ReasonTableFull = "table_full"

// Reporter takes one signal and never blocks (*Client).
type Reporter interface {
	Report(Signal) bool
}

// AggregatorConfig sizes an Aggregator.
type AggregatorConfig struct {
	// Size is the entries one second holds, the overflow places included;
	// 0 means DefaultAggregateSize, other values are moved into
	// [MinAggregateSize, MaxAggregateSize].
	Size int
	// PrefixKeys is how many keys of one prefix get an entry of their own
	// per reason in one second; 0 means DefaultAggregatePrefixKeys, other
	// values are moved into [1, MaxAggregatePrefixKeys].
	PrefixKeys int
	// Tick is how often a finished second is handed on without an Offer;
	// 0 means 250ms.
	Tick time.Duration
	// Now is the clock; nil means time.Now (tests set it).
	Now func() time.Time
	// Dropped, when set, counts what the table drops (a *Client's drop
	// counter is used when the Reporter is one).
	Dropped func(reason string, n int)
}

// Aggregator folds signals per second before they reach the Reporter.
type Aggregator struct {
	out        Reporter
	size       int
	prefixKeys int
	overflow   int
	now        func() time.Time
	dropped    func(string, int)
	drops      atomic.Int64

	mu      sync.Mutex
	second  int64
	entries []*aggEntry
	index   map[string]int
	// prefixes counts, per reason and prefix, the keys with an entry of
	// their own; overflowIdx maps a reason to its overflow entry.
	prefixes    map[string]int
	overflowIdx map[string]int

	stop   chan struct{}
	done   chan struct{}
	once   sync.Once
	closed bool // guarded by mu: after Close, Offer hands each signal on at once
}

type aggEntry struct {
	signal      Signal
	count       int64
	first, last time.Time
}

// NewAggregator starts an aggregator in front of out.
func NewAggregator(out Reporter, cfg AggregatorConfig) *Aggregator {
	size := cfg.Size
	if size == 0 {
		size = DefaultAggregateSize
	}
	size = min(max(size, MinAggregateSize), MaxAggregateSize)
	prefixKeys := cfg.PrefixKeys
	if prefixKeys == 0 {
		prefixKeys = DefaultAggregatePrefixKeys
	}
	prefixKeys = min(max(prefixKeys, 1), MaxAggregatePrefixKeys)
	tick := cfg.Tick
	if tick <= 0 {
		tick = 250 * time.Millisecond
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	dropped := cfg.Dropped
	if dropped == nil {
		if c, ok := out.(*Client); ok {
			dropped = c.drop
		}
	}
	a := &Aggregator{
		out: out, size: size, prefixKeys: prefixKeys, overflow: max(4, size/16), now: now, dropped: dropped,
		stop: make(chan struct{}), done: make(chan struct{}),
	}
	a.reset(0)
	go a.run(tick)
	return a
}

func (a *Aggregator) reset(second int64) {
	a.second = second
	a.entries = make([]*aggEntry, 0, a.size)
	a.index = make(map[string]int, a.size)
	a.prefixes = make(map[string]int, a.size)
	a.overflowIdx = make(map[string]int, a.overflow)
}

func (a *Aggregator) run(tick time.Duration) {
	defer close(a.done)
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			a.flushIfDue()
		case <-a.stop:
			return
		}
	}
}

// Offer folds one signal into the current second. It never blocks on Main.
func (a *Aggregator) Offer(s Signal) {
	now := a.now()
	at := s.OccurredAt
	if at.IsZero() || at.After(now) {
		// A time ahead of the clock would hold the window open until the
		// clock reached it; it is taken as now.
		at = now
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		single := s
		single.OccurredAt, single.Count, single.FirstSeen = at, 0, time.Time{}
		a.out.Report(single)
		return
	}
	var due []*aggEntry
	if sec := at.Unix(); sec != a.second {
		if sec > a.second {
			due = a.entries
			a.reset(sec)
		} else {
			// A late signal of an earlier second joins the current one.
			at = time.Unix(a.second, 0)
		}
	}
	a.add(s, at)
	a.mu.Unlock()
	a.emit(due)
}

// add puts s in the table; a.mu is held.
func (a *Aggregator) add(s Signal, at time.Time) {
	reason := reasonKey(s)
	key, prefix, leveled := clientKeyLevels(s.ClientKey)
	if !leveled {
		key = s.ClientKey
	}
	if n, ok := a.index[reason+"\x01"+key]; ok {
		a.fold(n, at)
		return
	}
	if leveled && a.prefixes[reason+"\x01"+prefix] >= a.prefixKeys {
		// The prefix has its keys: fold into the prefix's own entry.
		if n, ok := a.index[reason+"\x02"+prefix]; ok {
			a.fold(n, at)
			return
		}
		if a.room() {
			a.index[reason+"\x02"+prefix] = a.put(s, prefix, LabelAggregationPrefix, at)
			return
		}
		a.toOverflow(s, reason, at)
		return
	}
	if !a.room() {
		a.toOverflow(s, reason, at)
		return
	}
	a.index[reason+"\x01"+key] = a.put(s, key, "", at)
	if leveled {
		a.prefixes[reason+"\x01"+prefix]++
	}
}

// room: a place outside the overflow places is free.
func (a *Aggregator) room() bool {
	return len(a.entries)-len(a.overflowIdx) < a.size-a.overflow
}

func (a *Aggregator) toOverflow(s Signal, reason string, at time.Time) {
	if n, ok := a.overflowIdx[reason]; ok {
		a.fold(n, at)
		return
	}
	if len(a.overflowIdx) >= a.overflow {
		a.drop(ReasonTableFull, 1)
		return
	}
	a.overflowIdx[reason] = a.put(s, "", LabelAggregationOverflow, at)
}

func (a *Aggregator) put(s Signal, clientKey, label string, at time.Time) int {
	labels := make([]string, 0, len(s.Labels)+1)
	if label != "" {
		labels = append(labels, label)
	}
	labels = append(labels, s.Labels...)
	e := &aggEntry{signal: Signal{
		Type: s.Type, Disposition: s.Disposition, ProjectID: s.ProjectID, ActorUserID: s.ActorUserID,
		Labels: labels, ClientKey: clientKey,
	}, count: 1, first: at, last: at}
	a.entries = append(a.entries, e)
	return len(a.entries) - 1
}

func (a *Aggregator) fold(n int, at time.Time) {
	e := a.entries[n]
	if e.count >= MaxCount {
		a.drop(ReasonTableFull, 1)
		return
	}
	e.count++
	if at.Before(e.first) {
		e.first = at
	}
	if at.After(e.last) {
		e.last = at
	}
}

func (a *Aggregator) drop(reason string, n int) {
	a.drops.Add(int64(n))
	if a.dropped != nil {
		a.dropped(reason, n)
	}
}

// Dropped is how many signals the table dropped (tests and health).
func (a *Aggregator) Dropped() int64 { return a.drops.Load() }

func (a *Aggregator) flushIfDue() {
	a.mu.Lock()
	var due []*aggEntry
	if sec := a.now().Unix(); sec > a.second && len(a.entries) > 0 {
		due = a.entries
		a.reset(sec)
	}
	a.mu.Unlock()
	a.emit(due)
}

// Flush hands the current second on now.
func (a *Aggregator) Flush() {
	a.mu.Lock()
	due := a.entries
	a.reset(a.second)
	a.mu.Unlock()
	a.emit(due)
}

func (a *Aggregator) emit(entries []*aggEntry) {
	for _, e := range entries {
		s := e.signal
		s.OccurredAt = e.last
		if e.count > 1 {
			s.Count, s.FirstSeen = e.count, e.first
		}
		a.out.Report(s)
	}
}

// Close stops the flush tick and hands on what the table holds, always,
// even when ctx ends before the tick stopped (the hand-on never blocks).
// After Close, Offer hands each signal on at once, unfolded. The Reporter
// is not closed.
func (a *Aggregator) Close(ctx context.Context) error {
	a.once.Do(func() { close(a.stop) })
	a.mu.Lock()
	a.closed = true
	a.mu.Unlock()
	var err error
	select {
	case <-a.done:
	case <-ctx.Done():
		err = ctx.Err()
	}
	a.Flush()
	return err
}

// reasonKey is everything of s that makes two signals equal, except the
// client key.
func reasonKey(s Signal) string {
	var b strings.Builder
	b.WriteString(s.Type)
	b.WriteByte(0)
	b.WriteString(s.Disposition)
	b.WriteByte(0)
	b.WriteString(strconv.FormatInt(s.ProjectID, 10))
	b.WriteByte(0)
	b.WriteString(strconv.FormatInt(s.ActorUserID, 10))
	for _, l := range s.Labels {
		b.WriteByte(0)
		b.WriteString(l)
	}
	return b.String()
}

// ClientKeyOf is the client key of an address, as Main keys it: the IPv4
// address, or the IPv6 /64 (an IPv4-mapped address is the IPv4 address);
// empty for an invalid address.
func ClientKeyOf(address netip.Addr) string {
	if !address.IsValid() {
		return ""
	}
	key, _, _ := levelsOf(address)
	return key
}

// clientKeyLevels reads a client key as its key and prefix level, in the
// canonical text Main's own aggregation writes (browserauth.ClientKeyString):
// the IPv4 address or the IPv6 /64, and the /24 or the /48. ok is false for
// a key that is not an address or a /64.
func clientKeyLevels(k string) (key, prefix string, ok bool) {
	if k == "" {
		return "", "", false
	}
	if a, err := netip.ParseAddr(k); err == nil && a.Zone() == "" {
		return levelsOf(a)
	}
	p, err := netip.ParsePrefix(k)
	if err != nil || !p.Addr().Is6() || p.Addr().Is4In6() || p.Bits() != 64 {
		return "", "", false
	}
	return levelsOf(p.Addr())
}

func levelsOf(a netip.Addr) (key, prefix string, ok bool) {
	a = a.Unmap().WithZone("")
	if a.Is4() {
		upper, _ := a.Prefix(24)
		return a.String(), upper.String(), true
	}
	k, _ := a.Prefix(64)
	upper, _ := a.Prefix(48)
	return k.String(), upper.String(), true
}
