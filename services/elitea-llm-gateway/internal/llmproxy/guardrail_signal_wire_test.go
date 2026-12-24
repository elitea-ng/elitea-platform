package llmproxy

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/guardrail"
)

// The shared wire case file elitea-main decodes and drains end to end
// (gateway_verdict_drain_postgres_integration_test.go there).
const signalWireFile = "../../../elitea-main/internal/securitysignal/testdata/gateway-signal-wire.json"

// producerWireCase names the case whose body the verdict producer must
// encode byte for byte.
const producerWireCase = "a blocked secret verdict from the verdict producer (E1.4b)"

// TestVerdictProducerEncodesTheSharedWireCase: the bytes the producer
// publishes for a blocked, validated secret verdict are the bytes of the
// shared case, which elitea-main's drain test ingests through the real
// consumer.
func TestVerdictProducerEncodesTheSharedWireCase(t *testing.T) {
	raw, err := os.ReadFile(signalWireFile)
	if err != nil {
		t.Fatalf("the shared wire case file is required: %v", err)
	}
	var doc struct {
		Cases []struct {
			Name    string `json:"name"`
			Subject string `json:"subject"`
			Body    string `json:"body"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	v := guardrail.Verdict{
		Stage: guardrail.StageInput, Row: "secrets row", Detector: "keys", DetectorType: guardrail.TypeSecrets,
		Action: guardrail.ActionBlock, Outcome: guardrail.OutcomeBlocked,
		Labels: []string{"confidence:high", "github-token"}, Confidence: "high",
		EventID: uuid.MustParse("0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a60"),
		Locator: &guardrail.Locator{Part: 1, Start: 4, End: 44},
	}
	src := verdictSignalSource{
		identity: identity{projectID: "00000000-0000-0000-0000-000000000042", userID: "00000000-0000-0000-0000-000000000007", executionID: "exec-0193a1b2"},
		route:    "/llm/v1/chat/completions",
		at:       time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC),
	}
	s, ok := verdictSignal(v, src)
	if !ok {
		t.Fatal("the verdict gave no signal")
	}
	got, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range doc.Cases {
		if c.Name != producerWireCase {
			continue
		}
		if string(got) != c.Body || s.Type.Subject() != c.Subject {
			t.Fatalf("producer encodes\n%s on %s\nthe case file has\n%s on %s", got, s.Type.Subject(), c.Body, c.Subject)
		}
		return
	}
	t.Fatalf("no case %q; the producer encodes\n%s", producerWireCase, got)
}

// TestVerdictSignalTimeIsWhenTheVerdictWasDecided: the signal of an input
// verdict on a long stream carries the verdict's decision time, not the end
// of the request.
func TestVerdictSignalTimeIsWhenTheVerdictWasDecided(t *testing.T) {
	decided := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	v := guardrail.Verdict{
		Stage: guardrail.StageInput, Row: "r", Detector: "keys", DetectorType: guardrail.TypeSecrets,
		Action: guardrail.ActionBlock, Outcome: guardrail.OutcomeBlocked, Confidence: "low",
		EventID: uuid.New(), DecidedAt: decided,
	}
	src := verdictSignalSource{route: "/llm/v1/chat/completions", at: decided.Add(10 * time.Minute)}
	s, ok := verdictSignal(v, src)
	if !ok || !s.Time.Equal(decided) {
		t.Fatalf("signal time = %v (ok %v), want %v", s.Time, ok, decided)
	}
}
