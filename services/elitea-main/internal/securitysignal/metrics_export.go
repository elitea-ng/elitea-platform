package securitysignal

// The signal metrics Main serves on its metrics listener (ADR-0058 decision
// 9 "Prometheus", story E0.11a, issue #2338).
//
// SignalMetrics is hand-written Prometheus text, like the breaker's and the
// audit export's writers: the main metrics listener
// (ELITEA_AUDIT_EXPORT_METRICS_ADDR) serves it after their figures. It holds
// four families:
//
//   - elitea_security_signals_total{category,type,severity,confidence,
//     disposition,component}: every raw signal ingest accepted (a new ledger
//     row, a signal folded into a coalescing window, a signal whose person
//     was withheld), derived.* signals included. Not counted: a duplicate
//     (it was counted the first time), a rejection (dropped_total counts
//     it) and the window sweeper's summary row (it stands for signals that
//     were each counted when they were folded, so counting it would count
//     them twice).
//   - elitea_security_signals_dropped_total{reason}: signals lost before the
//     ledger (the request-path buffer's reasons), signals ingest rejected
//     (rejected_<reason>) and values ingest removed from a stored signal
//     (field_<reason>; the signal itself is stored).
//   - elitea_security_signal_ingest_lag_seconds{source}: how long the oldest
//     signal accepted and not yet ingested has waited, per source (buffer:
//     the request-path buffer; gateway_stream and gateway_volume_stream: the
//     batch of the drain of the gateway's content or volume stream, by
//     stream timestamp). 0 when nothing waits.
//   - elitea_security_signals_capped_total{reason}: pre-authentication
//     signals the ledger row cap kept out of the ledger (rowcap.go; reason
//     row_cap_key or row_cap_prefix). They are not lost: the rule counters
//     saw them and elitea_security_signals_total counts them, so they are
//     not in the dropped counter and raise no platform.signal_dropped.
//   - elitea_security_signals_preauth_folded_total{reason}: pre-authentication
//     signals the aggregation table folded into an entry that is not their
//     own key's first (preauth.go; reason key, prefix or overflow). Counted
//     through their entry by every other family; overflow says the table
//     was full.
//   - elitea_security_signals_author_claim_refused_total{reason}: author
//     claims of gateway prompt-attack signals ingest refused (not_author,
//     unverifiable) and author marks found missing (mark_missing; counted
//     only); author_claim.go, E1.18b #2652.
//   - elitea_security_signals_reconciled_total: signals the reconcile
//     routine backfilled (E1.9a #2350, E1.9b #2649 increment it; it is
//     exported at zero until then so its alert can evaluate).
//
// Every label value comes from a closed table below (owner decision
// 2026-12-04): a value outside its table is counted as "other" and never
// becomes a new label value. There is no user, project, agent or free-text
// label, and no label may be added without an ADR change
// (metrics_test.go enforces the six labels of the signal counter).
//
// Counts live per replica; Prometheus sums. A count is taken when ingest
// returns: a caller's transaction that later rolls back does not undo it.

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// The metric names (fixed by ADR-0058; never renamed).
const (
	MetricSignalsTotal      = "elitea_security_signals_total"
	MetricSignalsDropped    = "elitea_security_signals_dropped_total"
	MetricIngestLag         = "elitea_security_signal_ingest_lag_seconds"
	MetricSignalsReconciled = "elitea_security_signals_reconciled_total"
	MetricSignalsCapped     = "elitea_security_signals_capped_total"
	MetricPreAuthFolded     = "elitea_security_signals_preauth_folded_total"
	// MetricFeedFrames counts the live feed's frames by outcome (feed.go).
	MetricFeedFrames = "elitea_security_signal_feed_frames_total"
)

// FeedOutcomes is the closed set of the outcome label of
// elitea_security_signal_feed_frames_total.
var FeedOutcomes = []string{"published", "publish_failed", "dropped", "expired"}

// CappedReasons is the closed set of the reason label of
// elitea_security_signals_capped_total (rowcap.go).
var CappedReasons = []string{RowCapKey, RowCapPrefix}

// PreAuthFoldReasons is the closed set of the reason label of
// elitea_security_signals_preauth_folded_total (preauth.go).
var PreAuthFoldReasons = []string{PreAuthFoldKey, PreAuthFoldPrefix, PreAuthFoldOverflow}

// SignalMetricLabels are the six labels of elitea_security_signals_total
// (ADR-0058 decision 9), in exposition order. Never add one without an ADR
// change.
var SignalMetricLabels = []string{"category", "type", "severity", "confidence", "disposition", "component"}

