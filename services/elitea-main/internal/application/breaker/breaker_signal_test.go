package breaker_test

// A breaker trip's signals (ADR-0058 E3.7b): the agent's project and
// application id, the rule and its numbers, and no free text (the Reason()
// sentence, the tool's quoted name in it) in any field.

import (
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/google/uuid"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/breaker"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

func TestBreakerTripSignalCarriesTheAgentAndNoFreeText(t *testing.T) {
	trip := breaker.Trip{
		Key: breaker.AgentKey{ProjectID: objectids.ProjectIDFromTestNumber(12), ApplicationID: objectids.ApplicationIDFromTestNumber(345)}, Tier: agentlifecycle.TierLow,
		Rule: breaker.RuleToolFailureStreak, ResumeRequires: safety.ResumeAnyAdmin,
		Unit: breaker.UnitConsecutiveFailures, Observed: 7, Threshold: 5,
		ToolName: "search_docs", ExecutionID: "exec-9",
	}
	// The event AgentBreaker.Trip appends in the suspension's transaction.
	event := securityaudit.SecurityEvent{
		ID: "0190a6c8-0000-7000-8000-000000000001", Type: securityaudit.TypeAgentBreaker,
		Action:  securitysignal.BreakerTrippedAction,
		Reasons: trip.AuditReasons(objectids.V4FromTestNumber[objectids.ObjectID](99)), PrincipalRef: "system:agent_breaker",
		ResourceType: "agent", ResourceID: trip.Key.ApplicationID.String(),
		ExecutionID: trip.ExecutionID, ToolName: trip.ToolName,
	}.InProject(uuid.UUID(trip.Key.ProjectID))
	signals := securitysignal.DeriveBreakerSignals(event)
	if len(signals) != 2 || signals[0].Type != securitysignal.TypeBreakerTripped || signals[1].Type != securitysignal.TypeFailureStreak {
		t.Fatalf("signals = %+v, want the trip and the failure streak", signals)
	}
	for _, s := range signals {
		if s.ProjectID != objectids.ProjectIDFromTestNumber(12) || s.Target == nil || s.Target.Type != "application" || s.Target.ID != trip.Key.ApplicationID.String() {
			t.Errorf("%s: project %s target %+v", s.Type, s.ProjectID, s.Target)
		}
		if s.Disposition != securitysignal.DispositionSuspended || s.Actor.Type != "system" {
			t.Errorf("%s: disposition %s actor %+v", s.Type, s.Disposition, s.Actor)
		}
		for _, l := range s.Labels {
			if strings.Contains(l, "Circuit breaker") || strings.Contains(l, " ") || strings.Contains(l, "suspension:") {
				t.Errorf("%s: free text or reference in label %q", s.Type, l)
			}
		}
	}
	if !contains(signals[0].Labels, "rule:tool_failure_streak") || !contains(signals[0].Labels, "observed:7") ||
		!contains(signals[0].Labels, "threshold:5") || !contains(signals[0].Labels, "unit:consecutive_failures") {
		t.Fatalf("trip labels = %v", signals[0].Labels)
	}
	if signals[0].ExecutionID != "" || signals[1].ExecutionID != "exec-9" || !contains(signals[1].Labels, "tool:search_docs") {
		t.Fatalf("streak = %+v", signals[1])
	}
	// Every other rule gives the trip only.
	for _, rule := range []breaker.Rule{breaker.RuleErrorRate, breaker.RuleSpendPerHour, breaker.RuleRunsPerHour} {
		other := trip
		other.Rule, other.ToolName, other.ExecutionID = rule, "", ""
		event.Reasons, event.ExecutionID, event.ToolName = other.AuditReasons(objectids.V4FromTestNumber[objectids.ObjectID](99)), "", ""
		if got := securitysignal.DeriveBreakerSignals(event); len(got) != 1 || !contains(got[0].Labels, "rule:"+string(rule)) {
			t.Errorf("%s: signals %+v", rule, got)
		}
	}
}

func contains(labels []string, want string) bool {
	for _, l := range labels {
		if l == want {
			return true
		}
	}
	return false
}
