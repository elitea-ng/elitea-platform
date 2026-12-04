package securitysignal

// The reconcile routine's mapping (ADR-0058 E1.9a, issue 2350) equals the
// gateway's: every verdict case of the shared case file
// (services/elitea-llm-gateway/internal/guardrail/testdata/signal_types.json,
// the file the gateway's producer is tested with) gives, from a stored row,
// exactly the signal the case names, or none.

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
)

func readGatewaySignalTypeCases(t *testing.T) []gatewaySignalTypeCase {
	t.Helper()
	raw, err := os.ReadFile(gatewaySignalTypeCases)
	if err != nil {
		t.Fatalf("the gateway's case file is the reconcile mapping's reference and must exist: %v", err)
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
	return doc.Cases
}

const reconcileTestEventID = "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f5a01"

func verdictRowOf(c gatewaySignalTypeCase) reconcileRow {
	return reconcileRow{
		id: 1, at: time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC), eventID: reconcileTestEventID,
		projectID: 42, userID: 7, executionID: "exec-1", route: "/llm/v1/chat/completions",
		stage: "input", detectorType: c.DetectorType, outcome: c.Outcome, labels: c.Labels,
	}
}

// The reconcile routine's expected set equals the gateway's mapping for
// every verdict of the case file.
func TestReconcileMappingEqualsTheGateways(t *testing.T) {
	r := Builtin()
	for _, c := range readGatewaySignalTypeCases(t) {
		in, ok := reconcileInput(reconcileSourceVerdicts, verdictRowOf(c))
		if (c.Signal != nil) != ok {
			t.Errorf("%s: reconcile gives a signal=%v, the gateway's case says %v", c.Name, ok, c.Signal != nil)
			continue
		}
		if c.Signal == nil {
			continue
		}
		if in.Type != c.Signal.Type || string(in.Disposition) != c.Signal.Disposition ||
			in.Detector == nil || in.Detector.Name != c.Signal.Detector || in.Detector.Component != guardrailoutcome.SignalComponent ||
			in.Detector.Type != c.DetectorType {
			t.Errorf("%s: reconciled %s/%s detector %+v; the gateway's case %+v", c.Name, in.Type, in.Disposition, in.Detector, *c.Signal)
			continue
		}
		// The confidence comes from the row's label through the detector
		// class the registry declares.
		if conf, ok := r.Confidence(in.Detector.Component, in.Detector.Name); !ok || string(conf) != c.Signal.Confidence {
			t.Errorf("%s: class %s declares %q (%v), the case says %q", c.Name, in.Detector.Name, conf, ok, c.Signal.Confidence)
		}
		if in.Attribution != AttributionReconciled || in.EventID != reconcileTestEventID || in.Origin != OriginServer ||
			in.ProjectID != 42 || in.ExecutionID != "exec-1" || in.Actor.UserID != 7 || in.producer != "gateway" {
			t.Errorf("%s: reconciled input %+v", c.Name, in)
		}
		if !slices.Contains(in.Labels, "stage:input") {
			t.Errorf("%s: labels %v lack the stage", c.Name, in.Labels)
		}
		for _, l := range c.Labels {
			if strings.HasPrefix(l, guardrailoutcome.LabelConfidencePrefix) && !slices.Contains(in.Labels, l) {
				t.Errorf("%s: the confidence label %s did not survive", c.Name, l)
			}
		}
	}
}

// A refused request-log row gives the resource type of its error code, as
// the gateway's refusal producer types it; any other refusal gives none.
func TestReconcileRefusalTypes(t *testing.T) {
	r := Builtin()
	for code, want := range map[string]struct{ typ, disposition, detector string }{
		"rate_limit_error": {"resource.rate_limited", "throttled", guardrailoutcome.AdmissionRateLimit},
		"budget_exceeded":  {"resource.budget_exceeded", "blocked", guardrailoutcome.AdmissionBudget},
	} {
		row := reconcileRow{id: 1, at: time.Now(), eventID: reconcileTestEventID, projectID: 42, userID: 7,
			route: "/llm/v1/chat/completions", errorCode: code}
		in, ok := reconcileInput(reconcileSourceRefusals, row)
		if !ok {
			t.Fatalf("%s gave no signal", code)
		}
		if in.Type != want.typ || string(in.Disposition) != want.disposition || in.Detector == nil ||
			in.Detector.Component != guardrailoutcome.AdmissionComponent || in.Detector.Name != want.detector ||
			in.Attribution != AttributionReconciled || in.API != "/llm/v1/chat/completions" {
			t.Errorf("%s: reconciled %+v", code, in)
		}
		if _, err := r.DefaultSeverity(in.Type, in.Disposition, ""); err != nil {
			t.Errorf("%s: the registry refuses %s/%s: %v", code, in.Type, in.Disposition, err)
		}
		if _, ok := r.Confidence(in.Detector.Component, in.Detector.Name); !ok {
			t.Errorf("%s: detector %s/%s is not declared", code, in.Detector.Component, in.Detector.Name)
		}
	}
	for _, code := range []string{"rate_limit_exceeded", "insufficient_quota", "member_budget_exceeded", "api_error", ""} {
		if _, ok := reconcileInput(reconcileSourceRefusals, reconcileRow{eventID: reconcileTestEventID, errorCode: code, at: time.Now()}); ok {
			t.Errorf("error code %q gave a signal; the gateway signals only its own rate-limit and budget refusals", code)
		}
	}
}

