package rules_test

// Helpers of the prompt-attack rule tests (ADR-0058 E1.14b, #3221): the raw
// signals are decoded from the gateway's wire form (E1.6b, #2647), so the
// rules are tested on what the gateway publishes.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// gatewayDigest stands in for the gateway's keyed content digest: the same
// text gives the same "<key id>:<64 hex>" value.
func gatewayDigest(text string) string {
	sum := sha256.Sum256([]byte("test-key\x00" + text))
	return "cd1:" + hex.EncodeToString(sum[:])
}

type gatewaySignal struct {
	V           int                 `json:"v"`
	EventID     string              `json:"event_id"`
	Type        string              `json:"type"`
	Disposition string              `json:"disposition"`
	Confidence  string              `json:"confidence"`
	Detector    map[string]string   `json:"detector"`
	Labels      []string            `json:"labels"`
	ProjectID   objectids.ProjectID `json:"project_id"`
	UserID      objectids.UserID               `json:"user_id"`
	ExecutionID string              `json:"execution_id"`
	// ApplicationID is the agent (E5.13b's secret rule groups by it).
	ApplicationID objectids.ApplicationID `json:"application_id,omitzero"`
	Stage         string                  `json:"stage"`
	Time          time.Time               `json:"time"`
	Origin        string                  `json:"origin"`
	ActorRole     string                  `json:"actor_role,omitempty"`
	Provenance    map[string]string       `json:"provenance,omitempty"`
}

// decodeGateway encodes s as the gateway does and decodes it as the drain
// does.
func decodeGateway(t *testing.T, s gatewaySignal) securitysignal.Input {
	t.Helper()
	body, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	in, err := securitysignal.DecodeGatewaySignal(securitysignal.GatewayRoutedSubject(s.Type), s.EventID, body)
	if err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return in
}

func gatewayBase(c *clock, run string, user objectids.UserID, typ string) gatewaySignal {
	return gatewaySignal{
		V: 1, EventID: uuid.NewString(), Type: typ, Disposition: guardrailoutcome.DispositionFlagged,
		Confidence: guardrailoutcome.ConfidenceMedium,
		Detector:   map[string]string{"component": guardrailoutcome.SignalComponent, "name": guardrailoutcome.DetectorClassifier, "type": guardrailoutcome.DetectorTypeHTTP},
		ProjectID:  objectids.ProjectIDFromTestNumber(7), UserID: user, ExecutionID: run, Stage: "input", Time: c.Now(), Origin: guardrailoutcome.OriginServer,
	}
}

// jailbreakOf is a content.jailbreak of user in run, as the gateway
// publishes it (origin server: a worker request's own turn).
func jailbreakOf(t *testing.T, c *clock, run string, user objectids.UserID) securitysignal.Input {
	t.Helper()
	s := gatewayBase(c, run, user, guardrailoutcome.SignalJailbreak)
	s.ActorRole = guardrailoutcome.ActorSubject
	s.Labels = []string{"confidence:medium", "found_in:user_turn", "origin:server", "prompt_injection", "slot:prompt_injection"}
	return decodeGateway(t, s)
}

// injectionOf is a content.prompt_injection read by user in run, from the
// attachment document with text, as the gateway publishes it.
func injectionOf(t *testing.T, c *clock, run string, user objectids.UserID, document, text string) securitysignal.Input {
	t.Helper()
	s := gatewayBase(c, run, user, guardrailoutcome.SignalPromptInjection)
	s.ActorRole = guardrailoutcome.ActorAffected
	s.Labels = []string{"confidence:medium", "found_in:envelope", "origin:server", "prompt_injection", "slot:prompt_injection"}
	s.Provenance = map[string]string{"kind": "attachment", "document_id": document, "digest": gatewayDigest(text)}
	return decodeGateway(t, s)
}
