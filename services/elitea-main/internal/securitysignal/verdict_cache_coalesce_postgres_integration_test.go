package securitysignal

// One poisoned part in ten model calls of one run (ADR-0058 decision 3,
// "One poisoned document is one fact"; E1.17, issue 2565). The gateway's
// per-run verdict cache scans the part once and still publishes one signal
// per model call: ten content.prompt_injection signals with ten event ids,
// the same run and the same keyed digest. Decoded from the gateway wire and
// ingested here, they are ONE ledger row and one coalescing window that
// counts the nine later calls: one fact, with every call accounted for. The
// signals come from the built-in injection heuristic (E1.11, issue 2352), so
// this also proves Main declares its detector class at low confidence.

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
)

func TestTenCallsOfOneRunAreOneLedgerRowAndOneWindow(t *testing.T) {
	pool := newLedgerPool(t, 4)
	clock := newTestClock(time.Date(2026, 12, 5, 9, 0, 30, 0, time.UTC))
	ing := coalescingIngester(t, clock, nil)
	digest := "k1:" + strings.Repeat("3f", 32)
	subject := GatewaySignalSubject(gatewayTypePromptInjection)

	var first Row
	var firstOut Outcome
	for call := range 10 {
		eventID := uuid.NewString()
		body, err := json.Marshal(map[string]any{
			"v": 1, "event_id": eventID, "type": gatewayTypePromptInjection, "disposition": "flagged",
			"confidence": guardrailoutcome.ConfidenceLow,
			"detector": map[string]any{"component": guardrailoutcome.SignalComponent, "name": guardrailoutcome.DetectorInjectionHeuristic,
				"type": guardrailoutcome.DetectorTypeInjectionHeuristic},
			"labels":     []string{"confidence:low", "found_in:tool_result", "origin:server", "prompt_injection", "slot:prompt_injection"},
			"project_id": "00000000-0000-0000-0000-000000000007", "user_id": "00000000-0000-0000-0000-000000000011", "execution_id": "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a77",
			"stage": "input", "route": "/llm/v1/chat/completions",
			"time":   clock.Now().Add(time.Duration(call) * time.Second).Format(time.RFC3339Nano),
			"origin": "server", "actor_role": "affected",
			"provenance": map[string]any{"kind": "tool_result", "toolkit": "web_search", "digest": digest},
		})
		if err != nil {
			t.Fatal(err)
		}
		in, err := DecodeGatewaySignal(subject, eventID, body)
		if err != nil {
			t.Fatalf("call %d: decode: %v", call, err)
		}
		clock.Set(clock.Now().Add(time.Second))
		row, out := mustIngest(t, pool, ing, in)
		if call == 0 {
			if out.Coalesced || !out.WindowID.Valid() {
				t.Fatalf("the first call: %+v", out)
			}
			first, firstOut = row, out
			continue
		}
		if !out.Coalesced || out.Duplicate || out.WindowID != firstOut.WindowID {
			t.Fatalf("call %d: %+v, want folded into window %d", call, out, firstOut.WindowID)
		}
	}
	if n := countSignals(t, pool, `signal_type = 'content.prompt_injection'`); n != 1 {
		t.Fatalf("%d ledger rows, want one", n)
	}
	if n := countRows(t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_windows`); n != 1 {
		t.Fatalf("%d windows, want one", n)
	}
	w := windowByID(t, pool, firstOut.WindowID)
	if w.count != 9 || w.firstEvent != first.EventID {
		t.Fatalf("window count %d first %s: the row and the window must cover all ten calls", w.count, w.firstEvent)
	}
	var confidence string
	if err := pool.QueryRow(t.Context(), `SELECT convert_from(canonical, 'UTF8')::jsonb #>> '{signal,confidence}'
  FROM elitea_runtime.security_signals WHERE event_id = $1::uuid`, first.EventID).Scan(&confidence); err != nil {
		t.Fatal(err)
	}
	if confidence != guardrailoutcome.ConfidenceLow {
		t.Fatalf("stored confidence %q, want low (the heuristic's declared class)", confidence)
	}
}