// A page keeps one input per event id: a verdict INSERT retried after an
// unknown outcome wrote the same fact twice.
func TestReconcileKeepsOneInputPerEventID(t *testing.T) {
	row := reconcileRow{id: 1, at: time.Now(), eventID: reconcileTestEventID, stage: "input",
		detectorType: "secrets", outcome: "blocked", labels: []string{"confidence:high"}}
	again := row
	again.id = 2
	inputs, skipped := reconcileInputs(reconcileSourceVerdicts, []reconcileRow{row, again})
	if len(inputs) != 1 || skipped != 0 {
		t.Fatalf("%d inputs, %d skipped; want one input for one event id", len(inputs), skipped)
	}
}

// The prompt-attack typing of a reconciled verdict (the decision of issue
// 2350's scope): content.jailbreak with origin client unless a label names
// the origin; always reconciled when it is called.
func TestReconciledPromptAttackTyping(t *testing.T) {
	for _, c := range []struct {
		labels      []string
		typ, origin string
		ok          bool
	}{
		{[]string{"slot:prompt_injection", "confidence:medium"}, "content.jailbreak", OriginClient, true},
		{[]string{"prompt_injection"}, "content.jailbreak", OriginClient, true},
		{[]string{"slot:prompt_injection", "claimed_part"}, "content.jailbreak", OriginClient, true},
		{[]string{"slot:prompt_injection", "origin:client_attested"}, "content.jailbreak", OriginClientAttested, true},
		{[]string{"slot:prompt_injection", "origin:server"}, "content.prompt_injection", OriginServer, true},
		{[]string{"slot:prompt_injection", "origin:elsewhere"}, "content.jailbreak", OriginClient, true},
		{[]string{"pii:email"}, "", "", false},
	} {
		typ, origin, ok := reconciledPromptAttack(c.labels)
		if typ != c.typ || origin != c.origin || ok != c.ok {
			t.Errorf("%v: %q %q %v, want %q %q %v", c.labels, typ, origin, ok, c.typ, c.origin, c.ok)
		}
	}
	for _, typ := range []string{"content.jailbreak", "content.prompt_injection"} {
		if _, ok := Builtin().Lookup(typ); !ok {
			t.Errorf("%s is not a registry type", typ)
		}
	}
}

// Guard for E1.6b (#2647): reconcile follows MapVerdict exactly, and
// reconciledPromptAttack is not called while MapVerdict gives no signal for
// a prompt-attack verdict. When #2647 makes MapVerdict (and so the gateway)
// type those verdicts, this fails until reconcile types them too: call
// reconciledPromptAttack from verdictWire and replace this guard with a
// test of the reconciled prompt-attack signal.
func TestPromptAttackReconcileWaitsForTheGateway(t *testing.T) {
	attacks := 0
	for _, c := range readGatewaySignalTypeCases(t) {
		if _, _, isAttack := reconciledPromptAttack(c.Labels); !isAttack {
			continue
		}
		attacks++
		if _, ok := guardrailoutcome.MapVerdict(c.DetectorType, c.Labels, c.Outcome); ok && !guardrailoutcome.IsErrorOutcome(c.Outcome) {
			t.Errorf("%s: MapVerdict now types a prompt-attack verdict; reconcile must type it as well (call reconciledPromptAttack in verdictWire, #2647)", c.Name)
		}
		if _, ok := reconcileInput(reconcileSourceVerdicts, verdictRowOf(c)); ok && !guardrailoutcome.IsErrorOutcome(c.Outcome) {
			t.Errorf("%s: reconcile backfills a prompt-attack verdict the gateway does not publish", c.Name)
		}
	}
	if attacks == 0 {
		t.Fatal("the case file has no prompt-attack verdict; the guard checks nothing")
	}
}
