package guardrail

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
)

// signalTypeCase is one case of testdata/signal_types.json; elitea-main
// reads the same file (internal/securitysignal/gateway_verdict_signals_test.go).
type signalTypeCase struct {
	Name         string   `json:"name"`
	DetectorType string   `json:"detector_type"`
	Labels       []string `json:"labels"`
	Outcome      string   `json:"outcome"`
	Signal       *struct {
		Type        string `json:"type"`
		Disposition string `json:"disposition"`
		Detector    string `json:"detector"`
		Confidence  string `json:"confidence"`
		// Origin and ActorRole are given for a prompt-attack case (E1.6b);
		// absent means server and subject.
		Origin    string `json:"origin"`
		ActorRole string `json:"actor_role"`
	} `json:"signal"`
	// Part, when given, is the envelope the case's found_in labels come
	// from (author typing, E1.18b): author_typing_test.go types it.
	Part *struct {
		Kind          string `json:"kind"`
		Provenance    string `json:"provenance"`
		Record        string `json:"record"`
		AuthorIsActor bool   `json:"author_is_actor"`
		// Wire, when given, is the envelope the Rust worker writes for the
		// part, byte for byte (its test assembles the part's history entry
		// into it): author_typing_test.go types the wire itself, and the
		// content exit journey serves it (#3444).
		Wire string `json:"wire"`
	} `json:"part"`
}

// loadSignalTypeCases reads the shared case file. A missing file fails the
// test: it is the one table two modules agree on.
func loadSignalTypeCases(t *testing.T) []signalTypeCase {
	t.Helper()
	raw, err := os.ReadFile("testdata/signal_types.json")
	if err != nil {
		t.Fatalf("read the shared case file: %v", err)
	}
	var doc struct {
		Cases []signalTypeCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Cases) < 20 {
		t.Fatalf("only %d cases", len(doc.Cases))
	}
	return doc.Cases
}

func TestSignalTypeCases(t *testing.T) {
	for _, c := range loadSignalTypeCases(t) {
		m, ok := guardrailoutcome.MapVerdict(c.DetectorType, c.Labels, c.Outcome)
		if c.Signal == nil {
			if ok {
				t.Errorf("%s: gave %+v, want no signal", c.Name, m)
			}
			continue
		}
		if !ok {
			t.Errorf("%s: gave no signal, want %+v", c.Name, *c.Signal)
			continue
		}
		conf, _ := guardrailoutcome.DetectorConfidence(m.Detector)
		if m.Type != c.Signal.Type || m.Disposition != c.Signal.Disposition || m.Detector != c.Signal.Detector || conf != c.Signal.Confidence ||
			m.Origin != c.Signal.Origin || m.ActorRole != c.Signal.ActorRole {
			t.Errorf("%s: gave %+v confidence %s, want %+v", c.Name, m, conf, *c.Signal)
		}
	}
}

// TestEveryDetectorTypeIsMapped fails when the gateway runs a detector type
// the shared mapping does not know, or when the shared list names a type the
// gateway does not run.
func TestEveryDetectorTypeIsMapped(t *testing.T) {
	want := append(DetectorTypes(), DetectorAgentScope)
	slices.Sort(want)
	got := guardrailoutcome.DetectorTypes()
	slices.Sort(got)
	if !slices.Equal(want, got) {
		t.Fatalf("gateway detector types %v, shared mapping %v", want, got)
	}
	if SlotLabel(SlotPromptInjection) != guardrailoutcome.LabelSlotPromptInjection || SlotPromptInjection != guardrailoutcome.LabelPromptInjection {
		t.Fatal("the slot labels of the gateway and of the shared mapping differ")
	}
	// Every detector type gives exactly one signal for every outcome that
	// is not a pass, with only a finding label (no prompt attack).
	for _, dt := range DetectorTypes() {
		for _, o := range guardrailoutcome.Outcomes() {
			_, ok := guardrailoutcome.MapVerdict(dt, []string{"x"}, o)
			if ok == (o == guardrailoutcome.Pass) {
				t.Errorf("detector type %s outcome %s: signal %v", dt, o, ok)
			}
		}
	}
}

