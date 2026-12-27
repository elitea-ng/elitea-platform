package repos

import "testing"

// A card names where a call goes (ADR-0044 amendment 2). The ledger row keeps
// the same text, for a root pause and for a card with a display.
func TestApprovalCallKeepsTheResolvedTargetOfTheCard(t *testing.T) {
	root := map[string]any{
		"tool_name": "create_issue", "toolkit_type": "github",
		"resolved_target": "github: acme/widgets",
	}
	card := map[string]any{"display": map[string]any{
		"tool_name": "create_issue", "resolved_target": "  qtest: 7  ",
	}}
	if got := approvalCallOf(root).ResolvedTarget; got != "github: acme/widgets" {
		t.Fatalf("root target = %q", got)
	}
	if got := approvalCallOf(card).ResolvedTarget; got != "qtest: 7" {
		t.Fatalf("card target = %q", got)
	}
	if got := approvalCallOf(map[string]any{"tool_name": "x"}).ResolvedTarget; got != "" {
		t.Fatalf("a call with no target records %q", got)
	}
}

// A target with a line break or a bidirectional override is not recorded; the
// call is, with the rest of the card.
func TestApprovalCallDropsATargetThatIsNotPlainText(t *testing.T) {
	for _, target := range []string{"github: acme/wid\ngets", "github: acme/wid\u202egets",
		"github: acme/wid\u2028gets", "github: acme/wid\u200bgets", "github: acme/wid\u0007gets"} {
		call := approvalCallOf(map[string]any{"tool_name": "create_issue", "resolved_target": target})
		if call.ResolvedTarget != "" || call.ToolName != "create_issue" {
			t.Fatalf("%q: target %q, tool %q", target, call.ResolvedTarget, call.ToolName)
		}
	}
}
