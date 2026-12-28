package adminaccess_test

import (
	"net/http"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

// The gate of the admin assistant's turn (ADR-0064 section 4): it reads. Every
// entry that changes something is refused whatever the person holds, and so is
// every entry marked console only and every plan step.
func TestTheAssistantGateAdmitsAReadAndRefusesEverythingElse(t *testing.T) {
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
	// A plan step is refused too: the assistant has no plan.
	if refusal := adminaccess.AssistantGate([]adminaccess.Action{read}, true); refusal == nil {
		t.Error("a plan step of the assistant is admitted")
	}
	// One entry that changes something refuses the whole group.
	group := []adminaccess.Action{read, {Method: http.MethodPost, Pattern: "/api/v2/console/x"}}
	if refusal := adminaccess.AssistantGate(group, false); refusal == nil {
		t.Error("a group with a write is admitted")
	}
}
