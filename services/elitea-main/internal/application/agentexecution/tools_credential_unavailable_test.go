package agentexecution

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
)

func credentialViolations(codes ...configurationapp.CurrentToolkitSettingsViolationCode) error {
	violations := make([]configurationapp.CurrentToolkitSettingsViolation, 0, len(codes))
	for _, code := range codes {
		violations = append(violations, configurationapp.CurrentToolkitSettingsViolation{Field: "github_configuration", Code: code})
	}
	return &configurationapp.CurrentToolkitSettingsValidationError{Violations: violations}
}

func freezeWithSettingsError(t *testing.T, ctx context.Context, settingsErr error, names *currentAgentNameResolverStub) (map[string]any, error) {
	t.Helper()
	service, err := NewCurrentApplicationToolSnapshotService(
		&currentAgentSettingsResolverStub{err: settingsErr},
		names,
		currentAgentModelCatalogForTest(false),
		&currentAgentGuardrailStub{}, &currentProjectContextStub{},
		objectids.ProjectIDFromTestNumber(1),
	)
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.FreezeCurrentApplicationVersion(
		ctx,
		CurrentApplicationVersionFreezeRequest{
			ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(11),
			VersionDetails: json.RawMessage(`{
  "llm_settings":{"model_name":"model"},
  "tools":[{
    "id":"00000000-0000-0000-0000-000000000019",
    "type":"github",
    "name":"broken github",
    "settings":{"github_configuration":{"elitea_title":"gone","private":true},"selected_tools":["list_files"]}
  }]
}`),
		},
	)
	if err != nil {
		return nil, err
	}
	version, err := decodeCurrentApplicationVersion(result)
	if err != nil {
		t.Fatal(err)
	}
	return version, nil
}

// #4028: a deleted (or unshared) credential used to refuse every turn with
// the generic "requires the current execution path". The toolkit is now
// left out of the snapshot, marked, and named; the turn runs.
func TestCurrentApplicationToolSnapshotLeavesOutToolkitWithUnavailableCredential(t *testing.T) {
	for name, settingsErr := range map[string]error{
		"deleted":    credentialViolations(configurationapp.CurrentToolkitConfigurationNotFoundCode),
		"not shared": credentialViolations(configurationapp.CurrentToolkitConfigurationForbiddenCode),
		"both": credentialViolations(
			configurationapp.CurrentToolkitConfigurationNotFoundCode,
			configurationapp.CurrentToolkitConfigurationForbiddenCode,
		),
	} {
		t.Run(name, func(t *testing.T) {
			names := &currentAgentNameResolverStub{result: "broken_github"}
			version, err := freezeWithSettingsError(t, context.Background(), settingsErr, names)
			if err != nil {
				t.Fatalf("the turn was refused: %v", err)
			}
			tools, ok := version["tools"].([]any)
			if !ok || len(tools) != 1 {
				t.Fatalf("tools=%#v", version["tools"])
			}
			entry := tools[0].(map[string]any)
			settings, _ := entry["settings"].(map[string]any)
			if entry[FrozenToolkitUnavailableReasonKey] != FrozenToolkitCredentialUnavailable ||
				entry["toolkit_name"] != "broken_github" || entry["type"] != "github" ||
				entry["name"] != "broken github" || settings == nil || len(settings) != 0 {
				t.Fatalf("entry=%#v", entry)
			}
			if id, _ := entry["id"].(string); id != objectids.ToolkitIDFromTestNumber(19).String() {
				t.Fatalf("id=%#v", entry["id"])
			}
			if len(names.requests) != 1 || names.requests[0].ToolkitType != "github" {
				t.Fatalf("names=%+v", names.requests)
			}
		})
	}
}

func TestCurrentApplicationToolSnapshotNamesLeftOutToolkitWhenNameResolutionFails(t *testing.T) {
	names := &currentAgentNameResolverStub{err: errors.New("unreadable")}
	version, err := freezeWithSettingsError(t, context.Background(),
		credentialViolations(configurationapp.CurrentToolkitConfigurationNotFoundCode), names)
	if err != nil {
		t.Fatal(err)
	}
	entry := version["tools"].([]any)[0].(map[string]any)
	if entry["toolkit_name"] != "broken github" {
		t.Fatalf("entry=%#v", entry)
	}
}

// Every other settings violation still refuses, and so does a governed run
// (its credential admission names its own refusals).
func TestCurrentApplicationToolSnapshotStillRefusesOtherToolkitSettingsFailures(t *testing.T) {
	for name, tc := range map[string]struct {
		ctx context.Context
		err error
	}{
		"mixed with a malformed reference": {context.Background(), credentialViolations(
			configurationapp.CurrentToolkitConfigurationNotFoundCode,
			configurationapp.CurrentToolkitConfigurationReferenceInvalidCode,
		)},
		"recursion":    {context.Background(), credentialViolations(configurationapp.CurrentToolkitConfigurationRecursionCode)},
		"no violation": {context.Background(), credentialViolations()},
		"governed run": {configurationapp.WithGovernedRun(context.Background()),
			credentialViolations(configurationapp.CurrentToolkitConfigurationNotFoundCode)},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := freezeWithSettingsError(t, tc.ctx, tc.err, &currentAgentNameResolverStub{})
			if !errors.Is(err, ErrUnsupportedCurrentAgentStart) {
				t.Fatalf("error=%v", err)
			}
		})
	}
}

func TestCurrentApplicationToolSnapshotNamesAnUnnamedLeftOutToolkitByTypeAndID(t *testing.T) {
	service, err := NewCurrentApplicationToolSnapshotService(
		&currentAgentSettingsResolverStub{err: credentialViolations(configurationapp.CurrentToolkitConfigurationNotFoundCode)},
		&currentAgentNameResolverStub{},
		currentAgentModelCatalogForTest(false),
		&currentAgentGuardrailStub{}, &currentProjectContextStub{},
		objectids.ProjectIDFromTestNumber(1),
	)
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.FreezeCurrentApplicationVersion(context.Background(), CurrentApplicationVersionFreezeRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(11),
		VersionDetails: json.RawMessage(`{"llm_settings":{"model_name":"model"},"tools":[
  {"id":"00000000-0000-0000-0000-000000000019","type":"github","settings":{"github_configuration":{"elitea_title":"a","private":true}}},
  {"id":"00000000-0000-0000-0000-000000000020","type":"github","settings":{"github_configuration":{"elitea_title":"b","private":true}}}]}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	version, err := decodeCurrentApplicationVersion(result)
	if err != nil {
		t.Fatal(err)
	}
	tools := version["tools"].([]any)
	if len(tools) != 2 || tools[0].(map[string]any)["toolkit_name"] != "github_"+objectids.ToolkitIDFromTestNumber(19).String() || tools[1].(map[string]any)["toolkit_name"] != "github_"+objectids.ToolkitIDFromTestNumber(20).String() {
		t.Fatalf("tools=%#v", tools)
	}
}
