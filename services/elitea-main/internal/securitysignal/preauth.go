package securitysignal

// Pre-authentication aggregation (ADR-0058 decision 4, "The request path of
// Main", story E0.6b, issue #2630).
//
// A password-spraying client must not drive unbounded writes. A signal
// offered to the buffer's pre-authentication budget first goes through a
// fixed-size aggregation table: equal signals of one client key in one
// second become ONE buffer entry that carries their count, so a flood costs
// one buffer entry per key per second, not one per request.
//
//   - Equal means equal in everything that is stored except the event id,
//     the time and the trace id: the type, the disposition, the attribute
//     value, the severity, the project, the actor, the account identifier,
//     the detector, the labels, the route, the source service, the origin
//     and the client key. The first signal's event id, time and trace id
//     stand for the entry; the entry's count, first_seen and last_seen say
//     how many it stands for and when (signal.count, signal.first_seen,
//     signal.last_seen). A signal that carries what must stay its own (a
//     notice reference, evidence, provenance, a run, a conversation, a
//     locator or a target) is never aggregated and goes to the budget as
//     it is.
//   - Two client key levels (browserauth.ClientKeyLevelsOf): the key (the
//     address for IPv4, the /64 for IPv6) and the prefix above it (the /24,
//     the /48). In one second, one prefix gets at most PrefixKeys entries of
//     its own keys per reason; every further key of that prefix folds into
//     one entry of the prefix itself (client key the /24 or the /48, label
//     aggregation:prefix). A client that rotates /64s inside one /48 costs
//     PrefixKeys+1 entries per second, not one per /64. An IPv4-mapped IPv6
//     key is unmapped first and keys as the IPv4 address it is.
//   - The table is fixed-size and never grows. A sixteenth of it (at least
//     4 places) is kept for overflow entries. When the rest is full, every
//     new key of that second folds into the overflow entry of its type (the
//     type, disposition, attribute value, severity, project, detector and
//     origin: nothing else of the signal is kept, its client key is raised
//     to its prefix, label aggregation:overflow), so a type is never counted
//     as another. A type with no overflow place left takes a budget entry
//     of its own. Every such signal is counted once
//     (elitea_security_signals_preauth_folded_total, reason overflow); the
//     maps behind the table are bounded by the same size.
//   - The table of a second is handed to the budget when the next second
//     starts: by the next offer, or by the buffer's drain tick (every 250 ms
//     by default), whichever comes first, and at shutdown before the final
//     drain. A full budget drops the entry and counts every signal it
//     stands for (buffer_full_preauth), never one per entry.
//
// The rule counters still see every distinct member: an entry stands only
// for signals equal in everything a rule groups by or counts as a member
// (every rule counts distinct members, rules.Rule.Member; an overflow entry
// is the exception the full table makes, and it is counted). Metric labels are the
// bounded reason only, never a client key.

import (
	"context"
	"encoding/binary"
	"hash/maphash"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	browserapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/browserauth"
)

// Aggregation table defaults and bounds (constructor options only: the
// chart keys are E0.10b's, #2635; no environment variable is read here).
const (
	DefaultPreAuthTableSize  = 1024
	MinPreAuthTableSize      = 64
	MaxPreAuthTableSize      = 65536
	DefaultPreAuthPrefixKeys = 16
	MaxPreAuthPrefixKeys     = 1024
)

// The labels an aggregated entry may carry (first, so the 16-label bound of
// ingest never drops them).
const (
	LabelAggregation         = "aggregation:"
	AggregationLevelPrefix   = "prefix"
	AggregationLevelOverflow = "overflow"
)

// Reasons of the fold counter.
const (
	PreAuthFoldKey      = "key"
	PreAuthFoldPrefix   = "prefix"
	PreAuthFoldOverflow = "overflow"
)

// metricPreAuthFolded counts the pre-authentication signals that did not
// take an aggregation entry of their own: folded into an equal entry of
// their key (key), into their prefix's entry (prefix), or into the overflow
// entry of a full table (overflow). The label is reason only. The signals
// are still counted by ingest through the entry's count.
const metricPreAuthFolded = "elitea.security_signal.preauth_folded"