// MetricOther is the label value of anything outside its closed table.
const MetricOther = "other"

// MetricComponents is the closed set of the component label: the producing
// workload.
var MetricComponents = []string{"main", "gateway", "worker", "egress", "scheduler", "subapp", "desktop"}

// detectorComponents maps each declared detector component to its
// producing workload. A detector component not in this table counts as
// "other"; metrics_test.go fails when the registry declares a component
// that has no row here.
var detectorComponents = map[string]string{
	"main":              "main",
	"gateway-guardrail": "gateway",
	// The gateway's admission refusals and provider filter results
	// (#2346, #2354).
	"gateway-admission":       "gateway",
	"gateway-provider-filter": "gateway",
}

// The lag sources (the source label of the lag gauge).
const (
	LagSourceBuffer        = "buffer"
	LagSourceGatewayStream = "gateway_stream"
	// LagSourceGatewayVolumeStream is the drain of the gateway's volume
	// stream (resource.*, access.authn_*; E1.20a #2569), reported apart so a
	// flood there does not hide the content stream's lag.
	LagSourceGatewayVolumeStream = "gateway_volume_stream"
)

// LagSources is the closed set of the source label.
var LagSources = []string{LagSourceBuffer, LagSourceGatewayStream, LagSourceGatewayVolumeStream}

// rejectionReasons is the closed set of ingest rejection reasons
// (RejectError.Reason); each is exported as dropped reason
// "rejected_<reason>". metrics_test.go fails when the code rejects with a
// reason missing here.
var rejectionReasons = []string{
	"type", "disposition", "attribute", "severity", "detector", "entry",
	ReasonKeyMissing, ReasonSeverityOverrides, ReasonProject, ReasonCategoryDisabled, ReasonStoreDisabled,
}

// fieldDropReasons is the closed set of FieldDrop reasons; each is exported
// as dropped reason "field_<reason>".
var fieldDropReasons = []string{DropGrammar, DropTooMany, DropNoMatch, DropLookupFailed, DropUntrustedOrigin}

// bufferDropReasons are the request-path buffer's reasons, exported as
// they are.
var bufferDropReasons = []string{DropBufferFullPreAuth, DropBufferFullAuthed, DropIngestError, DropClosed, DropShutdownDeadline}

// DroppedReasons is the closed set of the reason label of
// elitea_security_signals_dropped_total (without "other").
func DroppedReasons() []string {
	out := slices.Clone(bufferDropReasons)
	for _, r := range rejectionReasons {
		out = append(out, "rejected_"+r)
	}
	for _, r := range fieldDropReasons {
		out = append(out, "field_"+r)
	}
	return out
}

// signalSeries is one label set of elitea_security_signals_total.
type signalSeries struct {
	category, typ, severity, confidence, disposition, component string
}

// LagFunc reports how long the oldest signal of a source has waited at now;
// 0 when nothing waits.
type LagFunc func(now time.Time) time.Duration

// SignalMetrics holds the signal metrics of one replica. A nil
// *SignalMetrics counts nothing and writes nothing.
type SignalMetrics struct {
	registry *Registry
	now      func() time.Time
	dropOK   map[string]bool

	mu      sync.Mutex
	signals map[signalSeries]uint64
	dropped map[string]uint64
	capped  map[string]uint64
	folded  map[string]uint64
	// authorClaims counts the author claims ingest refused, and the marks
	// it found missing (author_claim.go).
	authorClaims map[string]uint64
	lag          map[string]LagFunc

	reconciled atomic.Uint64
	// feed is the live feed's stats source (SetFeedStats); nil reads zero.
	feed atomic.Pointer[func() FeedStats]
}

// NewSignalMetrics builds the metrics for a registry (nil: Builtin()). The
// series of every registry row (type, disposition, default severity) for
// each confidence and the components main and gateway exist at zero from
// the first scrape, so increase() sees a first event; so does every
// dropped reason.
func NewSignalMetrics(registry *Registry) *SignalMetrics {
	if registry == nil {
		registry = Builtin()
	}
	m := &SignalMetrics{
		registry: registry, now: time.Now, dropOK: map[string]bool{},
		signals: map[signalSeries]uint64{}, dropped: map[string]uint64{}, lag: map[string]LagFunc{},
		capped: map[string]uint64{}, folded: map[string]uint64{}, authorClaims: map[string]uint64{},
	}
	for _, r := range AuthorClaimReasons {
		m.authorClaims[r] = 0
	}
	for _, r := range CappedReasons {
		m.capped[r] = 0
	}
	for _, r := range PreAuthFoldReasons {
		m.folded[r] = 0
	}
	for _, r := range DroppedReasons() {
		m.dropOK[r] = true
		m.dropped[r] = 0
	}
	for _, t := range registry.Types() {
		for _, row := range t.Severity {
			for _, c := range []Confidence{ConfidenceLow, ConfidenceMedium, ConfidenceHigh} {
				for _, component := range []string{"main", "gateway"} {
					m.signals[signalSeries{
						category: t.Category(), typ: t.Name, severity: string(row.Severity),
						confidence: string(c), disposition: string(row.Disposition), component: component,
					}] = 0
				}
			}
		}
	}
	return m
}

