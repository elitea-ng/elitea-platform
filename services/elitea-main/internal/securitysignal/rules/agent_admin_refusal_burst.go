package rules

// The rule derived.agent_admin_refusal_burst of ADR-0064 section 5
// ("Security signals", story F.4, issue 3807; ADR-0058 Amendment 2). One
// administration MCP call refused is routine: a missing scope, a stale
// sign-in. Many in a few minutes from one client of one person is a client
// that is probing what it may do, or looping on a refusal.
//
// It counts access.agent_admin_refused, by the person (the subject) and the
// client (the target {type mcp_client}), so ten refusals spread over several
// clients or several people never add up. It counts signals, not distinct
// things: ten refusals of the same tool are ten. The defaults are the
// ADR's: 10 within 5 minutes (the same defaults as derived.authn_burst),
// minimum confidence medium. The signal has no detector and comes from the
// server, so it counts as high. The rule is tuned on the rules page like
// every derived.* rule (Overrides) and is never removed. The derived signal
// is medium (the registry's row).

import (
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// The code defaults of the rule.
const (
	AgentAdminRefusalBurstThreshold = 10
	AgentAdminRefusalBurstWindow    = 5 * time.Minute
)

// AgentAdminRefusalBurst is the rule as registered on Default.
func AgentAdminRefusalBurst() Rule {
	return Rule{
		ID:            securitysignal.TypeAgentAdminRefusalBurst,
		GroupBy:       GroupByUser,
		Title:         "Many refused administration MCP calls from one person and client (the group key is the person and the client together)",
		Types:         []string{securitysignal.TypeAgentAdminRefused},
		Groups:        agentAdminRefusalBurstGroups,
		Member:        MemberSignal,
		Threshold:     AgentAdminRefusalBurstThreshold,
		Window:        AgentAdminRefusalBurstWindow,
		MinConfidence: securitysignal.ConfidenceMedium,
	}
}

// agentAdminRefusalBurstGroups is the one group of a refusal: the person and
// the client together. A refusal with no person, or naming no client, counts
// nowhere: it would otherwise pool every anonymous refusal into one group.
func agentAdminRefusalBurstGroups(e securitysignal.Entry) []Group {
	person, ok := BySubject(e)
	if !ok {
		return nil
	}
	if t := e.Target; t == nil || t.Type != securitysignal.TargetTypeMCPClient {
		return nil
	}
	client, ok := ByTarget(e)
	if !ok {
		return nil
	}
	both, ok := Compose(person, client)
	if !ok {
		return nil
	}
	return []Group{{Key: both, Signals: true}}
}

func init() {
	if err := Register(AgentAdminRefusalBurst()); err != nil {
		panic(err)
	}
}