// TestVerdictLabelsKeepConfidenceAndSlotInsideTheBound: a verdict with more
// labels than MaxLabels still carries the slot and the confidence label.
func TestVerdictLabelsKeepConfidenceAndSlotInsideTheBound(t *testing.T) {
	var many []string
	for i := range 3 * MaxLabels {
		many = append(many, fmt.Sprintf("a%03d", i))
	}
	col := NewCollector()
	col.add(Verdict{Stage: StageInput, Row: "r", Detector: "d", DetectorType: TypeHTTP, Outcome: OutcomeFlagged,
		Slot: SlotPromptInjection, Labels: many, Confidence: guardrailoutcome.ConfidenceMedium}, 0)
	v := col.Verdicts()[0]
	if len(v.Labels) > MaxLabels {
		t.Fatalf("%d labels, bound %d", len(v.Labels), MaxLabels)
	}
	if !contains(v.Labels, "confidence:medium") || !contains(v.Labels, SlotLabel(SlotPromptInjection)) {
		t.Fatalf("labels = %v", v.Labels)
	}
}

// TestTheLabelCutKeepsTheSignalType: the labels that decide the signal
// type survive the bound: prompt_injection always, and a harm label when
// every kept label would otherwise name personal data.
func TestTheLabelCutKeepsTheSignalType(t *testing.T) {
	cut := func(labels []string) []string {
		col := NewCollector()
		col.add(Verdict{Stage: StageInput, Row: "r", Detector: "d", DetectorType: TypeHTTP, Outcome: OutcomeBlocked,
			Labels: labels, Confidence: guardrailoutcome.ConfidenceMedium}, 0)
		return col.Verdicts()[0].Labels
	}
	var pii []string
	for i := range 2 * MaxLabels {
		pii = append(pii, fmt.Sprintf("pii:e%03d", i))
	}
	injection := cut(append(slices.Clone(pii), "zz-other", guardrailoutcome.LabelPromptInjection))
	if !contains(injection, guardrailoutcome.LabelPromptInjection) || len(injection) > MaxLabels {
		t.Fatalf("prompt_injection cut: %v", injection)
	}
	if _, ok := guardrailoutcome.MapVerdict(TypeHTTP, injection, OutcomeBlocked); ok {
		t.Fatalf("a cut prompt-injection verdict maps to a signal: %v", injection)
	}
	harm := cut(append(slices.Clone(pii), "violence"))
	if len(harm) > MaxLabels || !contains(harm, "violence") {
		t.Fatalf("harm label cut: %v", harm)
	}
	if m, _ := guardrailoutcome.MapVerdict(TypeHTTP, harm, OutcomeBlocked); m.Type != guardrailoutcome.SignalPolicyViolation {
		t.Fatalf("a cut harm verdict maps to %s", m.Type)
	}
	if m, _ := guardrailoutcome.MapVerdict(TypeHTTP, cut(pii), OutcomeBlocked); m.Type != guardrailoutcome.SignalPII {
		t.Fatalf("a personal-data-only verdict maps to %s", m.Type)
	}
}

// TestAnAdapterLabelCannotStateTheConfidence: a finding label shaped like
// the confidence label is dropped; the verdict states its own.
func TestAnAdapterLabelCannotStateTheConfidence(t *testing.T) {
	col := NewCollector()
	col.add(Verdict{Stage: StageInput, Row: "r", Detector: "d", DetectorType: TypeHTTP, Outcome: OutcomeFlagged,
		Labels: []string{"confidence:high", "hate"}, Confidence: guardrailoutcome.ConfidenceMedium}, 0)
	v := col.Verdicts()[0]
	if strings.Join(v.Labels, ",") != "confidence:medium,hate" {
		t.Fatalf("labels = %v", v.Labels)
	}
}

func TestMergedVerdictKeepsMaxConfidenceAndFirstLocator(t *testing.T) {
	col := NewCollector()
	base := Verdict{Stage: StageInput, Row: "r", Detector: "d", DetectorType: TypeSecrets, Outcome: OutcomeFlagged}
	a, b := base, base
	a.Confidence, a.Locator = guardrailoutcome.ConfidenceLow, &Locator{Part: 2, Start: 5, End: 9}
	b.Confidence, b.Locator = guardrailoutcome.ConfidenceHigh, &Locator{Part: 1, Start: 30, End: 40}
	col.add(a, 0)
	col.add(b, 0)
	v := col.Verdicts()[0]
	if v.Confidence != guardrailoutcome.ConfidenceHigh || v.Locator == nil || *v.Locator != (Locator{Part: 1, Start: 30, End: 40}) {
		t.Fatalf("merged = %+v %+v", v, v.Locator)
	}
	if !contains(v.Labels, "confidence:high") || contains(v.Labels, "confidence:low") {
		t.Fatalf("labels = %v", v.Labels)
	}
}

