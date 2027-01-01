package runtimecomposition

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolkitaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/rustonly"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/sdkfixture"
)

// The contract tests of the native authoring path (D1 of epic #2254, #2255;
// docs/contributing/adding-types.md). A toolkit type the SDK gained after the
// snapshot pin lives in rustonly's new_types, owned by its Rust family. Its
// fixture under testdata/sdk-fixtures is the SDK's own schema, captured once.

type nativeToolkitEntry struct {
	Settings    map[string]any            `json:"settings"`
	Properties  map[string]any            `json:"properties"`
	ArgsSchemas map[string]map[string]any `json:"args_schemas"`
}

func rustOnlyNewTypes(t *testing.T) map[string]nativeToolkitEntry {
	t.Helper()
	var document struct {
		NewTypes map[string]nativeToolkitEntry `json:"new_types"`
	}
	if err := json.Unmarshal(rustonly.JSON, &document); err != nil {
		t.Fatal(err)
	}
	return document.NewTypes
}

func sdkFixtureFiles(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("testdata", "sdk-fixtures", "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no SDK fixtures found: %v", err)
	}
	return files
}

// A native toolkit type serves exactly what the SDK declares for it: same
// tool names, same argument schemas, same settings fields. The additions of
// this platform are named below.
func TestNativeToolkitTypesMatchTheirCapturedUpstreamFixtures(t *testing.T) {
	served := rustOnlyNewTypes(t)
	for _, file := range sdkFixtureFiles(t) {
		fixture, err := sdkfixture.Load(file)
		if err != nil {
			t.Errorf("%s: %v", file, err)
			continue
		}
		if filepath.Base(file) != fixture.Type+".json" {
			t.Errorf("%s holds the fixture of %q", file, fixture.Type)
		}
		if fixture.Kind != sdkfixture.KindToolkit {
			continue
		}
		entry, ok := served[fixture.Type]
		if !ok {
			t.Errorf("fixture %s has no new_types entry in rust_only_toolkit_tools.json", file)
			continue
		}
		withoutPlatformAccess(t, fixture.Type, entry.Settings)
		withoutPlatformArguments(t, fixture.Type, entry.ArgsSchemas)
		withoutPlatformTargets(t, fixture, entry.ArgsSchemas)
		if diffs := fixture.DiffToolkit(entry.Settings, entry.ArgsSchemas); len(diffs) != 0 {
			t.Errorf("%s drifted from %s@%s:\n%s", fixture.Type, fixture.Upstream.Repo,
				fixture.Upstream.Commit[:8], strings.Join(diffs, "\n"))
		}
	}
}

// withoutPlatformAccess removes the one settings field that is this platform's
// and not the SDK's: the access setting of the types in toolkit-access-v1.json.
// A type of that contract must serve it.
func withoutPlatformAccess(t *testing.T, toolkitType string, settings map[string]any) {
	t.Helper()
	if toolkitaccess.Valid(toolkitType, map[string]any{"access": "not a choice"}) {
		return // The type has no access setting: any value passes.
	}
	properties, _ := settings["properties"].(map[string]any)
	if _, served := properties["access"]; !served {
		t.Errorf("%s has access rules and does not serve the access setting", toolkitType)
	}
	delete(properties, "access")
}

// platformArguments are the required arguments that this platform adds to the
// SDK's tools, by toolkit type and tool. A person approves these calls, and
// the question shows the arguments: an id says nothing, so the call also names
// the mail and the people. The worker compares the names with the real mail
// before it changes anything.
var platformArguments = map[string]map[string][]string{
	"outlook": {
		"reply_to_message": {"subject", "to"},
		"move_message":     {"subject"},
		"delete_message":   {"subject"},
	},
}

// withoutPlatformArguments removes the platformArguments of a type. Each of
// them must be served and required.
func withoutPlatformArguments(t *testing.T, toolkitType string, schemas map[string]map[string]any) {
	t.Helper()
	for tool, names := range platformArguments[toolkitType] {
		properties, _ := schemas[tool]["properties"].(map[string]any)
		required, _ := schemas[tool]["required"].([]any)
		for _, name := range names {
			at := slices.Index(required, any(name))
			if _, served := properties[name]; !served || at < 0 {
				t.Errorf("%s.%s does not require the platform argument %s", toolkitType, tool, name)
				continue
			}
			delete(properties, name)
			required = slices.Delete(required, at, at+1)
		}
		if schemas[tool] != nil {
			schemas[tool]["required"] = required
		}
	}
}

// platformTargets are the arguments that name the target of a Teams send to the
// person who approves it, by tool. true: an optional argument that this platform
// adds. false: an SDK argument whose description this platform writes, because
// it now also names a chat given by its ID, or takes only emails.
var platformTargets = map[string]map[string]map[string]bool{
	"teams": {
		"send_chat_message":    {"chat": false, "topic": false, "recipients": false, "mentions": false},
		"send_channel_message": {"team_name": true, "channel_name": true, "mentions": false},
	},
}

