package llmproxy

// The gateway's side of the shared /llm caller contract
// (conformance/llm-caller/contract.json): every content guardrail refusal
// the file lists is the body this gateway writes for that refusal, byte for
// byte, so the Rust readers (libs/rust/llm-wire tests/contract.rs) and the
// gateway agree on one shape (ADR-0058 E6.2).

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/guardrail"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalpub"
)

func TestGuardrailRefusalsMatchTheCallerContract(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "conformance", "llm-caller", "contract.json"))
	if err != nil {
		t.Fatal(err)
	}
	var contract struct {
		Refusals []struct {
			Name   string `json:"name"`
			Status int    `json:"status"`
			Body   struct {
				Error json.RawMessage `json:"error"`
			} `json:"body"`
		} `json:"refusals"`
	}
	if err := json.Unmarshal(raw, &contract); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, c := range contract.Refusals {
		var e openAIErrorFields
		if len(c.Body.Error) == 0 || json.Unmarshal(c.Body.Error, &e) != nil || e.Type != guardrailErrorType {
			continue
		}
		outcome := guardrail.OutcomeBlocked
		if e.Code == guardrailCodeUnavailable {
			outcome = guardrail.OutcomeErrorClosed
		}
		// The row, detector and labels of the verdict never reach the body.
		v := &guardrail.Verdict{Stage: e.Stage, Row: "row", Detector: "detector", Labels: []string{"label"}, Outcome: outcome}
		b := guardrailRefusal(v, signalpub.NoticeReference(e.Reference))
		got, _ := json.Marshal(b.fields())
		var want, have map[string]any
		_ = json.Unmarshal(c.Body.Error, &want)
		_ = json.Unmarshal(got, &have)
		wantJSON, _ := json.Marshal(want)
		haveJSON, _ := json.Marshal(have)
		if b.status != c.Status || string(wantJSON) != string(haveJSON) {
			t.Errorf("%s: gateway writes %d %s, contract says %d %s", c.Name, b.status, haveJSON, c.Status, wantJSON)
		}
		seen[e.Code] = true
	}
	if !seen[guardrailCodeBlocked] || !seen[guardrailCodeUnavailable] {
		t.Fatalf("the contract lists the guardrail refusals %v, want both codes", seen)
	}
}
