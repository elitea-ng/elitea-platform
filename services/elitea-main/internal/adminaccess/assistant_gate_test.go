package adminaccess_test

import (
	"net/http"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

// The gate of the admin assistant's turn (ADR-0064 section 4): it reads. Every
// entry that changes something is refused whatever the person holds, and so is
// every entry marked console only. A plan step is admitted: it changes nothing.
func TestTheAssistantGateAdmitsAReadAndAPlanStepAndRefusesEveryChange(t *testing.T) {
	read := adminaccess.Action{Method: http.MethodGet, Pattern: "/api/v2/console/auth_users/{mode}"}
	if refusal := adminaccess.AssistantGate([]adminaccess.Action{read}, false); refusal != nil {
		t.Fatalf("a read is refused: %+v", refusal)
	}
	for name, entry := range map[string]adminaccess.Action{
		"a post":        {Method: http.MethodPost, Pattern: "/api/v2/console/auth_users/{mode}"},
		"a put":         {Method: http.MethodPut, Pattern: "/api/v2/console/auth_users/{mode}"},
		"a delete":      {Method: http.MethodDelete, Pattern: "/api/v2/console/auth_users/{mode}"},
		"a console one": {Method: http.MethodGet, Pattern: "/api/v2/console/anything", ConsoleOnly: true},
	} {
		refusal := adminaccess.AssistantGate([]adminaccess.Action{entry}, false)
		if refusal == nil || refusal.Code != adminaccess.CodeTokenCriticalAction {
			t.Errorf("%s is not refused: %+v", name, refusal)
		}
	}
	// A plan step is admitted, whatever method it plans: a plan changes nothing.
	// An entry marked console only may not be planned.
	write := adminaccess.Action{Method: http.MethodPut, Pattern: "/api/v2/console/auth_users/{mode}"}
	adminaccess.RegisterPlannable(write)
	if refusal := adminaccess.AssistantGate([]adminaccess.Action{read, write}, true); refusal != nil {
		t.Errorf("a plan step of the assistant is refused: %+v", refusal)
	}
	consoleOnly := adminaccess.Action{Method: http.MethodPut, Pattern: "/api/v2/console/anything", ConsoleOnly: true}
	if refusal := adminaccess.AssistantGate([]adminaccess.Action{consoleOnly}, true); refusal == nil {
		t.Error("a plan step of an entry marked console only is admitted")
	}
	// The refusal of a change says what is true.
	if refusal := adminaccess.AssistantGate([]adminaccess.Action{write}, false); refusal == nil ||
		refusal.Message != "the console assistant prepares a plan; the person applies it" {
		t.Errorf("the refusal of a change: %+v", refusal)
	}
	// One entry that changes something refuses the whole group.
	group := []adminaccess.Action{read, {Method: http.MethodPost, Pattern: "/api/v2/console/x"}}
	if refusal := adminaccess.AssistantGate(group, false); refusal == nil {
		t.Error("a group with a write is admitted")
	}
}

// The gate itself admits only the steps of plan tools: the gate step of apply_plan
// (a POST of the MCP endpoint) names no declared entry, so a plan step with it is
// refused although it is a plan step.
func TestTheAssistantGateRefusesThePlanStepOfAVerbOnAPlan(t *testing.T) {
	declared := adminaccess.Action{Method: http.MethodPut, Pattern: "/api/v2/console/declared/{id}"}
	adminaccess.RegisterPlannable(declared)
	if refusal := adminaccess.AssistantGate([]adminaccess.Action{declared}, true); refusal != nil {
		t.Errorf("a step of a declared plan tool is refused: %+v", refusal)
	}
	for name, verb := range map[string]adminaccess.Action{
		"apply_plan": {Method: http.MethodPost, Pattern: "/mcp/console"},
		"a confirm":  {Method: http.MethodPost, Pattern: "/api/v2/console/plans/{id}/confirm"},
	} {
		refusal := adminaccess.AssistantGate([]adminaccess.Action{verb}, true)
		if refusal == nil || refusal.Code != adminaccess.CodeTokenCriticalAction {
			t.Errorf("the plan step of %s is admitted: %+v", name, refusal)
		}
	}
}
