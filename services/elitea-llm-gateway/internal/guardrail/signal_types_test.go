package guardrail

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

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
	} `json:"signal"`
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
		if m.Type != c.Signal.Type || m.Disposition != c.Signal.Disposition || m.Detector != c.Signal.Detector || conf != c.Signal.Confidence {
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
	if l := firstLocator(spans); l == nil || *l != (Locator{Part: 3, Start: 0, End: 6}) {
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