func TestLocatorIsTheFirstFindingInScannedPartOrder(t *testing.T) {
	row := mustRow(t, rowData(StageInput, map[string]any{"type": "regex", "action": "flag", "patterns": []any{"zz+"}}))
	col := NewCollector()
	p := &Pipeline{Stage: StageInput, Rows: []*Row{row}, Collector: col}
	p.CheckAll(context.Background(), []string{"nothing", "ab zzz cd zz", "zz"})
	v := col.Verdicts()
	if len(v) != 1 || v[0].Locator == nil || *v[0].Locator != (Locator{Part: 1, Start: 3, End: 6}) {
		t.Fatalf("verdict = %+v", v)
	}
}

func TestWholeFindingLocatorIsTheWholePart(t *testing.T) {
	spans := (&view{text: "abcdef", segs: []seg{{part: 3, viewEnd: 6}}}).spans(Finding{Whole: true})
	if l := firstLocator(spans, nil); l == nil || *l != (Locator{Part: 3, Start: 0, End: 6}) {
		t.Fatalf("locator = %+v", l)
	}
}

func TestStreamedOutputVerdictHasNoLocator(t *testing.T) {
	row := mustRow(t, map[string]any{"guardrail": map[string]any{"stage": StageOutput, "stream_window_bytes": 64.0,
		"detectors": []any{map[string]any{"type": "secrets", "action": "mask"}}}})
	col := NewCollector()
	p := &Pipeline{Stage: StageOutput, Rows: []*Row{row}, Collector: col}
	f := p.NewStream()
	f.Push(context.Background(), strings.Repeat("text ", 40)+testToken+strings.Repeat(" more", 40))
	f.Finish(context.Background())
	v := col.Verdicts()
	if len(v) != 1 || v[0].Outcome != OutcomeMasked {
		t.Fatalf("verdicts = %+v", v)
	}
	if v[0].Locator != nil || !v[0].Windowed {
		t.Fatalf("streamed verdict locator = %+v windowed %v", v[0].Locator, v[0].Windowed)
	}
}

// TestDecidedAtIsWhenTheOutcomeWasReached: a merged verdict keeps the time
// of the check that gave its outcome.
func TestDecidedAtIsWhenTheOutcomeWasReached(t *testing.T) {
	t0 := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	col := NewCollector()
	base := Verdict{Stage: StageOutput, Row: "r", Detector: "d", DetectorType: TypeSecrets, Windowed: true}
	add := func(outcome string, at time.Time) {
		v := base
		v.Outcome, v.DecidedAt = outcome, at
		col.add(v, 0)
	}
	add(OutcomeFlagged, t0)
	add(OutcomeBlocked, t0.Add(time.Minute))
	add(OutcomeFlagged, t0.Add(2*time.Minute))
	if got := col.Verdicts()[0].DecidedAt; !got.Equal(t0.Add(time.Minute)) {
		t.Fatalf("DecidedAt = %v, want the blocking window's time", got)
	}
	col2 := NewCollector()
	col2.add(Verdict{Stage: StageInput, Row: "r", Detector: "d", Outcome: OutcomePass}, 0)
	if col2.Verdicts()[0].DecidedAt.IsZero() {
		t.Fatal("a verdict without a decision time gets none")
	}
}

// TestASplitPartLocatesInThePart: a part longer than a detector's limit is
// read in pieces; a finding in a later piece, and a whole-content finding of
// that piece, are located by offsets in the part, not in the piece.
func TestASplitPartLocatesInThePart(t *testing.T) {
	part := strings.Repeat("a ", 40) + "needle" + strings.Repeat(" b", 40)
	views, _ := unitViews([]string{part}, nil, []int{0}, 50)
	if len(views) < 2 {
		t.Fatalf("%d views, want the part split", len(views))
	}
	needle := strings.Index(part, "needle")
	for _, v := range views {
		if i := strings.Index(v.text, "needle"); i >= 0 {
			l := firstLocator(v.spans(Finding{Start: i, End: i + len("needle")}), nil)
			if l == nil || l.Part != 0 || l.Start != needle || l.End != needle+len("needle") {
				t.Fatalf("locator %+v, want part 0 at %d", l, needle)
			}
			whole := firstLocator(v.spans(Finding{Whole: true}), nil)
			if whole == nil || part[whole.Start:whole.End] != v.text {
				t.Fatalf("whole-piece locator %+v does not cover the piece in the part", whole)
			}
			return
		}
	}
	t.Fatal("no piece holds the needle")
}
