package agentexecution

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

type continuationActualFreezer struct {
	delegate CurrentApplicationVersionFreezer
	calls    []CurrentApplicationVersionFreezeRequest
}

func (f *continuationActualFreezer) FreezeCurrentApplicationVersion(ctx context.Context, req CurrentApplicationVersionFreezeRequest) (json.RawMessage, error) {
	f.calls = append(f.calls, req)
	return f.delegate.FreezeCurrentApplicationVersion(ctx, req)
}

func continuationSourceTools(t *testing.T) (CurrentApplicationTarget, json.RawMessage) {
	t.Helper()
	tool := map[string]any{
		"id": "00000000-0000-0000-0000-000000000044", "type": "application", "name": "nested-agent", "description": nil,
		"author_id": "00000000-0000-0000-0000-000000000011", "toolkit_name": "nested-agent", "agent_type": "agent", "created_at": "2026-08-07T10:00:00Z",
		"settings": map[string]any{"application_id": "00000000-0000-0000-0000-000000000003", "application_version_id": "00000000-0000-0000-0000-000000000004"},
		"meta":     map[string]any{}, "variables": []any{}, "is_pinned": false, "author": nil, "online": nil, "icon_meta": nil, "indexes_count": nil,
	}
	version := map[string]any{"id": "00000000-0000-0000-0000-000000000041", "application_id": "00000000-0000-0000-0000-000000000031", "agent_type": "agent", "instructions": "Original source instructions", "meta": map[string]any{}, "llm_settings": map[string]any{"model_name": "model"}, "skills": []any{},
		"tools": []any{tool, map[string]any{"id": "00000000-0000-0000-0000-000000000052", "type": "mcp", "name": "documentation", "settings": map[string]any{"url": "https://example.invalid/events", "selected_tools": []any{"read"}}}},
	}
	raw, err := json.Marshal(version)
	if err != nil {
		t.Fatal(err)
	}
	tool[currentNestedSkillRegistryField] = []any{map[string]any{"application_id": "00000000-0000-0000-0000-000000000003", "application_version_id": "00000000-0000-0000-0000-000000000004", "application_name": "nested-agent", "skills": []any{map[string]any{"skill_id": "00000000-0000-0000-0000-000000000007", "name": "Original skill", "icon_meta": nil}}}}
	runtime, err := json.Marshal(version)
	if err != nil {
		t.Fatal(err)
	}
	target := rootSourceTarget()
	target.SourceVersionDetails = raw
	target.VersionDetails = runtime
	handles, err := json.Marshal([]any{tool})
	if err != nil {
		t.Fatal(err)
	}
	return target, handles
}