// PreAuthAggregation configures the aggregation table.
type PreAuthAggregation struct {
	// Size is the entries one second holds, the overflow places included; 0
	// means DefaultPreAuthTableSize, a value outside
	// [MinPreAuthTableSize, MaxPreAuthTableSize] is moved to the bound.
	Size int
	// PrefixKeys is how many keys of one prefix get an entry of their own
	// per reason in one second; 0 means DefaultPreAuthPrefixKeys, a value
	// outside [1, MaxPreAuthPrefixKeys] is moved to the bound.
	PrefixKeys int
}

// aggregate is what an aggregation entry stands for. Set by the table
// only: a producer cannot claim a count.
type aggregate struct {
	count       int64
	first, last time.Time
}

// weight is the number of signals an input stands for: its aggregated
// count, else 1.
func weight(in Input) int64 {
	if in.aggregated != nil && in.aggregated.count > 1 {
		return in.aggregated.count
	}
	return 1
}

// weightOf sums the weights of inputs.
func weightOf(inputs []Input) int64 {
	var n int64
	for _, in := range inputs {
		n += weight(in)
	}
	return n
}

// preAuthTable is the fixed-size aggregation table of one second.
//
// The fold path, the hot path of a flood, allocates nothing: the keys are
// 64-bit hashes (hash/maphash, a seed per table) of the reason and the
// parsed client key level, and a hit is confirmed field by field (a
// colliding signal that is not equal takes a budget entry of its own).
// An entry is created (and allocates) at most size times per second.
type preAuthTable struct {
	size, prefixKeys int
	seed             maphash.Seed
	folded           metric.Int64Counter
	foldedOpts       map[string][]metric.AddOption
	// signals is the Prometheus side of the fold count (nil: none).
	signals *SignalMetrics

	mu     sync.Mutex
	second int64
	// entries and meta are the entries of the second, in arrival order;
	// aggs holds their counts (entries[n].aggregated is &aggs[n] until the
	// entry is taken).
	entries []Input
	meta    []entryMeta
	aggs    []aggregate
	// index maps an entry's key hash to its place; prefixes counts, per
	// reason and prefix hash, the keys with an entry of their own. Both
	// hold at most size keys.
	index    map[uint64]int
	prefixes map[uint64]int
	// overflowIdx maps an overflow entry's type hash to its place; at most
	// overflowPlaces of them, in places reserved at the end of the table.
	overflowIdx    map[uint64]int
	overflowPlaces int
}

// entryMeta is what confirms a hash hit: the entry's client key level.
type entryMeta struct {
	key    netip.Prefix
	keyed  bool
	rawKey string
}

func newPreAuthTable(cfg PreAuthAggregation, meter metric.Meter, signals *SignalMetrics) *preAuthTable {
	size := cfg.Size
	if size == 0 {
		size = DefaultPreAuthTableSize
	}
	size = min(max(size, MinPreAuthTableSize), MaxPreAuthTableSize)
	prefixKeys := cfg.PrefixKeys
	if prefixKeys == 0 {
		prefixKeys = DefaultPreAuthPrefixKeys
	}
	prefixKeys = min(max(prefixKeys, 1), MaxPreAuthPrefixKeys)
	t := &preAuthTable{
		size: size, prefixKeys: prefixKeys, seed: maphash.MakeSeed(), signals: signals,
		overflowPlaces: max(4, size/16), overflowIdx: make(map[uint64]int, max(4, size/16)),
		entries: make([]Input, 0, size), meta: make([]entryMeta, 0, size), aggs: make([]aggregate, size),
		index: make(map[uint64]int, size), prefixes: make(map[uint64]int, size),
	}
	if meter == nil {
		meter = otel.Meter("elitea-main")
	}
	if c, err := meter.Int64Counter(metricPreAuthFolded,
		metric.WithDescription("Pre-authentication security signals folded into an aggregation entry, by reason (key, prefix, overflow).")); err == nil {
		t.folded = c
		t.foldedOpts = map[string][]metric.AddOption{}
		for _, r := range []string{PreAuthFoldKey, PreAuthFoldPrefix, PreAuthFoldOverflow} {
			t.foldedOpts[r] = []metric.AddOption{metric.WithAttributeSet(attribute.NewSet(attribute.String("reason", r)))}
		}
	}
	return t
}