// withoutPlatformTargets removes the added platformTargets of a type and gives
// the others the description of the SDK. Each of them must be served.
func withoutPlatformTargets(t *testing.T, fixture sdkfixture.Fixture, schemas map[string]map[string]any) {
	t.Helper()
	for tool, names := range platformTargets[fixture.Type] {
		properties, _ := schemas[tool]["properties"].(map[string]any)
		upstream, _ := fixture.Tools[tool]["properties"].(map[string]any)
		for name, added := range names {
			served, ok := properties[name].(map[string]any)
			if !ok {
				t.Errorf("%s.%s does not serve the argument %s", fixture.Type, tool, name)
				continue
			}
			if added {
				delete(properties, name)
				continue
			}
			original, _ := upstream[name].(map[string]any)
			served["description"] = original["description"]
		}
	}
}

// The first worked example: the tavily toolkit type is in the served catalogue
// and its credential field resolves to a credentials-section reference
// although the SDK configuration catalogue has no tavily entry.
func TestTavilyToolkitTypeIsCataloguedThroughTheNativePath(t *testing.T) {
	catalogue, err := LoadPinnedCurrentToolkitCatalogueSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := catalogue.entries["tavily"]; !ok {
		t.Fatal("the tavily toolkit type is not in the served catalogue")
	}
	snapshot, err := LoadPinnedCurrentToolkitSchemaSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	configurations, err := LoadPinnedCurrentSDKConfigurationCatalog()
	if err != nil {
		t.Fatal(err)
	}
	if _, inSDKCatalogue := configurations.Binding("tavily"); inSDKCatalogue {
		t.Fatal("tavily is in the SDK configuration catalogue: the fallback is not exercised")
	}
	definitions, err := NewCurrentToolkitSettingsDefinitionCatalog(snapshot, configurations)
	if err != nil {
		t.Fatal(err)
	}
	defs, properties, found, err := definitions.ToolkitSettingsDefinitions("tavily")
	if err != nil || !found {
		t.Fatalf("tavily settings definitions: found=%v err=%v", found, err)
	}
	reference, _ := properties["tavily_configuration"].(map[string]any)
	if reference["$ref"] != "#/$defs/tavily" {
		t.Errorf("tavily_configuration = %v", reference)
	}
	definition, _ := defs["tavily"].(map[string]any)
	metadata, _ := definition["metadata"].(map[string]any)
	if metadata["section"] != "credentials" || metadata["type"] != "tavily" {
		t.Errorf("tavily definition = %v", definition)
	}
}

// A native type's credential annotations are checked when the catalogue is
// tested, not when a user opens the editor: every annotated field is a settings
// field, and every credential type it accepts is known to a catalogue.
func TestNativeToolkitTypeCredentialAnnotationsAreResolvable(t *testing.T) {
	for toolkitType, entry := range rustOnlyNewTypes(t) {
		settingsProperties, _ := entry.Settings["properties"].(map[string]any)
		for field, rawAnnotation := range entry.Properties {
			if _, ok := settingsProperties[field]; !ok {
				t.Errorf("%s: annotated field %q is not a settings field", toolkitType, field)
			}
			annotation, _ := rawAnnotation.(map[string]any)
			accepted, _ := annotation[configurationTypesAnnotation].([]any)
			if len(accepted) == 0 {
				t.Errorf("%s.%s: no configuration_types", toolkitType, field)
			}
			for _, name := range accepted {
				configurationType, _ := name.(string)
				if _, ok := nativeConfigurationSection(configurationType); !ok {
					t.Errorf("%s.%s: credential type %q is in no catalogue", toolkitType, field, configurationType)
				}
			}
		}
	}
}

// A type resolved through the native fallback must exist in the available
// catalogue; an invented one stays a hard error.
func TestNativeConfigurationSectionFallbackKnowsOnlyRealTypes(t *testing.T) {
	if section, ok := nativeConfigurationSection("tavily"); !ok || section != "credentials" {
		t.Errorf("tavily = %q, %v", section, ok)
	}
	if _, ok := nativeConfigurationSection("no_such_credential_type"); ok {
		t.Error("an unknown credential type resolved")
	}
}

// One type, one definition: a natively defined credential type must not also
// be in the SDK configuration catalogue (the available snapshot is checked by
// the loader itself).
func TestNativeConfigurationTypesAreNotInTheSDKCatalogue(t *testing.T) {
	configurations, err := LoadPinnedCurrentSDKConfigurationCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, native := range configurationapp.NativeConfigurationTypes() {
		if _, shadows := configurations.Binding(native.Type); shadows {
			t.Errorf("credential type %q is defined natively and in the SDK catalogue", native.Type)
		}
	}
}

func TestSDKFixtureDirectoryHoldsOnlyJSONFixtures(t *testing.T) {
	entries, err := os.ReadDir(filepath.Join("testdata", "sdk-fixtures"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			t.Errorf("%s is not a fixture", entry.Name())
		}
	}
}
