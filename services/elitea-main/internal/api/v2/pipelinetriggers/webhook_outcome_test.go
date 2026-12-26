package pipelinetriggers

import (
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"
)

// The outcome of the list is read from the answer. The one outcome an answer
// cannot tell is an owner without access, because the single refusal also
// answers a webhook that is paused.
func TestDeliveryOutcomeOf(t *testing.T) {
	for name, test := range map[string]struct {
		status      int
		ownerAccess bool
		repeated    bool
		want        string
	}{
		"a run":                     {http.StatusAccepted, false, false, deliveryOutcomeAccepted},
		"a repeated signed call":    {http.StatusAccepted, false, true, deliveryOutcomeDuplicate},
		"an event the filter skips": {http.StatusNoContent, false, false, deliveryOutcomeIgnored},
		"too many runs":             {http.StatusTooManyRequests, false, false, deliveryOutcomeTooManyRuns},
		"the run did not start":     {http.StatusServiceUnavailable, false, false, deliveryOutcomeStartFailed},
		"the single refusal":        {http.StatusUnauthorized, false, false, deliveryOutcomeRefused},
		"a refused input":           {http.StatusUnprocessableEntity, false, false, deliveryOutcomeRefused},
		"an owner without access":   {http.StatusUnauthorized, true, false, deliveryOutcomeRefusedOwnerAccess},
	} {
		if got := deliveryOutcomeOf(test.status, test.ownerAccess, test.repeated); got != test.want {
			t.Errorf("%s: outcome = %q, want %q", name, got, test.want)
		}
	}
}

func TestTruncateTextKeepsWholeCharacters(t *testing.T) {
	if got := truncateText("short", 128); got != "short" {
		t.Fatalf("a short text changed: %q", got)
	}
	text := strings.Repeat("€", 100) // 3 bytes each
	got := truncateText(text, 128)
	if len(got) > 128 || !utf8.ValidString(got) {
		t.Fatalf("cut to %d bytes, valid UTF-8 %v", len(got), utf8.ValidString(got))
	}
	if got != strings.Repeat("€", 42) {
		t.Fatalf("cut at %d characters, want 42", utf8.RuneCountInString(got))
	}
}

// A webhook runs the four kinds the table allows; a kind this release does not
// know is not served.
func TestWebhookKindServed(t *testing.T) {
	for kind, want := range map[string]bool{
		TargetKindPipeline:                 true,
		TargetKindAgent:                    true,
		TargetKindWorkspaceThread:          true,
		TargetKindExternalConditionRecheck: true,
		"laptop":                           false,
		"":                                 false,
	} {
		if got := webhookKindServed(kind); got != want {
			t.Errorf("webhookKindServed(%q) = %v, want %v", kind, got, want)
		}
	}
}