func (t *preAuthTable) countFold(reason string) {
	if t.folded != nil {
		t.folded.Add(context.Background(), 1, t.foldedOpts[reason]...)
	}
	t.signals.AddPreAuthFolded(reason, 1)
}

// aggregatable reports an input the table may fold: one with nothing that
// must stay its own.
func aggregatable(in Input) bool {
	return in.crossTenant == nil && in.Summary == nil && in.summaryOf == nil && in.derived == nil &&
		in.fallback == "" && !in.gatewayAPI && in.NoticeReference == "" && in.Evidence == nil &&
		in.Provenance == nil && in.Locator == nil && in.Target == nil && in.ExecutionID == "" &&
		in.ConversationID == ""
}

// hashReason hashes everything stored except the event id, the time, the
// trace id and the client key.
func (t *preAuthTable) hashReason(in Input) uint64 {
	var h maphash.Hash
	h.SetSeed(t.seed)
	str := func(s string) {
		var n [8]byte
		binary.LittleEndian.PutUint64(n[:], uint64(len(s)))
		_, _ = h.Write(n[:])
		_, _ = h.WriteString(s)
	}
	num := func(v int64) {
		var n [8]byte
		binary.LittleEndian.PutUint64(n[:], uint64(v))
		_, _ = h.Write(n[:])
	}
	str(in.Type)
	str(string(in.Disposition))
	str(in.AttributeValue)
	str(string(in.Severity))
	num(in.ProjectID)
	if in.SpansProjects {
		num(1)
	} else {
		num(0)
	}
	str(in.Actor.Type)
	num(in.Actor.UserID)
	str(in.Actor.ID)
	str(in.Actor.Role)
	num(in.TargetUserID)
	str(in.AccountIdentifier)
	if in.AccountIsTarget {
		num(1)
	} else {
		num(0)
	}
	if d := in.Detector; d != nil {
		num(1)
		str(d.Component)
		str(d.Name)
	} else {
		num(0)
	}
	str(in.API)
	str(in.SourceService)
	str(in.Origin)
	str(in.Attribution)
	num(int64(len(in.Labels)))
	for _, l := range in.Labels {
		str(l)
	}
	return h.Sum64()
}

// sameReason confirms a hash hit: a and b are equal in what hashReason
// covers. b's labels may carry the table's aggregation label first.
func sameReason(a, b Input) bool {
	if a.Type != b.Type || a.Disposition != b.Disposition || a.AttributeValue != b.AttributeValue ||
		a.Severity != b.Severity || a.ProjectID != b.ProjectID || a.SpansProjects != b.SpansProjects ||
		a.Actor != b.Actor || a.TargetUserID != b.TargetUserID || a.AccountIdentifier != b.AccountIdentifier || a.AccountIsTarget != b.AccountIsTarget ||
		a.API != b.API || a.SourceService != b.SourceService || a.Origin != b.Origin || a.Attribution != b.Attribution {
		return false
	}
	if (a.Detector == nil) != (b.Detector == nil) || (a.Detector != nil && *a.Detector != *b.Detector) {
		return false
	}
	labels := b.Labels
	if len(labels) > 0 && strings.HasPrefix(labels[0], LabelAggregation) && len(labels) == len(a.Labels)+1 {
		labels = labels[1:]
	}
	return slices.Equal(a.Labels, labels)
}

// combine hashes a reason hash with a client key level.
func (t *preAuthTable) combine(reason uint64, level netip.Prefix, raw string) uint64 {
	var h maphash.Hash
	h.SetSeed(t.seed)
	var n [8]byte
	binary.LittleEndian.PutUint64(n[:], reason)
	_, _ = h.Write(n[:])
	if level.IsValid() {
		a := level.Addr().As16()
		_, _ = h.Write(a[:])
		_ = h.WriteByte(byte(level.Bits()))
	} else {
		_ = h.WriteByte(0xff)
		_, _ = h.WriteString(raw)
	}
	return h.Sum64()
}

