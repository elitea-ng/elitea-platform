package webhookgrant

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/approvalpolicy"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolcategory"
)

func TestJudge(t *testing.T) {
	onFor := func(tiers ...agentlifecycle.Tier) func(agentlifecycle.Tier) bool {
		return func(tier agentlifecycle.Tier) bool {
			for _, candidate := range tiers {
				if candidate == tier {
					return true
				}
			}
			return false
		}
	}
	withhold := func(categories ...toolcategory.Category) func(toolcategory.Category) bool {
		return func(category toolcategory.Category) bool {
			for _, candidate := range categories {
				if candidate == category {
					return true
				}
			}
			return false
		}
	}
	hitlHigh := approvalpolicy.DefaultPolicy()
	hitlHigh.RequireHITL = []agentlifecycle.Tier{agentlifecycle.TierHigh}
	cases := []struct {
		name     string
		rules    Rules
		tier     agentlifecycle.Tier
		category toolcategory.Category
		want     Verdict
	}{
		{"a write at the low tier", Rules{Policy: approvalpolicy.DefaultPolicy()}, agentlifecycle.TierLow, toolcategory.Write, Holds},
		{"a send at the high tier, which asks by default", Rules{Policy: approvalpolicy.DefaultPolicy(), UntrustedReadThenAct: onFor(agentlifecycle.TierHigh)},
			agentlifecycle.TierHigh, toolcategory.ExternalSend, Holds},
		{"a read is not a tool to grant", Rules{Policy: approvalpolicy.DefaultPolicy()}, agentlifecycle.TierLow, toolcategory.Read, CategoryNotAllowed},
		{"a delete", Rules{Policy: approvalpolicy.DefaultPolicy()}, agentlifecycle.TierLow, toolcategory.Delete, CategoryNotAllowed},
		{"a payment", Rules{Policy: approvalpolicy.DefaultPolicy()}, agentlifecycle.TierLow, toolcategory.Payment, CategoryNotAllowed},
		{"a code execution", Rules{Policy: approvalpolicy.DefaultPolicy()}, agentlifecycle.TierLow, toolcategory.CodeExecution, CategoryNotAllowed},
		{"the critical tier", Rules{Policy: approvalpolicy.DefaultPolicy()}, agentlifecycle.TierCritical, toolcategory.Write, TierNotAllowed},
		{"a withheld category", Rules{Policy: approvalpolicy.DefaultPolicy(), Withheld: withhold(toolcategory.Write)},
			agentlifecycle.TierLow, toolcategory.Write, CategoryWithheld},
		{"a tier that needs a hitl node", Rules{Policy: hitlHigh}, agentlifecycle.TierHigh, toolcategory.ExternalSend, TierRequiresHITL},
		{"a send that asks only after an untrusted read", Rules{Policy: approvalpolicy.DefaultPolicy(), UntrustedReadThenAct: onFor(agentlifecycle.TierLow)},
			agentlifecycle.TierLow, toolcategory.ExternalSend, ConditionalCandidate},
		{"a send when the rule is off for the tier", Rules{Policy: approvalpolicy.DefaultPolicy(), UntrustedReadThenAct: onFor(agentlifecycle.TierHigh)},
			agentlifecycle.TierLow, toolcategory.ExternalSend, Holds},
		{"a write is never a conditional candidate", Rules{Policy: approvalpolicy.DefaultPolicy(), UntrustedReadThenAct: onFor(agentlifecycle.TierLow)},
			agentlifecycle.TierLow, toolcategory.Write, Holds},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.rules.Judge(tc.tier, tc.category); got != tc.want {
				t.Fatalf("Judge = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSignedMode(t *testing.T) {
	for mode, want := range map[string]bool{"hmac_sha256": true, "standard_webhooks_hmac": true, "token": false, "": false, "bearer": false} {
		if got := SignedMode(mode); got != want {
			t.Fatalf("SignedMode(%q) = %v", mode, got)
		}
	}
}

func TestWildcard(t *testing.T) {
	for name, want := range map[string]bool{"github": false, "create_issue": false, "*": true, "git*": true, "": true, "  ": true} {
		if got := Wildcard(name); got != want {
			t.Fatalf("Wildcard(%q) = %v", name, got)
		}
	}
}
