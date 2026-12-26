// Package webhookgrant holds the rules of the grant of "run without asking"
// for an inbound webhook (ADR-0069 decision 14). They are pure functions of
// values, with no database, so that the route that makes a grant, the delivery
// that uses it and the start that admits it apply the SAME rules and cannot
// drift. A rule here is a floor: the grant of a person (ADR-0045) allows more,
// and a webhook is reachable from the network, so it allows less.
package webhookgrant

import (
	"sort"
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/approvalpolicy"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolcategory"
)

// Verdict is why a grant, or a tool of it, does not hold. The empty Verdict is
// "it holds".
type Verdict string

// The verdicts. The route answers each with its own typed reason; the delivery
// lapses the grant with ReasonPolicyChanged for the ones that depend on the
// platform's rules.
const (
	Holds Verdict = ""
	// CategoryNotAllowed: only external_send and write may be granted.
	CategoryNotAllowed Verdict = "category_not_allowed"
	// CategoryWithheld: the platform withholds the category from every grant.
	CategoryWithheld Verdict = "category_withheld"
	// TierNotAllowed: the agent is at the critical tier.
	TierNotAllowed Verdict = "tier_not_allowed"
	// TierRequiresHITL: the tier needs a hitl node before this category.
	TierRequiresHITL Verdict = "tier_requires_hitl"
	// ConditionalCandidate: the tool asks only after an untrusted read, so the
	// worker would not apply the grant to it.
	ConditionalCandidate Verdict = "conditional_candidate"
	// GuardrailSensitive: the administrators marked the tool as sensitive. A
	// guardrail is not an approval of the approval policy, and a grant lifts
	// only the second: the worker would answer the pause of such a tool with the
	// grant, so a grant never names it.
	GuardrailSensitive Verdict = "guardrail_sensitive"
)

// Allowed reports whether a tool of the category may be named at all: writes
// and sends. A delete, a payment and a code execution never run without a
// person for a webhook, whatever an administrator allows for a person's grant.
func Allowed(category toolcategory.Category) bool {
	return category == toolcategory.ExternalSend || category == toolcategory.Write
}

// Rules is what the verdict reads: the platform's settings as they are now.
type Rules struct {
	// Policy is the approval policy.
	Policy approvalpolicy.Policy
	// Withheld reports the categories no grant may name.
	Withheld func(toolcategory.Category) bool
	// UntrustedReadThenAct reports whether the "read untrusted, then act" rule
	// is on for a tier.
	UntrustedReadThenAct func(agentlifecycle.Tier) bool
}

// actCategory is a category the "read untrusted, then act" rule covers
// (libs/rust/agent-runtime, untrusted::is_act_category).
func actCategory(category toolcategory.Category) bool {
	return category == toolcategory.ExternalSend || category == toolcategory.Delete || category == toolcategory.Payment
}

// Judge answers whether a tool of category in an agent at tier may run under a
// webhook grant now. The order is the order a person would read the reasons.
func (r Rules) Judge(tier agentlifecycle.Tier, category toolcategory.Category) Verdict {
	switch {
	case !Allowed(category):
		return CategoryNotAllowed
	case tier == agentlifecycle.TierCritical:
		return TierNotAllowed
	case r.Withheld != nil && r.Withheld(category):
		return CategoryWithheld
	case r.Policy.RequiresHITL(tier) && approvalpolicy.GatedByHITL(category):
		return TierRequiresHITL
	case !r.Policy.Requires(tier, category) && r.UntrustedReadThenAct != nil &&
		r.UntrustedReadThenAct(tier) && actCategory(category):
		// The tier does not ask for this category on its own, and the rule asks
		// only after an untrusted read. The worker leaves such a tool out of
		// the grant, so a grant naming it would promise what it does not do.
		return ConditionalCandidate
	}
	return Holds
}

// JudgeTool is Judge for one tool, which also knows whether the administrators
// marked it as sensitive (a guardrail). A grant may lift only the approval of
// the approval policy, never a guardrail, so a sensitive tool cannot be named
// whatever its category. The reasons that say the grant could not hold the tool
// at all (the category, the tier, a withheld category, a hitl node) come first:
// they are the reasons that stay true when the guardrail is taken off.
func (r Rules) JudgeTool(tier agentlifecycle.Tier, category toolcategory.Category, sensitive bool) Verdict {
	verdict := r.Judge(tier, category)
	if sensitive && (verdict == Holds || verdict == ConditionalCandidate) {
		return GuardrailSensitive
	}
	return verdict
}

// SignedMode reports whether the auth mode of a webhook signs each delivery.
// A grant needs a signature: a bearer secret in a URL is replayable by anyone
// who sees one request, and a GitLab secret-token header is a bearer secret
// too.
//
// The two signing modes are pipelinetriggers.AuthModeHMACSHA256 and
// pipelinetriggers.AuthModeStandardWebhooks; a test in that package holds them
// equal to the values here.
func SignedMode(authMode string) bool {
	return authMode == SignedHMACSHA256 || authMode == SignedStandardWebhooks
}

// The auth modes that sign each delivery.
const (
	SignedHMACSHA256       = "hmac_sha256"
	SignedStandardWebhooks = "standard_webhooks_hmac"
)

// Key is a tool as a grant names it.
type Key struct{ Toolkit, Tool string }

// SortedKeys lists the keys in one stable order, for a digest or a compare.
func SortedKeys(keys []Key) []Key {
	out := append([]Key(nil), keys...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Toolkit != out[j].Toolkit {
			return out[i].Toolkit < out[j].Toolkit
		}
		return out[i].Tool < out[j].Tool
	})
	return out
}

// Wildcard reports a name that is a pattern: a grant names one toolkit and one
// tool exactly.
func Wildcard(name string) bool {
	return strings.ContainsAny(name, "*?[]") || strings.TrimSpace(name) == ""
}