// add puts one input in the table at now. It answers the inputs the caller
// hands to the budget: the entries of an earlier second, and an input the
// table cannot hold (a full table with no overflow place for its type, or a
// hash collision), which takes a budget entry of its own.
func (t *preAuthTable) add(in Input, now time.Time) []Input {
	t.mu.Lock()
	defer t.mu.Unlock()
	var due []Input
	// Only a later second rolls the table: a clock that steps back keeps
	// folding into the current one.
	if sec := now.Unix(); sec > t.second {
		due = t.takeLocked()
		t.second = sec
	}
	key, upper, leveled := browserapp.ParseClientKey(in.ClientKey)
	reason := t.hashReason(in)
	var h uint64
	if leveled {
		h = t.combine(reason, key, "")
	} else {
		h = t.combine(reason, netip.Prefix{}, in.ClientKey)
	}
	if n, ok := t.index[h]; ok {
		if t.matches(n, in, key, leveled) {
			t.fold(n, in)
			t.countFold(PreAuthFoldKey)
			return due
		}
		// A different signal with the same hash (vanishingly rare): it
		// takes a budget entry of its own.
		return append(due, in)
	}
	prefixHash, level := uint64(0), ""
	if leveled && key != upper {
		prefixHash = t.combine(reason, upper, "")
		if t.prefixes[prefixHash] >= t.prefixKeys {
			// The prefix has used its keys' share: the key folds into the
			// prefix's own entry.
			if n, ok := t.index[prefixHash]; ok {
				if !t.matches(n, in, upper, true) {
					return append(due, in)
				}
				t.fold(n, in)
				t.countFold(PreAuthFoldPrefix)
				return due
			}
			h, key, level, prefixHash = prefixHash, upper, AggregationLevelPrefix, 0
		}
	}
	if len(t.entries) >= t.size-t.overflowPlaces {
		return t.toOverflow(in, upper, leveled, due)
	}
	if prefixHash != 0 {
		t.prefixes[prefixHash]++
	}
	if level == AggregationLevelPrefix {
		// The first signal of the prefix's entry did not get an entry of
		// its own key.
		t.countFold(PreAuthFoldPrefix)
	}
	t.index[h] = len(t.entries)
	t.create(in, key, leveled, level)
	return due
}

// matches confirms that entry n is in's: the same reason and key level.
func (t *preAuthTable) matches(n int, in Input, key netip.Prefix, leveled bool) bool {
	m := t.meta[n]
	if m.keyed != leveled || (leveled && m.key != key) || (!leveled && m.rawKey != in.ClientKey) {
		return false
	}
	return sameReason(in, t.entries[n])
}

// create adds in as a new entry keyed at key (when leveled), with the
// aggregation label of level (none for a key of its own).
func (t *preAuthTable) create(in Input, key netip.Prefix, leveled bool, level string) {
	n := len(t.entries)
	m := entryMeta{keyed: leveled, key: key}
	if leveled {
		// The canonical form of the key level: an IPv4-mapped address is
		// the IPv4 address, an IPv6 address its /64.
		in.ClientKey = browserapp.ClientKeyString(key)
	} else {
		m.rawKey = in.ClientKey
	}
	if level != "" {
		in.Labels = withAggregationLabel(in.Labels, level)
	}
	t.aggs[n] = aggregate{count: 1, first: in.Time, last: in.Time}
	in.aggregated = &t.aggs[n]
	t.entries = append(t.entries, in)
	t.meta = append(t.meta, m)
}

// toOverflow handles a signal of a full table: it folds into the overflow
// entry of its type (the type, disposition, attribute value, severity,
// project, detector, origin and first reason label; client key raised to
// its prefix, nothing else of the signal kept, label aggregation:overflow),
// created in one of
// the overflowPlaces reserved for them. When every reserved place holds
// another type, the signal takes a budget entry of its own, so a type is
// never counted as another. Counted once, reason overflow.
func (t *preAuthTable) toOverflow(in Input, upper netip.Prefix, leveled bool, due []Input) []Input {
	t.countFold(PreAuthFoldOverflow)
	h := t.hashOverflow(in)
	if n, ok := t.overflowIdx[h]; ok && sameOverflow(t.entries[n], in) {
		t.fold(n, in)
		return due
	}
	if _, taken := t.overflowIdx[h]; taken || len(t.entries) >= t.size {
		return append(due, in)
	}
	o := Input{
		EventID: in.EventID, Time: in.Time, TraceID: in.TraceID, ProjectID: in.ProjectID,
		Type: in.Type, Disposition: in.Disposition, AttributeValue: in.AttributeValue, Severity: in.Severity,
		Detector: in.Detector, Origin: in.Origin, ClientKey: in.ClientKey,
		Actor:   InputActor{Type: "unknown", Role: in.Actor.Role},
		preAuth: in.preAuth,
	}
	if reason := firstReasonLabel(in.Labels); reason != "" {
		// A reason is never counted as another: a flood of requests that
		// carried no credential does not absorb failed sign-ins (#2358).
		o.Labels = []string{reason}
	}
	t.overflowIdx[h] = len(t.entries)
	t.create(o, upper, leveled, AggregationLevelOverflow)
	return due
}