// seriesOf maps a prepared signal to its label set, every value from its
// closed table.
func (m *SignalMetrics) seriesOf(p prepared) signalSeries {
	s := signalSeries{
		category: MetricOther, typ: MetricOther, severity: MetricOther,
		confidence:  string(metricConfidence(p.confidence, p.origin)),
		disposition: MetricOther, component: metricComponent(p.in),
	}
	if t, ok := m.registry.Lookup(p.in.Type); ok {
		s.typ, s.category = t.Name, t.Category()
	}
	if p.severity.Valid() {
		s.severity = string(p.severity)
	}
	if p.in.Disposition.Valid() {
		s.disposition = string(p.in.Disposition)
	}
	return s
}

// metricConfidence is the confidence label: the detector's declared
// confidence; for a signal with no detector, high when Main recorded it
// itself (origin server, the rule the evaluator uses) and low when a
// client reported it.
func metricConfidence(c Confidence, origin string) Confidence {
	if c.Valid() {
		return c
	}
	if c != "" {
		return MetricOther
	}
	if origin == "" || origin == OriginServer {
		return ConfidenceHigh
	}
	return ConfidenceLow
}

// metricComponent is the component label: the gateway for a signal of the
// gateway stream; else the workload of the declared detector component;
// else main, where the signal was produced.
func metricComponent(in Input) string {
	if in.producer != "" {
		if slices.Contains(MetricComponents, in.producer) {
			return in.producer
		}
		return MetricOther
	}
	if d := in.Detector; d != nil {
		if w, ok := detectorComponents[d.Component]; ok {
			return w
		}
		return MetricOther
	}
	return "main"
}

// countSignal counts one accepted raw signal, now or, under
// WithDeferredCounts, when the caller's transaction committed.
func (m *SignalMetrics) countSignal(ctx context.Context, p prepared) {
	if m == nil || p.in.summaryOf != nil || p.in.Summary != nil {
		return
	}
	s := m.seriesOf(p)
	// An aggregation entry counts every signal it stands for (preauth.go).
	n := uint64(weight(p.in))
	if d := deferredFrom(ctx, m); d != nil {
		d.add(func() { m.addSignal(s, n) })
		return
	}
	m.addSignal(s, n)
}

func (m *SignalMetrics) addSignal(s signalSeries, n uint64) {
	m.mu.Lock()
	m.signals[s] += n
	m.mu.Unlock()
}

// AddDropped counts n dropped signals under reason; a reason outside
// DroppedReasons is counted as "other".
func (m *SignalMetrics) AddDropped(reason string, n int64) {
	if m == nil || n <= 0 {
		return
	}
	if !m.dropOK[reason] {
		reason = MetricOther
	}
	m.mu.Lock()
	m.dropped[reason] += uint64(n)
	m.mu.Unlock()
}

// addClosed adds n to the series reason of a family with a closed reason
// table (prepared at zero by NewSignalMetrics); a reason outside it is
// counted as "other".
func (m *SignalMetrics) addClosed(family map[string]uint64, reason string, n int64) {
	if m == nil || n <= 0 {
		return
	}
	m.mu.Lock()
	if _, ok := family[reason]; !ok {
		reason = MetricOther
	}
	family[reason] += uint64(n)
	m.mu.Unlock()
}

// countCapped counts n signals the row cap kept out of the ledger
// (deferred like countSignal: a rolled-back batch counts nothing).
func (m *SignalMetrics) countCapped(ctx context.Context, reason string, n int64) {
	if m == nil {
		return
	}
	if d := deferredFrom(ctx, m); d != nil {
		d.add(func() { m.addClosed(m.capped, reason, n) })
		return
	}
	m.addClosed(m.capped, reason, n)
}

// AddPreAuthFolded counts n signals the aggregation table folded.
func (m *SignalMetrics) AddPreAuthFolded(reason string, n int64) {
	if m == nil {
		return
	}
	m.addClosed(m.folded, reason, n)
}

