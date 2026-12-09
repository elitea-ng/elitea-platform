package securitysignal

// E0.11a (#2338): the signal metrics Main serves.

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// scrapeSeries parses an exposition into name -> rendered label set ->
// value, refusing a line it cannot read.
func scrapeSeries(t *testing.T, text string) map[string]map[string]float64 {
	t.Helper()
	line := regexp.MustCompile(`^([a-z_]+)(\{[^}]*\})? (\S+)$`)
	out := map[string]map[string]float64{}
	for _, l := range strings.Split(strings.TrimSpace(text), "\n") {
		if strings.HasPrefix(l, "#") || l == "" {
			continue
		}
		m := line.FindStringSubmatch(l)
		if m == nil {
			t.Fatalf("unreadable exposition line %q", l)
		}
		v, err := strconv.ParseFloat(m[3], 64)
		if err != nil {
			t.Fatalf("value of %q: %v", l, err)
		}
		if out[m[1]] == nil {
			out[m[1]] = map[string]float64{}
		}
		out[m[1]][strings.Trim(m[2], "{}")] = v
	}
	return out
}

// labelsOf parses `a="x",b="y"` into a map.
func labelsOf(t *testing.T, set string) map[string]string {
	t.Helper()
	out := map[string]string{}
	if set == "" {
		return out
	}
	for _, kv := range regexp.MustCompile(`([a-z_]+)="([^"]*)"`).FindAllStringSubmatch(set, -1) {
		out[kv[1]] = kv[2]
	}
	return out
}

