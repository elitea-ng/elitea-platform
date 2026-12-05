package securitysignal

// The gateway's verdict signals (ADR-0058 E1.4b, issue 2646) against this
// registry: every (type, disposition) the shared mapping gives is one the
// registry accepts, every detector class it names is declared with the
// confidence the case file states, and every guardrail outcome but a pass
// gives a signal. The case file is the gateway's
// (internal/guardrail/testdata/signal_types.json, read there by
// signal_types_test.go): one table for both modules.

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
)

const gatewaySignalTypeCases = "../../../elitea-llm-gateway/internal/guardrail/testdata/signal_types.json"

type gatewaySignalTypeCase struct {
	Name         string   `json:"name"`
	DetectorType string   `json:"detector_type"`
	Labels       []string `json:"labels"`
	Outcome      string   `json:"outcome"`
	Signal       *struct {
		Type        string `json:"type"`
		Disposition string `json:"disposition"`
		Detector    string `json:"detector"`
		Confidence  string `json:"confidence"`
		// Origin and ActorRole are given for a prompt-attack case (E1.6b,
		// #2647); absent means server and subject.
		Origin    string `json:"origin"`
		ActorRole string `json:"actor_role"`
	} `json:"signal"`
}

func TestGatewayVerdictSignalCasesFitTheRegistry(t *testing.T) {
	raw, err := os.ReadFile(gatewaySignalTypeCases)
	if err != nil {
		t.Fatalf("the shared case file is required: %v", err)
	}
	var doc struct {
		Cases []gatewaySignalTypeCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Cases) < 20 {
		t.Fatalf("only %d cases", len(doc.Cases))
	}
	r := Builtin()
	for _, c := range doc.Cases {
		m, ok := guardrailoutcome.MapVerdict(c.DetectorType, c.Labels, c.Outcome)
		if (c.Signal != nil) != ok {
			t.Errorf("%s: mapping gives signal=%v, the case file says %v", c.Name, ok, c.Signal != nil)
			continue
		}
		if c.Signal == nil {
			continue
		}
		if m.Type != c.Signal.Type || m.Disposition != c.Signal.Disposition || m.Detector != c.Signal.Detector {
			t.Errorf("%s: mapping %+v, case %+v", c.Name, m, *c.Signal)
		}
		if _, err := r.DefaultSeverity(m.Type, Disposition(m.Disposition), ""); err != nil {
			t.Errorf("%s: the registry refuses %s/%s: %v", c.Name, m.Type, m.Disposition, err)
		}
		conf, ok := r.Confidence(guardrailoutcome.SignalComponent, m.Detector)
		if !ok || string(conf) != c.Signal.Confidence {
			t.Errorf("%s: detector %s/%s declared %q (%v), case says %q", c.Name, guardrailoutcome.SignalComponent, m.Detector, conf, ok, c.Signal.Confidence)
		}
	}
}

// TestEveryGuardrailOutcomeGivesOneRegisteredSignal walks the whole outcome
// vocabulary for every detector type: a pass gives none; every other
// outcome gives exactly one (type, disposition) the registry accepts, and a
// failure is content.guardrail_unavailable. An outcome added to
// libs/go/guardrailoutcome without a mapping fails here.
func TestEveryGuardrailOutcomeGivesOneRegisteredSignal(t *testing.T) {
	r := Builtin()
	labelSets := [][]string{{"x"}, {"pii"}, {"confidence:high", "x"}, {"confidence:low", "x"}}
	for _, dt := range guardrailoutcome.DetectorTypes() {
		for _, o := range guardrailoutcome.Outcomes() {
			for _, labels := range labelSets {
				m, ok := guardrailoutcome.MapVerdict(dt, labels, o)
				if dt == guardrailoutcome.DetectorTypeAgentScope && !guardrailoutcome.IsErrorOutcome(o) {
					// An agent_scope verdict is only ever a failure.
					continue
				}
				if o == guardrailoutcome.Pass {
					if ok {
						t.Errorf("%s %s %v: a pass gave %+v", dt, o, labels, m)
					}
					continue
				}
				if !ok {
					t.Errorf("%s %s %v: no signal", dt, o, labels)
					continue
				}
				if guardrailoutcome.IsErrorOutcome(o) && m.Type != guardrailoutcome.SignalGuardrailUnavailable {
					t.Errorf("%s %s: failure maps to %s", dt, o, m.Type)
				}
				if _, err := r.DefaultSeverity(m.Type, Disposition(m.Disposition), ""); err != nil {
					t.Errorf("%s %s %v: registry refuses %s/%s: %v", dt, o, labels, m.Type, m.Disposition, err)
				}
				if _, ok := r.Confidence(guardrailoutcome.SignalComponent, m.Detector); !ok {
					t.Errorf("%s %s: detector class %s is not declared", dt, o, m.Detector)
				}
			}
		}
	}
}

// TestGatewayDetectorClassesAreDeclaredFromTheSharedTable: the registry
// holds exactly the shared table's classes for the guardrail component.
func TestGatewayDetectorClassesAreDeclaredFromTheSharedTable(t *testing.T) {
	declared := map[string]Confidence{}
	for _, d := range Builtin().Detectors() {
		if d.Component == guardrailoutcome.SignalComponent {
			declared[d.Name] = d.Confidence
		}
	}
	classes := guardrailoutcome.DetectorClasses()
	if len(declared) != len(classes) {
		t.Fatalf("declared %v, shared table %v", declared, classes)
	}
	for _, c := range classes {
		if string(declared[c.Name]) != c.Confidence {
			t.Errorf("%s: declared %q, shared table %q", c.Name, declared[c.Name], c.Confidence)
		}
	}
}
