package pipelinetriggers

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/webhookgrant"
)

// The rules of a grant name the two signing modes by text, because the domain
// package cannot import this one. A rename here must not leave a mode that
// signs each request outside the rule, nor a bearer mode inside it.
func TestTheGrantRulesNameTheSameSigningModesAsTheWebhook(t *testing.T) {
	if webhookgrant.SignedHMACSHA256 != AuthModeHMACSHA256 || webhookgrant.SignedStandardWebhooks != AuthModeStandardWebhooks {
		t.Fatal("the signing modes of the grant rules differ from the ones of the webhook")
	}
	for _, mode := range []string{AuthModeToken, AuthModeHMACSHA256, AuthModeStandardWebhooks} {
		if webhookgrant.SignedMode(mode) != modeSigns(mode) {
			t.Fatalf("mode %q: the grant rules and the webhook disagree on whether it signs", mode)
		}
	}
}
