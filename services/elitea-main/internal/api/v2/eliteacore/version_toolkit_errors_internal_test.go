package eliteacore

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"sync"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/configurations"
)

// fakeCredentialChecker answers per reference title and records each call.
type fakeCredentialChecker struct {
	mu       sync.Mutex
	verdicts map[string]configurations.ToolkitCredentialVerdict
	calls    []string
}

func (f *fakeCredentialChecker) CheckToolkitCredentialReference(_ context.Context, _ objectids.ProjectID, _ *int32, credentialType string, reference map[string]any) configurations.ToolkitCredentialVerdict {
	title, _ := reference["elitea_title"].(string)
	f.mu.Lock()
	f.calls = append(f.calls, credentialType+":"+title)
	f.mu.Unlock()
	return f.verdicts[title]
}

func reference(title string) map[string]any {
	return map[string]any{"elitea_title": title, "private": false}
}

func TestToolkitCredentialErrorsReportsEachFailingToolkitInTheFirstPlatformShape(t *testing.T) {
	checker := &fakeCredentialChecker{verdicts: map[string]configurations.ToolkitCredentialVerdict{
		"bad":  {Failed: true, Reason: "auth_failed", Message: "Authentication failed. The provider rejected this credential."},
		"gone": {Unresolved: true, Message: "This credential could not be resolved."},
	}}
	toolkits := []versionToolkit{
		{id: 7, toolType: "github", settings: map[string]any{"github_configuration": reference("bad"), "repository": "o/r"}},
		{id: 8, toolType: "jira", settings: map[string]any{"jira_configuration": reference("gone")}},
		{id: 9, toolType: "github", settings: map[string]any{"github_configuration": reference("fine")}},
		// Not checked: an MCP toolkit, a picker placeholder, no title.
		{id: 10, toolType: "mcp_github", settings: map[string]any{"github_configuration": reference("bad")}},
		{id: 11, toolType: "github", settings: map[string]any{"github_configuration": reference("Manual_Title")}},
		{id: 12, toolType: "github", meta: map[string]any{"mcp": true}, settings: map[string]any{"github_configuration": reference("bad")}},
		{id: 13, toolType: "github", settings: map[string]any{"github_configuration": map[string]any{"private": true}}},
	}

	got := toolkitCredentialErrors(context.Background(), checker, 16, nil, toolkits)

	if len(got) != 2 {
		t.Fatalf("toolkit_errors = %v, want two entries (tools 7 and 8)", got)
	}
	failed := got[0]
	if failed["type"] != "connection_error" || failed["reason"] != "auth_failed" {
		t.Fatalf("entry for tool 7 = %v, want a connection_error with reason auth_failed", failed)
	}
	if loc, _ := failed["loc"].([]any); len(loc) != 3 || loc[0] != "tools" || loc[1] != 7 || loc[2] != "__root__" {
		t.Fatalf("loc = %v, want [tools 7 __root__] (the card keys on loc[1])", failed["loc"])
	}
	if failed["msg"] != "Authentication failed. The provider rejected this credential." {
		t.Fatalf("msg = %v", failed["msg"])
	}
	if unresolved := got[1]; unresolved["type"] != "value_error" || unresolved["loc"].([]any)[1] != 8 {
		t.Fatalf("entry for tool 8 = %v, want a value_error on tool 8", unresolved)
	}
	if len(checker.calls) != 3 {
		t.Fatalf("checked %v, want exactly the three real references", checker.calls)
	}
}

func TestToolkitCredentialErrorsIsBounded(t *testing.T) {
	checker := &fakeCredentialChecker{verdicts: map[string]configurations.ToolkitCredentialVerdict{}}
	toolkits := make([]versionToolkit, 0, maxValidatedToolkitReferences+5)
	for id := 1; id <= maxValidatedToolkitReferences+5; id++ {
		toolkits = append(toolkits, versionToolkit{id: id, toolType: "github", settings: map[string]any{"github_configuration": reference("c")}})
	}

	if got := toolkitCredentialErrors(context.Background(), checker, 16, nil, toolkits); len(got) != 0 {
		t.Fatalf("toolkit_errors = %v, want none", got)
	}
	if len(checker.calls) != maxValidatedToolkitReferences {
		t.Fatalf("checked %d references, want the cap %d", len(checker.calls), maxValidatedToolkitReferences)
	}
}

func TestToolkitCredentialErrorsWithoutACheckerIsEmptyNotNil(t *testing.T) {
	got := toolkitCredentialErrors(context.Background(), nil, 16, nil, []versionToolkit{
		{id: 1, toolType: "github", settings: map[string]any{"github_configuration": reference("bad")}},
	})
	if got == nil || len(got) != 0 {
		t.Fatalf("toolkit_errors = %#v, want an empty array (it is required on the wire)", got)
	}
}
