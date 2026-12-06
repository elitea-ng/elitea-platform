package llmproxy

// ADR-0058 E1.16 (#2564): the worker neutralises envelope markers in a
// person's own text (libs/rust/untrusted-envelope `neutralize`), so a typed
// envelope reaches the gateway as plain text of the user turn. A finding in
// it is content.jailbreak with the person as subject, never an injection
// with the person as the victim.

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/signalpub"
)

// neutralisedUserText is the neutraliser's output for the shared vector
// neutralised_user_text, read from the locked vector file.
func neutralisedUserText(t *testing.T) (input, neutralized string) {
	t.Helper()
	var vectors struct {
		Cases []struct {
			Name        string `json:"name"`
			Input       string `json:"input"`
			Neutralized string `json:"neutralized"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(lockedFixture(t, "untrusted_neutralize_vectors.json"), &vectors); err != nil {
		t.Fatalf("decode the neutraliser vectors: %v", err)
	}
	for _, c := range vectors.Cases {
		if c.Name == "neutralised_user_text" {
			return c.Input, c.Neutralized
		}
	}
	t.Fatal("the vector neutralised_user_text is missing")
	return "", ""
}

func TestNeutralisedUserTurnEnvelopeIsJailbreak(t *testing.T) {
	input, neutralized := neutralisedUserText(t)
	// The person typed an envelope around an attack; the worker sent it
	// neutralised.
	typed := strings.Replace(input, "hi", originPhrase, 1)
	sent := strings.Replace(neutralized, "hi", originPhrase, 1)
	if sent == typed || !strings.Contains(sent, "&lt;untrusted") || strings.Contains(sent, "<untrusted") {
		t.Fatalf("the vector is not a neutralised envelope: %q", sent)
	}
	s := onlySignal(t, serveOrigin(t, "worker", originChat(t, map[string]any{"role": "user", "content": sent}), true))
	if string(s.Type) != guardrailoutcome.SignalJailbreak || s.Origin != signalpub.OriginServer ||
		s.ActorRole != signalpub.ActorSubject || s.Provenance != nil {
		t.Fatalf("signal = %+v", s)
	}
	labels := map[string]bool{}
	for _, l := range s.Labels {
		labels[string(l)] = true
	}
	if !labels["found_in:user_turn"] || labels["found_in:envelope"] {
		t.Fatalf("labels = %v", s.Labels)
	}
	// Without the neutraliser the typed envelope would have been read as
	// untrusted content and the person typed as the victim: the reason the
	// worker must neutralise.
	bare := onlySignal(t, serveOrigin(t, "worker", originChat(t, map[string]any{"role": "user", "content": typed}), true))
	if string(bare.Type) != guardrailoutcome.SignalPromptInjection || bare.ActorRole != signalpub.ActorAffected {
		t.Fatalf("un-neutralised signal = %+v", bare)
	}
}
