package eliteacore

import (
	"context"
	"sync"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/configurations"
)

// fakeCredentialChecker answers per reference title and records each call.
type fakeCredentialChecker struct {
	mu       sync.Mutex
	verdicts map[string]configurations.ToolkitCredentialVerdict
	calls    []string
}

func (f *fakeCredentialChecker) CheckToolkitCredentialReference(_ context.Context, _ objectids.ProjectID, _ *objectids.UserID, credentialType string, reference map[string]any) configurations.ToolkitCredentialVerdict {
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
		{id: objectids.ToolkitIDFromTestNumber(7), toolType: "github", settings: map[string]any{"github_configuration": reference("bad"), "repository": "o/r"}},
		{id: objectids.ToolkitIDFromTestNumber(8), toolType: "jira", settings: map[string]any{"jira_configuration": reference("gone")}},
		{id: objectids.ToolkitIDFromTestNumber(9), toolType: "github", settings: map[string]any{"github_configuration": reference("fine")}},
		// Not checked: an MCP toolkit, a picker placeholder, no title.
		{id: objectids.ToolkitIDFromTestNumber(10), toolType: "mcp_github", settings: map[string]any{"github_configuration": reference("bad")}},
		{id: objectids.ToolkitIDFromTestNumber(11), toolType: "github", settings: map[string]any{"github_configuration": reference("Manual_Title")}},
		{id: objectids.ToolkitIDFromTestNumber(12), toolType: "github", meta: map[string]any{"mcp": true}, settings: map[string]any{"github_configuration": reference("bad")}},
		{id: objectids.ToolkitIDFromTestNumber(13), toolType: "github", settings: map[string]any{"github_configuration": map[string]any{"private": true}}},
	}

	got := toolkitCredentialErrors(context.Background(), checker, objectids.ProjectIDFromTestNumber(16), nil, toolkits)

	if len(got) != 2 {
		t.Fatalf("toolkit_errors = %v, want two entries (tools 7 and 8)", got)
	}
	failed := got[0]
	if failed["type"] != "connection_error" || failed["reason"] != "auth_failed" {
		t.Fatalf("entry for tool 7 = %v, want a connection_error with reason auth_failed", failed)
	}
	if loc, _ := failed["loc"].([]any); len(loc) != 3 || loc[0] != "tools" || loc[1] != objectids.ToolkitIDFromTestNumber(7).String() || loc[2] != "__root__" {
		t.Fatalf("loc = %v, want [tools <toolkit 7> __root__] (the card keys on loc[1])", failed["loc"])
	}
	if failed["msg"] != "Authentication failed. The provider rejected this credential." {
		t.Fatalf("msg = %v", failed["msg"])
	}
	if unresolved := got[1]; unresolved["type"] != "value_error" || unresolved["loc"].([]any)[1] != objectids.ToolkitIDFromTestNumber(8).String() {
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
		toolkits = append(toolkits, versionToolkit{id: objectids.ToolkitIDFromTestNumber(uint64(id)), toolType: "github", settings: map[string]any{"github_configuration": reference("c")}})
	}

	if got := toolkitCredentialErrors(context.Background(), checker, objectids.ProjectIDFromTestNumber(16), nil, toolkits); len(got) != 0 {
		t.Fatalf("toolkit_errors = %v, want none", got)
	}
	if len(checker.calls) != maxValidatedToolkitReferences {
		t.Fatalf("checked %d references, want the cap %d", len(checker.calls), maxValidatedToolkitReferences)
	}
}

func TestToolkitCredentialErrorsWithoutACheckerIsEmptyNotNil(t *testing.T) {
	got := toolkitCredentialErrors(context.Background(), nil, objectids.ProjectIDFromTestNumber(16), nil, []versionToolkit{
		{id: objectids.ToolkitIDFromTestNumber(1), toolType: "github", settings: map[string]any{"github_configuration": reference("bad")}},
	})
	if got == nil || len(got) != 0 {
		t.Fatalf("toolkit_errors = %#v, want an empty array (it is required on the wire)", got)
	}
}
