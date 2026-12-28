package repos

import (
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
)

// Every scope's suspension cancel records SuspensionCancelReason (ADR-0058
// E6.9); the retirement's agent-scope cancel records none. The reason is a
// fixed literal, so the scope's arguments keep their positions.
func TestSuspensionCancelSQLRecordsTheSuspensionReason(t *testing.T) {
	targets := []safety.Target{
		{Scope: safety.ScopePlatform},
		{Scope: safety.ScopeProject, ProjectID: objectids.ProjectIDFromTestNumber(1)},
		{Scope: safety.ScopeAgent, ProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationID: objectids.ApplicationIDFromTestNumber(2)},
		{Scope: safety.ScopeToolkitType, ToolkitType: "github"},
	}
	for _, target := range targets {
		statement, args, ok := suspensionCancelSQL(target, cancelForSuspension)
		if !ok || !strings.Contains(statement, `cancel_reason = 'execution_suspended'`) {
			t.Fatalf("%s: %s", target.Scope, statement)
		}
		untyped, untypedArgs, ok := suspensionCancelSQL(target, cancelUntyped)
		if !ok || strings.Contains(untyped, "cancel_reason") || len(untypedArgs) != len(args) {
			t.Fatalf("%s untyped: %s", target.Scope, untyped)
		}
	}
}

// The suspended frame names no scope: the same text and code whatever
// suspension stopped the run.
func TestTheSuspendedRunTextNamesNoScope(t *testing.T) {
	for _, word := range []string{"project", "platform", "toolkit", "agent", "breaker", "certification"} {
		if strings.Contains(strings.ToLower(suspendedRunMessage), word) {
			t.Fatalf("the message names %q: %s", word, suspendedRunMessage)
		}
	}
}