// countRejected counts one rejection by its reason (deferred like
// countSignal).
func (m *SignalMetrics) countRejected(ctx context.Context, reason string, n int64) {
	m.addDroppedCtx(ctx, "rejected_"+reason, n)
}

// countFieldDrop counts one value removed from a stored signal (deferred
// like countSignal).
func (m *SignalMetrics) countFieldDrop(ctx context.Context, d FieldDrop) {
	m.addDroppedCtx(ctx, "field_"+d.Reason, 1)
}

func (m *SignalMetrics) addDroppedCtx(ctx context.Context, reason string, n int64) {
	if m == nil {
		return
	}
	if d := deferredFrom(ctx, m); d != nil {
		d.add(func() { m.AddDropped(reason, n) })
		return
	}
	m.AddDropped(reason, n)
}

// DeferredCounts holds the counts ingest takes inside a transaction the
// caller owns and retries (the request-path buffer, the gateway stream
// drain), so a batch whose transaction fails and is ingested again is
// counted once: Commit applies them after the transaction committed,
// Discard drops them.
type DeferredCounts struct {
	mu      sync.Mutex
	metrics *SignalMetrics
	pending []func()
}

type deferredKey struct{}

// WithDeferredCounts returns a context under which ingest's counts into m
// wait for Commit.
func WithDeferredCounts(ctx context.Context, m *SignalMetrics) (context.Context, *DeferredCounts) {
	d := &DeferredCounts{metrics: m}
	return context.WithValue(ctx, deferredKey{}, d), d
}

func deferredFrom(ctx context.Context, m *SignalMetrics) *DeferredCounts {
	if ctx == nil {
		return nil
	}
	d, _ := ctx.Value(deferredKey{}).(*DeferredCounts)
	if d == nil || d.metrics != m {
		return nil
	}
	return d
}

func (d *DeferredCounts) add(f func()) {
	d.mu.Lock()
	d.pending = append(d.pending, f)
	d.mu.Unlock()
}

// Commit applies the held counts once.
func (d *DeferredCounts) Commit() {
	if d == nil {
		return
	}
	d.mu.Lock()
	pending := d.pending
	d.pending = nil
	d.mu.Unlock()
	for _, f := range pending {
		f()
	}
}

// Discard drops the held counts: the transaction did not commit and its
// signals will be ingested (and counted) again, or were counted lost.
func (d *DeferredCounts) Discard() {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.pending = nil
	d.mu.Unlock()
}

// AddReconciled counts n signals the reconcile routine backfilled
// (E1.9a, E1.9b).
func (m *SignalMetrics) AddReconciled(n int64) {
	if m == nil || n <= 0 {
		return
	}
	m.reconciled.Add(uint64(n))
}

// SetLagSource installs the lag report of a source (one of LagSources; any
// other is ignored), replacing the previous one; nil removes it. The
// request-path buffer and the gateway stream drain install theirs.
func (m *SignalMetrics) SetLagSource(source string, f LagFunc) {
	if m == nil || !slices.Contains(LagSources, source) {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if f == nil {
		delete(m.lag, source)
		return
	}
	m.lag[source] = f
}

// Lag is the lag of a source now; 0 when it has no report.
func (m *SignalMetrics) Lag(source string) time.Duration {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	f := m.lag[source]
	m.mu.Unlock()
	if f == nil {
		return 0
	}
	return max(f(m.now()), 0)
}

// SetFeedStats installs the live feed's stats source (Feed.Stats); nil
// removes it, and the family reads zero.
func (m *SignalMetrics) SetFeedStats(f func() FeedStats) {
	if m == nil {
		return
	}
	if f == nil {
		m.feed.Store(nil)
		return
	}
	m.feed.Store(&f)
}

// feedStats reads the live feed's stats now.
func (m *SignalMetrics) feedStats() FeedStats {
	if f := m.feed.Load(); f != nil {
		return (*f)()
	}
	return FeedStats{}
}

// Handler serves GET /metrics with these metrics alone (tests; Main serves
// them on the audit export's listener).
func (m *SignalMetrics) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_ = m.WriteTextContext(r.Context(), w)
	})
}