func writeText(t *testing.T, m *SignalMetrics) string {
	t.Helper()
	var b strings.Builder
	if err := m.WriteTextContext(context.Background(), &b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// metricsRegistry has one type whose rating attribute gives each severity,
// and one detector per confidence.
func metricsRegistry(t *testing.T) *Registry {
	t.Helper()
	r := NewRegistry()
	values := []string{"info", "low", "medium", "high", "critical"}
	var rows []SeverityRow
	for _, v := range values {
		rows = append(rows, SeverityRow{Disposition: DispositionFlagged, Value: v, Severity: Severity(v)})
	}
	if err := r.Register(Type{
		Name: "test.metric", Title: "Metric test", Dispositions: []Disposition{DispositionFlagged},
		Attribute: &Attribute{Name: "rating", Values: values}, Severity: rows,
	}); err != nil {
		t.Fatal(err)
	}
	for _, d := range []struct {
		name string
		c    Confidence
	}{{"low-det", ConfidenceLow}, {"medium-det", ConfidenceMedium}, {"high-det", ConfidenceHigh}} {
		if err := r.RegisterDetector("main", d.name, d.c); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.RegisterDetector("rogue-component", "x", ConfidenceHigh); err != nil {
		t.Fatal(err)
	}
	return r
}

func metricsIngester(t *testing.T, r *Registry) *Ingester {
	t.Helper()
	return NewIngester(IngesterConfig{Registry: r, Keys: testKeys(), Logger: slog.New(slog.DiscardHandler)})
}

// count runs in through the checks ingest runs and counts it as accepted,
// the path Ingest and IngestBatch take after the store.
func countAccepted(t *testing.T, ing *Ingester, in Input, out Outcome) {
	t.Helper()
	p, err := ing.prepare(context.Background(), &recordingTx{}, in)
	if err != nil {
		t.Fatalf("prepare %+v: %v", in, err)
	}
	ing.countOutcome(context.Background(), p, out)
}

func metricInput(rating, detector string) Input {
	in := validInput()
	in.Type, in.Disposition, in.AttributeValue = "test.metric", DispositionFlagged, rating
	if detector != "" {
		in.Detector = &SignalDetector{Component: "main", Name: detector, Type: "pattern"}
	}
	return in
}

// The counter carries exactly the six labels of ADR-0058 decision 9, for a
// populated registry; a seventh label fails here.
func TestSignalMetricsCounterHasExactlyTheSixLabels(t *testing.T) {
	m := NewSignalMetrics(Builtin())
	series := scrapeSeries(t, writeText(t, m))[MetricSignalsTotal]
	if len(series) == 0 {
		t.Fatal("no series for the built-in registry")
	}
	want := slices.Sorted(slices.Values([]string{"category", "type", "severity", "confidence", "disposition", "component"}))
	if !slices.Equal(slices.Sorted(slices.Values(SignalMetricLabels)), want) {
		t.Fatalf("SignalMetricLabels = %v, want %v", SignalMetricLabels, want)
	}
	for set := range series {
		got := slices.Sorted(func(yield func(string) bool) {
			for k := range labelsOf(t, set) {
				if !yield(k) {
					return
				}
			}
		})
		if !slices.Equal(got, want) {
			t.Fatalf("series {%s} has labels %v, want %v", set, got, want)
		}
	}
	// The zero series of every registry row: 3 confidences x 2 components.
	distinct := map[[3]string]bool{}
	for _, ty := range Builtin().Types() {
		for _, row := range ty.Severity {
			distinct[[3]string{ty.Name, string(row.Disposition), string(row.Severity)}] = true
		}
	}
	rows := len(distinct)
	if len(series) != rows*3*2 {
		t.Fatalf("%d zero series, want %d (rows %d x 3 confidences x 2 components)", len(series), rows*6, rows)
	}
	if len(series) > 1000 {
		t.Fatalf("%d zero series per replica: past the documented bound", len(series))
	}
}

// One accepted signal of each severity and confidence gives one series per
// combination, and the counts add up.
func TestSignalMetricsOneSeriesPerSeverityAndConfidence(t *testing.T) {
	r := metricsRegistry(t)
	ing := metricsIngester(t, r)
	confidences := map[string]string{"low-det": "low", "medium-det": "medium", "high-det": "high"}
	for _, rating := range []string{"info", "low", "medium", "high", "critical"} {
		for det := range confidences {
			countAccepted(t, ing, metricInput(rating, det), Outcome{})
		}
	}
	// A duplicate is not counted again; a coalesced and a withheld signal
	// are.
	countAccepted(t, ing, metricInput("high", "high-det"), Outcome{Duplicate: true})
	countAccepted(t, ing, metricInput("high", "high-det"), Outcome{Coalesced: true})
	countAccepted(t, ing, metricInput("high", "high-det"), Outcome{Withheld: true})

	series := scrapeSeries(t, writeText(t, ing.Metrics()))[MetricSignalsTotal]
	total := 0.0
	seen := map[[2]string]float64{}
	for set, v := range series {
		l := labelsOf(t, set)
		if l["type"] != "test.metric" || l["component"] != "main" {
			if v != 0 {
				t.Fatalf("unexpected count on {%s}", set)
			}
			continue
		}
		if l["category"] != "test" || l["disposition"] != "flagged" {
			t.Fatalf("labels of {%s}", set)
		}
		seen[[2]string{l["severity"], l["confidence"]}] += v
		total += v
	}
	if total != 17 {
		t.Fatalf("total %v, want 15 + coalesced + withheld = 17", total)
	}
	for _, sev := range []string{"info", "low", "medium", "high", "critical"} {
		for _, c := range confidences {
			want := 1.0
			if sev == "high" && c == "high" {
				want = 3
			}
			if seen[[2]string{sev, c}] != want {
				t.Errorf("severity %s confidence %s = %v, want %v", sev, c, seen[[2]string{sev, c}], want)
			}
		}
	}
}

// A signal with no detector: high confidence from Main's own facts, low
// from a client.
func TestSignalMetricsDetectorlessConfidence(t *testing.T) {
	if got := metricConfidence("", OriginServer); got != ConfidenceHigh {
		t.Fatalf("server, no detector: %q", got)
	}
	if got := metricConfidence("", ""); got != ConfidenceHigh {
		t.Fatalf("default origin, no detector: %q", got)
	}
	if got := metricConfidence("", OriginClient); got != ConfidenceLow {
		t.Fatalf("client, no detector: %q", got)
	}
	if got := metricConfidence("bogus", OriginServer); got != MetricOther {
		t.Fatalf("unknown confidence: %q", got)
	}
}

// A type or component outside its closed set is counted as other and
// makes no new label value.
func TestSignalMetricsOutsideClosedSetIsOther(t *testing.T) {
	r := metricsRegistry(t)
	ing := metricsIngester(t, r)
	rogue := metricInput("low", "")
	rogue.Detector = &SignalDetector{Component: "rogue-component", Name: "x", Type: "pattern"}
	countAccepted(t, ing, rogue, Outcome{})
	foreign := metricInput("low", "")
	foreign.producer = "toaster"
	countAccepted(t, ing, foreign, Outcome{})
	gateway := metricInput("low", "")
	gateway.producer = "gateway"
	countAccepted(t, ing, gateway, Outcome{})
	// An unregistered type never passes ingest; the mapping still never
	// writes it.
	m := ing.Metrics()
	m.countSignal(context.Background(), prepared{in: Input{Type: "evil.free_text_value", Disposition: "nope"}, severity: "huge", confidence: "sure"})

	text := writeText(t, m)
	series := scrapeSeries(t, text)[MetricSignalsTotal]
	if strings.Contains(text, "rogue-component") || strings.Contains(text, "toaster") ||
		strings.Contains(text, "evil") || strings.Contains(text, "huge") || strings.Contains(text, "sure") {
		t.Fatalf("a value outside its closed set reached the output:\n%s", text)
	}
	others := 0.0
	for set, v := range series {
		l := labelsOf(t, set)
		if !slices.Contains(MetricComponents, l["component"]) && l["component"] != MetricOther {
			t.Fatalf("component %q outside the closed set", l["component"])
		}
		if l["component"] == MetricOther && l["type"] == "test.metric" {
			others += v
		}
		if l["type"] == MetricOther && (l["category"] != MetricOther || l["severity"] != MetricOther ||
			l["confidence"] != MetricOther || l["disposition"] != MetricOther) {
			t.Fatalf("unknown values not mapped to other: {%s}", set)
		}
	}
	if others != 2 {
		t.Fatalf("component other = %v, want 2 (an unmapped detector component and an unknown producer)", others)
	}
	if v := series[`category="test",type="test.metric",severity="low",confidence="high",disposition="flagged",component="gateway"`]; v != 1 {
		t.Fatalf("gateway-produced signal = %v, want 1", v)
	}
}

// Rejections and field drops are counted per reason; an unknown reason is
// other.
func TestSignalMetricsRejectionsAndFieldDrops(t *testing.T) {
	r := metricsRegistry(t)
	ing := metricsIngester(t, r)
	bad := metricInput("low", "")
	bad.Type = "test.unregistered"
	if _, err := ing.prepare(context.Background(), &recordingTx{}, bad); err == nil {
		t.Fatal("an unregistered type was accepted")
	} else {
		ing.countErr(context.Background(), err)
	}
	countAccepted(t, ing, metricInput("low", ""), Outcome{Dropped: []FieldDrop{
		{Field: FieldLabels, Reason: DropTooMany}, {Field: FieldAPI, Reason: DropGrammar}, {Field: FieldAPI, Reason: "brand_new"},
	}})
	dropped := scrapeSeries(t, writeText(t, ing.Metrics()))[MetricSignalsDropped]
	for reason, want := range map[string]float64{"rejected_type": 1, "field_too_many": 1, "field_grammar": 1, "other": 1} {
		if got := dropped[`reason="`+reason+`"`]; got != want {
			t.Errorf("dropped{reason=%q} = %v, want %v", reason, got, want)
		}
	}
	if _, ok := dropped[`reason="field_brand_new"`]; ok {
		t.Fatal("an unknown field drop reason created a label value")
	}
}

// The closed tables cover the code: a new rejection reason, field drop
// reason, disposition or detector component without a row fails here.
func TestSignalMetricsTablesCoverTheCode(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	rejectLit := regexp.MustCompile(`reject\("([a-z_]+)"`)
	rejectConst := regexp.MustCompile(`reject\((Reason[A-Za-z]+)`)
	dropConst := regexp.MustCompile(`(?m)^\s*(Drop[A-Z][A-Za-z]*)\s*=\s*"([a-z_]+)"`)
	consts := map[string]string{"ReasonKeyMissing": ReasonKeyMissing, "ReasonSeverityOverrides": ReasonSeverityOverrides, "ReasonProject": ReasonProject, "ReasonCategoryDisabled": ReasonCategoryDisabled, "ReasonStoreDisabled": ReasonStoreDisabled}
	reasons := map[string]bool{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range rejectLit.FindAllStringSubmatch(string(src), -1) {
			reasons[m[1]] = true
		}
		for _, m := range rejectConst.FindAllStringSubmatch(string(src), -1) {
			v, ok := consts[m[1]]
			if !ok {
				t.Errorf("%s rejects with %s: add it to rejectionReasons and to this test", f, m[1])
			}
			reasons[v] = true
		}
		if f == "rowcap.go" || f == "preauth.go" {
			// The row cap and fold reasons have closed tables of their own.
			for _, m := range regexp.MustCompile(`(?m)^\s*((?:RowCap|PreAuthFold)[A-Z][A-Za-z]*)\s*=\s*"([a-z_]+)"`).FindAllStringSubmatch(string(src), -1) {
				if !slices.Contains(CappedReasons, m[2]) && !slices.Contains(PreAuthFoldReasons, m[2]) {
					t.Errorf("%s reason %s (%q) has no row in CappedReasons or PreAuthFoldReasons", f, m[1], m[2])
				}
			}
		}
		if f == "grammar.go" {
			for _, m := range dropConst.FindAllStringSubmatch(string(src), -1) {
				if !slices.Contains(fieldDropReasons, m[2]) {
					t.Errorf("field drop reason %s (%q) has no row in fieldDropReasons", m[1], m[2])
				}
			}
		}
	}
	if len(reasons) == 0 {
		t.Fatal("found no rejection in the package: the scan is broken")
	}
	for r := range reasons {
		if !slices.Contains(rejectionReasons, r) {
			t.Errorf("ingest rejects with reason %q, which has no row in rejectionReasons", r)
		}
	}
	components := map[string]bool{}
	for _, d := range Builtin().Detectors() {
		components[d.Component] = true
	}
	for c := range components {
		d := Detector{Component: c}
		w, ok := detectorComponents[d.Component]
		if !ok {
			t.Errorf("detector component %q has no row in detectorComponents", d.Component)
		} else if !slices.Contains(MetricComponents, w) {
			t.Errorf("detector component %q maps to %q, outside MetricComponents", d.Component, w)
		}
	}
	for _, d := range dispositions {
		if !d.Valid() {
			t.Errorf("disposition %q", d)
		}
	}
	got := DroppedReasons()
	if len(got) != len(slices.Compact(slices.Sorted(slices.Values(got)))) {
		t.Fatalf("DroppedReasons has a duplicate: %v", got)
	}
}

// The dropped counter equals the signals the buffer dropped, per reason.
func TestSignalMetricsDroppedEqualsBufferDrops(t *testing.T) {
	m := NewSignalMetrics(nil)
	ing := &fakeBatchIngester{fail: errors.New("database down")}
	buf, err := NewBuffer(BufferConfig{Ingester: ing, DB: bufferDB{}, Metrics: m, Ticker: newManualTicker().seam,
		AuthenticatedBudget: MinBufferBudget, PreAuthBudget: MinBufferBudget, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	// Each offer takes its own entry (the aggregation table has its own
	// tests, preauth_test.go).
	buf.preauth = nil
	in := validInput()
	for range MinBufferBudget + 3 {
		buf.Offer(BudgetAuthenticated, in)
	}
	for range MinBufferBudget + 5 {
		buf.Offer(BudgetPreAuth, in)
	}
	// Shutdown drains what was accepted through a failing ingester (each
	// entry ingest_error), then refuses an offer (closed).
	if err := buf.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	buf.Offer(BudgetPreAuth, in)
	dropped := scrapeSeries(t, writeText(t, m))[MetricSignalsDropped]
	for reason, want := range map[string]float64{
		DropBufferFullAuthed: 3, DropBufferFullPreAuth: 5, DropIngestError: 2 * MinBufferBudget, DropClosed: 1, DropShutdownDeadline: 0,
	} {
		if got := dropped[`reason="`+reason+`"`]; got != want {
			t.Errorf("dropped{reason=%q} = %v, want %v", reason, got, want)
		}
	}
}

// The lag gauge grows while the ingester is blocked and returns to 0 after
// the drain.
func TestSignalMetricsLagGrowsWhileBlockedAndClears(t *testing.T) {
	m := NewSignalMetrics(nil)
	var clock atomic.Int64
	start := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	clock.Store(start.UnixNano())
	now := func() time.Time { return time.Unix(0, clock.Load()) }
	m.now = now
	ing := &fakeBatchIngester{block: make(chan struct{}), entered: make(chan struct{}, 1)}
	buf, err := NewBuffer(BufferConfig{Ingester: ing, DB: bufferDB{}, Metrics: m, Now: now,
		Ticker: newManualTicker().seam, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	// Each offer takes its own entry (the aggregation table has its own
	// tests, preauth_test.go).
	buf.preauth = nil
	lag := func() float64 {
		return scrapeSeries(t, writeText(t, m))[MetricIngestLag][`source="buffer"`]
	}
	if got := lag(); got != 0 {
		t.Fatalf("lag of an empty buffer = %v", got)
	}
	buf.Offer(BudgetAuthenticated, validInput())
	clock.Add(int64(2 * time.Second))
	if got := lag(); got != 2 {
		t.Fatalf("lag of a queued entry = %v, want 2 (nothing drains)", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go buf.Run(ctx)
	<-ing.entered
	// Blocked in the ingester; a newer entry queues behind it.
	buf.Offer(BudgetPreAuth, validInput())
	clock.Add(int64(3 * time.Second))
	if got := lag(); got != 5 {
		t.Fatalf("lag while the ingester is blocked = %v, want 5", got)
	}
	clock.Add(int64(4 * time.Second))
	if got := lag(); got != 9 {
		t.Fatalf("lag kept growing = %v, want 9", got)
	}
	close(ing.block)
	deadline := time.Now().Add(5 * time.Second)
	for len(ing.snapshot()) < 2 || buf.Len(BudgetPreAuth) > 0 {
		if time.Now().After(deadline) {
			t.Fatal("the buffer did not drain")
		}
		time.Sleep(time.Millisecond)
	}
	for lag() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("lag after the drain = %v, want 0", lag())
		}
		time.Sleep(time.Millisecond)
	}
	if err := buf.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// The gateway stream drain reports its batch's age by stream time.
func TestSignalMetricsGatewayStreamLag(t *testing.T) {
	m := NewSignalMetrics(nil)
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return now }
	d := &Drain{now: m.now, logger: slog.New(slog.DiscardHandler)}
	m.SetLagSource(LagSourceGatewayStream, d.lag)
	if got := m.Lag(LagSourceGatewayStream); got != 0 {
		t.Fatalf("idle drain lag = %v", got)
	}
	d.batchSince.Store(now.Add(-7 * time.Second).UnixNano())
	if got := scrapeSeries(t, writeText(t, m))[MetricIngestLag][`source="gateway_stream"`]; got != 7 {
		t.Fatalf("gateway_stream lag = %v, want 7", got)
	}
	// A paused drain reports the time since the pause began, whatever it
	// held, and 0 again once it resumes.
	d.batchSince.Store(0)
	d.setPaused(ReasonKeyMissing)
	now = now.Add(90 * time.Second)
	d.setPaused(ReasonKeyMissing)
	if got := m.Lag(LagSourceGatewayStream); got != 90*time.Second {
		t.Fatalf("paused drain lag = %v, want 90s", got)
	}
	d.setPaused("")
	if got := m.Lag(LagSourceGatewayStream); got != 0 {
		t.Fatalf("resumed idle drain lag = %v, want 0", got)
	}
	// An unknown source is ignored: no new label value.
	m.SetLagSource("somewhere", func(time.Time) time.Duration { return time.Hour })
	sources := []string{}
	for set := range scrapeSeries(t, writeText(t, m))[MetricIngestLag] {
		sources = append(sources, labelsOf(t, set)["source"])
	}
	sort.Strings(sources)
	if !slices.Equal(sources, []string{"buffer", "gateway_stream", "gateway_volume_stream"}) {
		t.Fatalf("lag sources = %v", sources)
	}
}

// The reconciled counter is exported at zero and moves with AddReconciled.
func TestSignalMetricsReconciledStartsAtZero(t *testing.T) {
	m := NewSignalMetrics(nil)
	if v, ok := scrapeSeries(t, writeText(t, m))[MetricSignalsReconciled][""]; !ok || v != 0 {
		t.Fatalf("reconciled = %v (present %v), want 0", v, ok)
	}
	m.AddReconciled(2)
	if v := scrapeSeries(t, writeText(t, m))[MetricSignalsReconciled][""]; v != 2 {
		t.Fatalf("reconciled = %v, want 2", v)
	}
	var nilMetrics *SignalMetrics
	nilMetrics.AddDropped(DropClosed, 1)
	nilMetrics.countSignal(context.Background(), prepared{})
	if writeText(t, nilMetrics) != "" {
		t.Fatal("a nil set wrote something")
	}
}

// A transaction the caller retries is counted once: counts taken under
// WithDeferredCounts wait for Commit and vanish on Discard.
func TestSignalMetricsDeferredCountsWaitForTheCommit(t *testing.T) {
	r := metricsRegistry(t)
	ing := metricsIngester(t, r)
	series := `category="test",type="test.metric",severity="low",confidence="high",disposition="flagged",component="main"`
	value := func() float64 { return scrapeSeries(t, writeText(t, ing.Metrics()))[MetricSignalsTotal][series] }
	in := metricInput("low", "")
	p, err := ing.prepare(context.Background(), &recordingTx{}, in)
	if err != nil {
		t.Fatal(err)
	}
	// A failed attempt, then its retry that commits.
	failed, counts := WithDeferredCounts(context.Background(), ing.Metrics())
	ing.countOutcome(failed, p, Outcome{Dropped: []FieldDrop{{Field: FieldLabels, Reason: DropTooMany}}})
	if value() != 0 {
		t.Fatal("a deferred count was applied before the commit")
	}
	counts.Discard()
	retry, counts := WithDeferredCounts(context.Background(), ing.Metrics())
	ing.countOutcome(retry, p, Outcome{Dropped: []FieldDrop{{Field: FieldLabels, Reason: DropTooMany}}})
	counts.Commit()
	counts.Commit()
	if got := value(); got != 1 {
		t.Fatalf("signal counted %v times across a failed attempt and a committed retry, want 1", got)
	}
	if got := scrapeSeries(t, writeText(t, ing.Metrics()))[MetricSignalsDropped][`reason="field_too_many"`]; got != 1 {
		t.Fatalf("field drop counted %v times, want 1", got)
	}
}

// An entry queued while a take reset its queue's mark (the Offer/take race)
// is counted from the first scrape that sees it, never left at 0.
func TestSignalMetricsBufferLagHealsALostMark(t *testing.T) {
	m := NewSignalMetrics(nil)
	var clock atomic.Int64
	clock.Store(time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC).UnixNano())
	now := func() time.Time { return time.Unix(0, clock.Load()) }
	m.now = now
	buf, err := NewBuffer(BufferConfig{Ingester: &fakeBatchIngester{}, DB: bufferDB{}, Metrics: m, Now: now,
		Ticker: newManualTicker().seam, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	buf.Offer(BudgetAuthenticated, validInput())
	buf.pending[BudgetAuthenticated].Store(0) // the race: the mark was reset after the send
	_ = m.Lag(LagSourceBuffer)
	clock.Add(int64(3 * time.Second))
	if got := m.Lag(LagSourceBuffer); got != 3*time.Second {
		t.Fatalf("lag of an entry whose mark was lost = %v, want 3s", got)
	}
}

// The capped and folded families are on the Prometheus text at zero from
// the first scrape, move by their counts and keep their closed reasons.
func TestSignalMetricsCappedAndFoldedFamilies(t *testing.T) {
	m := NewSignalMetrics(nil)
	series := scrapeSeries(t, writeText(t, m))
	for _, r := range CappedReasons {
		if v, ok := series[MetricSignalsCapped][`reason="`+r+`"`]; !ok || v != 0 {
			t.Fatalf("capped{reason=%q} = %v (present %v), want 0", r, v, ok)
		}
	}
	for _, r := range PreAuthFoldReasons {
		if v, ok := series[MetricPreAuthFolded][`reason="`+r+`"`]; !ok || v != 0 {
			t.Fatalf("preauth_folded{reason=%q} = %v (present %v), want 0", r, v, ok)
		}
	}
	m.countCapped(context.Background(), RowCapPrefix, 9990)
	m.countCapped(context.Background(), "made_up", 1)
	m.AddPreAuthFolded(PreAuthFoldOverflow, 3)
	series = scrapeSeries(t, writeText(t, m))
	if v := series[MetricSignalsCapped][`reason="row_cap_prefix"`]; v != 9990 {
		t.Fatalf("capped row_cap_prefix = %v", v)
	}
	if v := series[MetricSignalsCapped][`reason="other"`]; v != 1 {
		t.Fatalf("an unknown reason became %v, want other=1", series[MetricSignalsCapped])
	}
	if v := series[MetricPreAuthFolded][`reason="overflow"`]; v != 3 {
		t.Fatalf("preauth_folded overflow = %v", v)
	}
	// A capped signal is not a loss: the dropped counter does not move.
	for r, v := range series[MetricSignalsDropped] {
		if v != 0 {
			t.Fatalf("dropped %s = %v after capped counts", r, v)
		}
	}
}