func TestOriginalSourceContinueRunsActualFreezerWithOriginalRegistryAndFreshSettings(t *testing.T) {
	resolver, request := sourceContinueFixture()
	target, handles := continuationSourceTools(t)
	resolver.target = target
	owner := &originalSourceOwnerFixture{applicationTools: handles}
	settings := &currentAgentSettingsResolverStub{result: map[string]any{"url": "https://current.example.invalid/events", "selected_tools": []any{"read"}, "credential_reference": "current-authorized-reference"}}
	names := &currentAgentNameResolverStub{result: "documentation"}
	actual, err := NewCurrentApplicationToolSnapshotService(settings, names, currentAgentModelCatalogForTest(false), &currentAgentGuardrailStub{}, &currentProjectContextStub{}, objectids.ProjectIDFromTestNumber(1))
	if err != nil {
		t.Fatal(err)
	}
	freezer := &continuationActualFreezer{delegate: actual}
	service, admissions := sourceService(t, resolver, owner, freezer)
	if _, err := service.StartCurrentApplication(t.Context(), validCurrentApplicationStartRequest()); err != nil {
		t.Fatal(err)
	}
	original := owner.source
	// The companion owner returns only application handles from original input.
	// A later resolver edit and formerly redeemed toolkit settings cannot win.
	resolver.target.VersionDetails = bytes.Replace(target.VersionDetails, []byte(`"application_version_id":"00000000-0000-0000-0000-000000000004"`), []byte(`"application_version_id":"00000000-0000-0000-0000-000000000099"`), 1)
	resolver.target.SourceVersionDetails = bytes.Replace(target.SourceVersionDetails, []byte("Original source instructions"), []byte("Edited current source"), 1)
	settings.result = map[string]any{"url": "https://current.example.invalid/events", "selected_tools": []any{"read"}, "credential_reference": "new-current-authorized-reference"}
	if _, err := service.ContinueCurrentAgent(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	ref, application := submittedSource(t, admissions.requests[1].Input)
	version, err := decodeCurrentApplicationVersion(application["version_details"])
	if err != nil {
		t.Fatal(err)
	}
	tools := version["tools"].([]any)
	app := tools[0].(map[string]any)
	if ref != original.Reference || len(owner.captures) != 1 || app["settings"].(map[string]any)["application_version_id"] != objectids.ApplicationVersionIDFromTestNumber(4).String() || !bytes.Contains(application["version_details"], []byte("Original skill")) || bytes.Contains(application["version_details"], []byte("Edited current source")) {
		t.Fatal("continuation lost or retargeted its original admitted handles")
	}
	if len(settings.requests) != 2 || len(names.requests) != 2 || !bytes.Contains(application["version_details"], []byte("new-current-authorized-reference")) || bytes.Contains(original.PreRedemptionVersion, []byte("credential_reference")) || bytes.Contains(original.PreRedemptionVersion, []byte(currentNestedSkillRegistryField)) {
		t.Fatal("current credential freeze bypassed or raw source polluted")
	}
	if len(freezer.calls) != 2 || !bytes.Contains(freezer.calls[1].VersionDetails, []byte("Original skill")) || bytes.Contains(freezer.calls[1].VersionDetails, []byte("new-current-authorized-reference")) {
		t.Fatal("actual freezer did not receive original registry plus raw settings")
	}
}

// #3572: a desktop agent's cloud child conversation keeps Project Context out
// of its continuation's freeze, not only its start's.
func TestADelegatedChildsContinuationIsFrozenWithoutProjectContext(t *testing.T) {
	for _, child := range []bool{true, false} {
		resolver, request := sourceContinueFixture()
		target, handles := continuationSourceTools(t)
		target.DelegatedChild = child
		resolver.target = target
		owner := &originalSourceOwnerFixture{applicationTools: handles}
		settings := &currentAgentSettingsResolverStub{result: map[string]any{"url": "https://current.example.invalid/events", "selected_tools": []any{"read"}}}
		names := &currentAgentNameResolverStub{result: "documentation"}
		contexts := &currentProjectContextStub{source: CurrentAgentProjectContext{ID: objectids.ConfigurationIDFromTestNumber(9), Enabled: true, Content: "Project rules"}}
		actual, err := NewCurrentApplicationToolSnapshotService(settings, names, currentAgentModelCatalogForTest(false), &currentAgentGuardrailStub{}, contexts, objectids.ProjectIDFromTestNumber(1))
		if err != nil {
			t.Fatal(err)
		}
		freezer := &continuationActualFreezer{delegate: actual}
		service, admissions := sourceService(t, resolver, owner, freezer)
		if _, err := service.StartCurrentApplication(t.Context(), validCurrentApplicationStartRequest()); err != nil {
			t.Fatal(err)
		}
		if _, err := service.ContinueCurrentAgent(t.Context(), request); err != nil {
			t.Fatal(err)
		}
		if len(freezer.calls) != 2 || freezer.calls[0].Delegated != child || freezer.calls[1].Delegated != child {
			t.Fatalf("child=%v: freezes %+v", child, freezer.calls)
		}
		_, application := submittedSource(t, admissions.requests[1].Input)
		if got := bytes.Contains(application["version_details"], []byte("Project rules")); got == child {
			t.Fatalf("child=%v: continuation carries Project Context = %v", child, got)
		}
	}
}

func TestOriginalSourceContinuationRefusesDriftedOriginalHandlesBeforeFreezer(t *testing.T) {
	for _, name := range []string{"missing", "extra", "changed revision", "changed handle", "invalid registry", "duplicate"} {
		t.Run(name, func(t *testing.T) {
			resolver, request := sourceContinueFixture()
			target, handles := continuationSourceTools(t)
			resolver.target = target
			owner := &originalSourceOwnerFixture{}
			if _, err := owner.CaptureOriginalRootSource(t.Context(), RootSourceCaptureRequest{objectids.ProjectIDFromTestNumber(7), objectids.UserIDFromTestNumber(11), objectids.ApplicationIDFromTestNumber(31), objectids.ApplicationVersionIDFromTestNumber(41), target.SourceVersionDetails}); err != nil {
				t.Fatal(err)
			}
			var entries []map[string]any
			// Test edits only; production uses the number-preserving codec.
			if json.Unmarshal(handles, &entries) != nil {
				t.Fatal("fixture")
			}
			switch name {
			case "missing":
				entries = nil
			case "extra":
				other := map[string]any{}
				for k, v := range entries[0] {
					other[k] = v
				}
				other["id"] = 45
				entries = append(entries, other)
			case "changed revision":
				entries[0]["settings"].(map[string]any)["application_version_id"] = 99
			case "changed handle":
				entries[0]["name"] = "different"
				entries[0]["toolkit_name"] = "different"
			case "invalid registry":
				entries[0][currentNestedSkillRegistryField] = []any{map[string]any{"application_id": "00000000-0000-0000-0000-000000000003"}}
			case "duplicate":
				entries = append(entries, entries[0])
			}
			owner.applicationTools, _ = json.Marshal(entries)
			freezer := &sourceRecordingFreezer{}
			service, admissions := sourceService(t, resolver, owner, freezer)
			if _, err := service.ContinueCurrentAgent(t.Context(), request); !errors.Is(err, ErrUnsupportedCurrentAgentStart) || len(freezer.calls) != 0 || len(admissions.requests) != 0 {
				t.Fatalf("err=%v freeze=%d writes=%d", err, len(freezer.calls), len(admissions.requests))
			}
		})
	}
}