// WriteTextContext writes the exposition (auditexport.ExtraMetrics).
func (m *SignalMetrics) WriteTextContext(_ context.Context, w io.Writer) error {
	if m == nil {
		return nil
	}
	lags := make(map[string]time.Duration, len(LagSources))
	for _, source := range LagSources {
		lags[source] = m.Lag(source)
	}
	var b strings.Builder
	m.mu.Lock()
	series := make([]signalSeries, 0, len(m.signals))
	for s := range m.signals {
		series = append(series, s)
	}
	sort.Slice(series, func(i, j int) bool { return series[i].less(series[j]) })
	b.WriteString("# HELP " + MetricSignalsTotal + " Security signals ingest accepted (new ledger rows, coalesced, capped and withheld signals; not duplicates, rejections or window summaries), by category, type, severity, confidence, disposition and producing component.\n")
	b.WriteString("# TYPE " + MetricSignalsTotal + " counter\n")
	for _, s := range series {
		fmt.Fprintf(&b, "%s{category=%q,type=%q,severity=%q,confidence=%q,disposition=%q,component=%q} %d\n",
			MetricSignalsTotal, s.category, s.typ, s.severity, s.confidence, s.disposition, s.component, m.signals[s])
	}
	reasons := make([]string, 0, len(m.dropped))
	for r := range m.dropped {
		reasons = append(reasons, r)
	}
	sort.Strings(reasons)
	b.WriteString("# HELP " + MetricSignalsDropped + " Security signals lost before the ledger (buffer reasons), rejected by ingest (rejected_<reason>), and values removed from a stored signal (field_<reason>), by reason.\n")
	b.WriteString("# TYPE " + MetricSignalsDropped + " counter\n")
	for _, r := range reasons {
		fmt.Fprintf(&b, "%s{reason=%q} %d\n", MetricSignalsDropped, r, m.dropped[r])
	}
	writeClosed(&b, MetricSignalsCapped, "Pre-authentication security signals the ledger row cap kept out of the ledger (counted by the rules and in elitea_security_signals_total; not lost), by reason (row_cap_key, row_cap_prefix).", m.capped)
	writeClosed(&b, MetricAuthorClaimRefused, "Author claims of gateway prompt-attack signals that ingest refused (not_author: the record names another person; unverifiable: no record names an author) and author marks it found missing on an injection whose record names the reader (mark_missing, counted only), by reason.", m.authorClaims)
	writeClosed(&b, MetricPreAuthFolded, "Pre-authentication security signals folded into an aggregation entry, by reason (key, prefix, overflow: the table was full).", m.folded)
	m.mu.Unlock()
	b.WriteString("# HELP " + MetricIngestLag + " Seconds the oldest security signal accepted and not yet ingested has waited, by source (buffer, gateway_stream, gateway_volume_stream); 0 when none waits. While a gateway stream drain is paused, the time since the pause began.\n")
	b.WriteString("# TYPE " + MetricIngestLag + " gauge\n")
	for _, source := range LagSources {
		fmt.Fprintf(&b, "%s{source=%q} %g\n", MetricIngestLag, source, lags[source].Seconds())
	}
	b.WriteString("# HELP " + MetricSignalsReconciled + " Security signals the reconcile routine backfilled because the stream did not deliver them.\n")
	b.WriteString("# TYPE " + MetricSignalsReconciled + " counter\n")
	fmt.Fprintf(&b, "%s %d\n", MetricSignalsReconciled, m.reconciled.Load())
	feed := m.feedStats()
	b.WriteString("# HELP " + MetricFeedFrames + " Frames of the security signal live feed, by outcome: published, publish_failed (the bus refused it; not retried), dropped (the queue waiting for commits was full), expired (the signal's row never became visible before the deadline).\n")
	b.WriteString("# TYPE " + MetricFeedFrames + " counter\n")
	for _, o := range []struct {
		outcome string
		n       int64
	}{{"dropped", feed.Dropped}, {"expired", feed.Expired}, {"publish_failed", feed.PublishFailed}, {"published", feed.Published}} {
		fmt.Fprintf(&b, "%s{outcome=%q} %d\n", MetricFeedFrames, o.outcome, o.n)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// writeClosed writes a counter family with one reason label.
func writeClosed(b *strings.Builder, name, help string, family map[string]uint64) {
	reasons := make([]string, 0, len(family))
	for r := range family {
		reasons = append(reasons, r)
	}
	sort.Strings(reasons)
	b.WriteString("# HELP " + name + " " + help + "\n")
	b.WriteString("# TYPE " + name + " counter\n")
	for _, r := range reasons {
		fmt.Fprintf(b, "%s{reason=%q} %d\n", name, r, family[r])
	}
}

func (s signalSeries) less(o signalSeries) bool {
	a := [...]string{s.typ, s.disposition, s.severity, s.confidence, s.component, s.category}
	c := [...]string{o.typ, o.disposition, o.severity, o.confidence, o.component, o.category}
	return slices.Compare(a[:], c[:]) < 0
}