// hashOverflow hashes what an overflow entry keeps of a signal.
func (t *preAuthTable) hashOverflow(in Input) uint64 {
	var h maphash.Hash
	h.SetSeed(t.seed)
	for _, v := range []string{in.Type, string(in.Disposition), in.AttributeValue, string(in.Severity), in.Origin, firstReasonLabel(in.Labels)} {
		_, _ = h.WriteString(v)
		_ = h.WriteByte(0)
	}
	var n [8]byte
	binary.LittleEndian.PutUint64(n[:], uint64(in.ProjectID))
	_, _ = h.Write(n[:])
	if d := in.Detector; d != nil {
		_, _ = h.WriteString(d.Component)
		_ = h.WriteByte(0)
		_, _ = h.WriteString(d.Name)
	}
	return h.Sum64()
}

// sameOverflow confirms an overflow entry is in's type.
func sameOverflow(o, in Input) bool {
	if o.Type != in.Type || o.Disposition != in.Disposition || o.AttributeValue != in.AttributeValue ||
		o.Severity != in.Severity || o.Origin != in.Origin || o.ProjectID != in.ProjectID ||
		firstReasonLabel(o.Labels) != firstReasonLabel(in.Labels) {
		return false
	}
	return (o.Detector == nil) == (in.Detector == nil) && (o.Detector == nil || *o.Detector == *in.Detector)
}

// fold counts in into entry n.
func (t *preAuthTable) fold(n int, in Input) {
	a := &t.aggs[n]
	a.count++
	if in.Time.Before(a.first) {
		a.first = in.Time
	}
	if in.Time.After(a.last) {
		a.last = in.Time
	}
}

// withAggregationLabel puts the aggregation level first, replacing one a
// producer named: the level is the table's to say.
func withAggregationLabel(labels []string, level string) []string {
	out := make([]string, 0, len(labels)+1)
	out = append(out, LabelAggregation+level)
	for _, l := range labels {
		if !strings.HasPrefix(l, LabelAggregation) {
			out = append(out, l)
		}
	}
	return out
}

// takeDue answers the entries of a second before now's, and nothing while
// now is still in the table's second.
func (t *preAuthTable) takeDue(now time.Time) []Input {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if now.Unix() <= t.second {
		return nil
	}
	return t.takeLocked()
}

// takeAll answers every entry, the current second's included (shutdown).
func (t *preAuthTable) takeAll() []Input {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.takeLocked()
}

// takeLocked empties the table. Each entry taken gets its own copy of its
// count: the table's places are reused by the next second.
func (t *preAuthTable) takeLocked() []Input {
	if len(t.entries) == 0 {
		return nil
	}
	out := make([]Input, len(t.entries))
	copy(out, t.entries)
	for n := range out {
		a := t.aggs[n]
		out[n].aggregated = &a
	}
	clear(t.entries)
	t.entries = t.entries[:0]
	clear(t.meta)
	t.meta = t.meta[:0]
	clear(t.index)
	clear(t.prefixes)
	clear(t.overflowIdx)
	return out
}

// len is the entries the table holds now (tests).
func (t *preAuthTable) len() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.entries)
}

// firstReasonLabel is a signal's first reason label, or "".
func firstReasonLabel(labels []string) string {
	for _, l := range labels {
		if strings.HasPrefix(l, LabelReason) {
			return l
		}
	}
	return ""
}
