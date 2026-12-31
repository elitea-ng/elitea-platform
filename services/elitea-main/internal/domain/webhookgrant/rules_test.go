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

func TestCandidates(t *testing.T) {
	highRules := Rules{
		Policy:               approvalpolicy.DefaultPolicy(),
		UntrustedReadThenAct: func(tier agentlifecycle.Tier) bool { return tier == agentlifecycle.TierLow },
	}
	send := func(toolkit, name string, targets bool, list ...string) Tool {
		return Tool{Toolkit: toolkit, Name: name, Category: toolcategory.ExternalSend, HasTargets: targets, Targets: list}
	}
	type want struct {
		name   string
		named  bool
		reason string
		any    bool
	}
	cases := []struct {
		label    string
		rules    Rules
		tier     agentlifecycle.Tier
		governed bool
		tools    []Tool
		want     []want
	}{
		{
			label: "a send at the high tier with a target list can be named",
			rules: highRules, tier: agentlifecycle.TierHigh,
			tools: []Tool{send("github", "create_issue_comment", true, "acme/service")},
			want:  []want{{"create_issue_comment", true, "", false}},
		},
		{
			label: "a family with targets and no list cannot be named",
			rules: highRules, tier: agentlifecycle.TierHigh,
			tools: []Tool{send("github", "create_issue_comment", true)},
			want:  []want{{"create_issue_comment", false, ReasonTargetListRequired, false}},
		},
		{
			label: "a toolkit with no targets needs the owner to confirm any target",
			rules: highRules, tier: agentlifecycle.TierHigh,
			tools: []Tool{send("slack", "post_message", false)},
			want:  []want{{"post_message", true, "", true}},
		},
		{
			label: "under credential governance a toolkit with no targets cannot be named",
			rules: highRules, tier: agentlifecycle.TierHigh, governed: true,
			tools: []Tool{send("slack", "post_message", false)},
			want:  []want{{"post_message", false, ReasonAnyTargetGoverned, false}},
		},
		{
			label: "a delete that the policy names is listed and cannot be named",
			rules: highRules, tier: agentlifecycle.TierHigh,
			tools: []Tool{{Toolkit: "github", Name: "delete_file", Category: toolcategory.Delete, HasTargets: true, Targets: []string{"acme/service"}}},
			want:  []want{{"delete_file", false, string(CategoryNotAllowed), false}},
		},
		{
			label: "a tool the policy does not name at the low tier is not listed",
			rules: Rules{Policy: approvalpolicy.DefaultPolicy()}, tier: agentlifecycle.TierLow,
			tools: []Tool{send("slack", "post_message", false)},
			want:  nil,
		},
		{
			label: "a send that asks after untrusted input is listed and cannot be named",
			rules: highRules, tier: agentlifecycle.TierLow,
			tools: []Tool{send("slack", "post_message", false)},
			want:  []want{{"post_message", false, string(ConditionalCandidate), false}},
		},
		{
			label: "the critical tier names nothing",
			rules: highRules, tier: agentlifecycle.TierCritical,
			tools: []Tool{send("slack", "post_message", false)},
			want:  []want{{"post_message", false, string(TierNotAllowed), false}},
		},
		{
			label: "a tool the administrators marked sensitive is listed, a read among them cannot be named",
			rules: Rules{Policy: approvalpolicy.DefaultPolicy()}, tier: agentlifecycle.TierLow,
			tools: []Tool{{Toolkit: "jira", Name: "get_issue", Category: toolcategory.Read, Sensitive: true}},
			want:  []want{{"get_issue", false, string(CategoryNotAllowed), false}},
		},
		{
			label: "a write the administrators marked sensitive cannot be named: a grant never lifts a guardrail",
			rules: Rules{Policy: approvalpolicy.DefaultPolicy()}, tier: agentlifecycle.TierLow,
			tools: []Tool{{Toolkit: "jira", Name: "add_comment", Category: toolcategory.Write, Sensitive: true, HasTargets: false}},
			want:  []want{{"add_comment", false, string(GuardrailSensitive), false}},
		},
		{
			label: "a send the policy names and the administrators marked sensitive says guardrail, not target",
			rules: highRules, tier: agentlifecycle.TierHigh,
			tools: []Tool{{Toolkit: "github", Name: "create_issue_comment", Category: toolcategory.ExternalSend, Sensitive: true, HasTargets: true, Targets: []string{"acme/service"}}},
			want:  []want{{"create_issue_comment", false, string(GuardrailSensitive), false}},
		},
		{
			label: "a sensitive send that also asks after untrusted input says guardrail",
			rules: highRules, tier: agentlifecycle.TierLow,
			tools: []Tool{{Toolkit: "slack", Name: "post_message", Category: toolcategory.ExternalSend, Sensitive: true}},
			want:  []want{{"post_message", false, string(GuardrailSensitive), false}},
		},
		{
			label: "a send that always asks stops a run at a tier whose policy does not ask, and can be named",
			rules: Rules{Policy: approvalpolicy.DefaultPolicy()}, tier: agentlifecycle.TierLow,
			tools: []Tool{
				{Toolkit: "mail", Name: "send_mail", Category: toolcategory.ExternalSend, AlwaysAsks: true},
				send("slack", "post_message", false),
			},
			want: []want{{"send_mail", true, "", true}},
		},
		{
			label: "a delete that always asks stops a run and can never be named",
			rules: Rules{Policy: approvalpolicy.DefaultPolicy()}, tier: agentlifecycle.TierLow,
			tools: []Tool{{Toolkit: "mail", Name: "delete_message", Category: toolcategory.Delete, AlwaysAsks: true}},
			want:  []want{{"delete_message", false, string(CategoryNotAllowed), false}},
		},
		{
			label: "tools that can be named come first",
			rules: highRules, tier: agentlifecycle.TierHigh,
			tools: []Tool{send("github", "a_send", true), send("slack", "b_send", false)},
			want:  []want{{"b_send", true, "", true}, {"a_send", false, ReasonTargetListRequired, false}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			got := tc.rules.Candidates(tc.tier, tc.governed, tc.tools)
			if len(got) != len(tc.want) {
				t.Fatalf("got %d candidates, want %d: %+v", len(got), len(tc.want), got)
			}
			for i, candidate := range got {
				w := tc.want[i]
				if candidate.Name != w.name || candidate.CanBeNamed != w.named || candidate.Reason != w.reason || candidate.AnyTarget != w.any {
					t.Fatalf("candidate %d = %s named=%v reason=%q any=%v, want %+v", i, candidate.Name, candidate.CanBeNamed, candidate.Reason, candidate.AnyTarget, w)
				}
				if len(candidate.StopsBecause) == 0 {
					t.Fatalf("candidate %s says nothing about why it stops a run", candidate.Name)
				}
			}
		})
	}
}

// A guardrail is not an approval of the approval policy. A grant lifts only the
// second, so a tool the administrators marked sensitive is never named, and the
// reasons that hold even without the guardrail keep their place first.
func TestJudgeToolNeverLiftsAGuardrail(t *testing.T) {
	rules := Rules{Policy: approvalpolicy.DefaultPolicy()}
	cases := []struct {
		name      string
		tier      agentlifecycle.Tier
		category  toolcategory.Category
		sensitive bool
		want      Verdict
	}{
		{"a write that is not marked", agentlifecycle.TierLow, toolcategory.Write, false, Holds},
		{"a write that is marked", agentlifecycle.TierLow, toolcategory.Write, true, GuardrailSensitive},
		{"a delete that is marked keeps the reason of its category", agentlifecycle.TierLow, toolcategory.Delete, true, CategoryNotAllowed},
		{"the critical tier keeps its reason", agentlifecycle.TierCritical, toolcategory.Write, true, TierNotAllowed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := rules.JudgeTool(tc.tier, tc.category, tc.sensitive); got != tc.want {
				t.Fatalf("JudgeTool = %q, want %q", got, tc.want)
			}
		})
	}
}
