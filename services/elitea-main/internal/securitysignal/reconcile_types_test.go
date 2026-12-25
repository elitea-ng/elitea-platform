package securitysignal

// The reconcile routine's mapping (ADR-0058 E1.9a, issue 2350) equals the
// gateway's: every verdict case of the shared case file
// (services/elitea-llm-gateway/internal/guardrail/testdata/signal_types.json,
// the file the gateway's producer is tested with) gives, from a stored row,
// exactly the signal the case names, or none.

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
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
		projectID: objectids.ProjectIDFromTestNumber(uint64(42)), userID: objectids.UserIDFromTestNumber(7), executionID: "exec-1", route: "/llm/v1/chat/completions",
		stage: "input", detectorType: c.DetectorType, outcome: c.Outcome, labels: c.Labels,
	}
}

// The reconcile routine's expected set equals the gateway's mapping for
// every verdict of the case file.
func TestReconcileMappingEqualsTheGateways(t *testing.T) {
	r := Builtin()
	for _, c := range readGatewaySignalTypeCases(t) {
		in, ok := reconcileInput(reconcileSourceVerdicts, verdictRowOf(c))
		if c.Signal != nil && c.Signal.Origin == OriginClientAttested {
			// Kept out of the reconcile path (ADR-0058 E9.11b).
			if ok {
				t.Errorf("%s: reconcile backfills an attested injection", c.Name)
			}
			continue
		}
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
		wantOrigin, wantRole := c.Signal.Origin, c.Signal.ActorRole
		if wantOrigin == "" {
			wantOrigin = OriginServer
		}
		if wantRole == "" {
			wantRole = "subject"
		}
		if in.Attribution != AttributionReconciled || in.EventID != reconcileTestEventID || in.Origin != wantOrigin ||
			in.ProjectID != objectids.ProjectIDFromTestNumber(uint64(42)) || in.ExecutionID != "exec-1" || in.Actor.UserID != objectids.UserIDFromTestNumber(7) || in.Actor.Role != wantRole || in.producer != "gateway" {
			t.Errorf("%s: reconciled input %+v, want origin %s role %s", c.Name, in, wantOrigin, wantRole)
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
		row := reconcileRow{id: 1, at: time.Now(), eventID: reconcileTestEventID, projectID: objectids.ProjectIDFromTestNumber(uint64(42)), userID: objectids.UserIDFromTestNumber(7),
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

// The reconciled prompt-attack signal equals the gateway's for every cell
// of the table (ADR-0058 E1.6b, #2647): every origin by every combination
// of found_in labels, through the whole reconcile path (row -> wire ->
// ingest value) against the gateway's mapping (MapVerdict).
func TestReconciledPromptAttackEqualsTheGatewayForEveryCell(t *testing.T) {
	origins := []string{"", guardrailoutcome.OriginServer, guardrailoutcome.OriginClient, "client_attested"}
	founds := [][]string{nil, {"user_turn"}, {"tool_result"}, {"envelope"}, {"tool_result", "envelope"},
		{"user_turn", "envelope"}, {"user_turn", "tool_result"}, {"user_turn", "tool_result", "envelope"}}
	r := Builtin()
	cells := 0
	for _, origin := range origins {
		for _, found := range founds {
			for _, outcome := range []string{guardrailoutcome.Flagged, guardrailoutcome.Blocked, guardrailoutcome.Warned, guardrailoutcome.Masked} {
				labels := []string{guardrailoutcome.LabelSlotPromptInjection, guardrailoutcome.ConfidenceLabel(guardrailoutcome.ConfidenceMedium)}
				if origin != "" {
					labels = append(labels, guardrailoutcome.OriginLabel(origin))
				}
				for _, f := range found {
					labels = append(labels, guardrailoutcome.FoundInLabel(f))
				}
				live, liveOK := guardrailoutcome.MapVerdict(guardrailoutcome.DetectorTypeHTTP, labels, outcome)
				if live.Origin == OriginClientAttested {
					// Typed live only (ADR-0058 E9.11b).
					liveOK = false
				}
				row := verdictRowOf(gatewaySignalTypeCase{DetectorType: guardrailoutcome.DetectorTypeHTTP, Labels: labels, Outcome: outcome})
				in, ok := reconcileInput(reconcileSourceVerdicts, row)
				if ok != liveOK {
					t.Errorf("%v %s: reconciled %v, the gateway %v", labels, outcome, ok, liveOK)
					continue
				}
				if !ok {
					continue
				}
				cells++
				wantRole := live.ActorRole
				if in.Type != live.Type || in.Origin != live.Origin || in.Actor.Role != wantRole || in.Attribution != AttributionReconciled ||
					in.Provenance != nil {
					t.Errorf("%v %s: reconciled %s origin %s role %s, the gateway %+v", labels, outcome, in.Type, in.Origin, in.Actor.Role, live)
				}
				if _, err := r.DefaultSeverity(in.Type, in.Disposition, ""); err != nil {
					t.Errorf("%v %s: the registry refuses %s/%s: %v", labels, outcome, in.Type, in.Disposition, err)
				}
			}
		}
	}
	if cells == 0 {
		t.Fatal("no cell gave a signal")
	}
}

// A prompt-attack row a gateway wrote before E1.6b (no origin label) gave
// no signal on the stream, so reconcile backfills none: a backfill pass
// over such rows yields zero inputs (the reconciled counter cannot move),
// which keeps the reconciled-signal rate alert (#2637) quiet on upgrade.
func TestLegacyPromptAttackRowsStaySilent(t *testing.T) {
	var rows []reconcileRow
	for n, labels := range [][]string{
		{"confidence:medium", "prompt_injection", "slot:prompt_injection"},
		{"confidence:medium", "prompt_injection"},
		{"claimed_part:envelope", "confidence:medium", "prompt_injection", "slot:prompt_injection"},
		{"claimed_part:tool_result", "prompt_injection", "slot:prompt_injection"},
	} {
		for _, outcome := range []string{guardrailoutcome.Flagged, guardrailoutcome.Blocked} {
			row := verdictRowOf(gatewaySignalTypeCase{DetectorType: guardrailoutcome.DetectorTypeHTTP, Labels: labels, Outcome: outcome})
			row.id = int64(len(rows) + 1)
			row.eventID = fmt.Sprintf("0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f%04x", n*2+len(rows))
			rows = append(rows, row)
		}
	}
	inputs, _ := reconcileInputs(reconcileSourceVerdicts, rows)
	if len(inputs) != 0 {
		t.Fatalf("a backfill pass over %d legacy prompt-attack rows gave %d signals: %+v", len(rows), len(inputs), inputs)
	}
}

// A verdict row with more labels than a signal holds keeps the same leading
// labels as the gateway's published signal (guardrailoutcome.LeadingLabel):
// the confidence, the claimed part and the typing labels survive the cut.
func TestReconcileLabelsKeepTheTypingLabelsAtTheLimit(t *testing.T) {
	labels := []string{"prompt_injection"}
	for n := range 20 {
		labels = append(labels, fmt.Sprintf("category_%d", n))
	}
	labels = append(labels, "claimed_part:envelope", "found_in:user_turn", "origin:client", "confidence:medium")
	got := reconcileLabels(labels)
	for _, want := range []string{"confidence:medium", "claimed_part:envelope", "found_in:user_turn", "origin:client"} {
		if !slices.Contains(got, want) {
			t.Fatalf("labels %v lack %s", got, want)
		}
	}
}
