package runtimecomposition

import (
	"bytes"
	"encoding/json"
	"errors"
	"sort"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/rustonly"
)

// What the Rust worker serves that no SDK toolkit declares (ADR-0032):
//
//   - "types": tools of an SDK type that the SDK does not have (P3: the 19
//     authoring tools of the `pptx` family beside the SDK's fill_template and
//     translate_presentation);
//   - "new_types": whole toolkit types the SDK does not have (P4: `docx` and
//     `xlsx`), each with its catalogue metadata, its settings form and the
//     argument schema of every tool;
//   - "overrides": the argument schema upstream gave a tool the SDK snapshot
//     still has under an older one (S10: the per-call repository arguments,
//     new list filters). The SDK's current schema replaces the pinned one;
//   - "settings_overrides": the settings form of a type the SDK snapshot still
//     has under an older one (S10-f: Bitbucket's project and repository are
//     optional). Each entry replaces the named setting properties and, when it
//     has a "required" list, the type's required list. An "added_properties"
//     object adds settings the snapshot does not have (the allowed-targets
//     list of ADR-0044 amendment 2); a name that the snapshot already has is
//     refused, so an addition never replaces a setting by accident.
//
// The SDK snapshots were generated from the SDK registry by a script that was
// deleted with the Python worker (#1312). They are no longer regenerated
// (D1 of epic #2254): a type the SDK added after the pin is authored HERE,
// owned by its Rust family, with a captured upstream fixture as its contract
// test (see docs/contributing/adding-types.md). It is a second pinned
// document, merged into the argument-schema snapshot AND the catalogue snapshot
// when they are loaded; the toolkit editor's tool list is the keys of a type's
// argument schemas, so a merged tool appears in the picker and the test pane,
// and a new type appears in the type chooser. A Python deployment serves none
// of it: a tool of "types" is marked unavailable, and a type of "new_types" is
// withheld whole (SupportsToolkitType).
//
// The document is checked against the Rust families, which own the schemas:
// agent-runtime's xlsx_tests.rs fails if this file differs from what they
// serve (it writes the file when ELITEA_WRITE_RUST_ONLY_TOOLS=1), and
// TestRustOnlyToolsDoNotShadowSDKTools fails if the SDK ever declares one of
// these names or types.
var pinnedRustOnlyToolkitToolsJSON = rustonly.JSON

const rustOnlyToolkitToolsVersion = "elitea.rust-only-toolkit-tools.v1"

type rustOnlyToolkitToolsDocument struct {
	SchemaVersion string                               `json:"schema_version"`
	Types         map[string]map[string]map[string]any `json:"types"`
	// Overrides replace the pinned argument schema of a tool the SDK still
	// has, for a schema upstream changed after the pin (S10, issue 2265).
	Overrides map[string]map[string]map[string]any `json:"overrides"`
	NewTypes  map[string]rustOnlyNewType           `json:"new_types"`
	// SettingsOverrides replace settings properties, and the required list,
	// of a type the catalogue snapshot already has.
	SettingsOverrides map[string]rustOnlySettingsOverride `json:"settings_overrides"`
}

// rustOnlySettingsOverride is the change one type's settings form takes.
type rustOnlySettingsOverride struct {
	Properties map[string]map[string]any `json:"properties"`
	// Added are settings the type does not have yet.
	Added map[string]map[string]any `json:"added_properties"`
	// Required, when present, is the whole new required list.
	Required *[]string `json:"required"`
}

// rustOnlyNewType is a toolkit type the SDK does not have: the same three
// things the SDK snapshots carry for one.
type rustOnlyNewType struct {
	Metadata map[string]any `json:"metadata"`
	Settings map[string]any `json:"settings"`
	// Properties is the SDK snapshot's per-field annotations for the type:
	// today only `configuration_types`, which marks a settings field as a
	// reference to a saved credential (`tavily_configuration` -> ["tavily"]).
	// Absent for a type with no credential field (docx, web).
	Properties  map[string]any            `json:"properties,omitempty"`
	ArgsSchemas map[string]map[string]any `json:"args_schemas"`
}

var errRustOnlyToolkitTools = errors.New("rust-only toolkit tools document is invalid")

func decodeRustOnlyToolkitTools(data []byte) (rustOnlyToolkitToolsDocument, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	decoder.UseNumber()
	var document rustOnlyToolkitToolsDocument
	if err := decoder.Decode(&document); err != nil ||
		document.SchemaVersion != rustOnlyToolkitToolsVersion {
		return document, errRustOnlyToolkitTools
	}
	return document, nil
}

// applyRustOnlyToolkitTools merges the document into the argument-schema
// entries: its tools into the SDK types they extend, and its new types as
// entries of their own, kept sorted by type.
func applyRustOnlyToolkitTools(
	entries []currentToolkitSchemaSnapshotJSONEntry,
	data []byte,
) ([]currentToolkitSchemaSnapshotJSONEntry, error) {
	document, err := decodeRustOnlyToolkitTools(data)
	if err != nil {
		return nil, err
	}
	for toolkitType, tools := range document.Types {
		applied := false
		for index := range entries {
			if entries[index].Type != toolkitType {
				continue
			}
			if entries[index].ArgsSchemas == nil {
				return nil, errRustOnlyToolkitTools
			}
			for name, schema := range tools {
				if _, shadows := entries[index].ArgsSchemas[name]; shadows || schema == nil {
					return nil, errRustOnlyToolkitTools
				}
				entries[index].ArgsSchemas[name] = schema
			}
			applied = true
		}
		if !applied {
			return nil, errRustOnlyToolkitTools
		}
	}
	for toolkitType, tools := range document.Overrides {
		applied := false
		for index := range entries {
			if entries[index].Type != toolkitType {
				continue
			}
			for name, schema := range tools {
				if _, exists := entries[index].ArgsSchemas[name]; !exists || schema == nil {
					return nil, errRustOnlyToolkitTools
				}
				entries[index].ArgsSchemas[name] = schema
			}
			applied = true
		}
		if !applied {
			return nil, errRustOnlyToolkitTools
		}
	}
	for toolkitType, entry := range document.NewTypes {
		if err := validateRustOnlyNewType(toolkitType, entry); err != nil {
			return nil, err
		}
		for index := range entries {
			if entries[index].Type == toolkitType {
				// The SDK declares it now: the SDK's names and schemas are the
				// contract, and this overlay must be reconciled with them.
				return nil, errRustOnlyToolkitTools
			}
		}
		zero := 0
		properties := entry.Properties
		if properties == nil {
			properties = map[string]any{}
		}
		entries = append(entries, currentToolkitSchemaSnapshotJSONEntry{
			Type:        toolkitType,
			Properties:  properties,
			ArgsSchemas: entry.ArgsSchemas,
			Naming:      &currentToolkitSchemaSnapshotName{MaxLength: &zero},
		})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Type < entries[j].Type })
	return entries, nil
}

// applyRustOnlyToolkitCatalogue adds the new types to the catalogue entries,
// kept sorted by type.
func applyRustOnlyToolkitCatalogue(
	entries []currentToolkitCatalogueSnapshotJSONEntry,
	data []byte,
) ([]currentToolkitCatalogueSnapshotJSONEntry, error) {
	document, err := decodeRustOnlyToolkitTools(data)
	if err != nil {
		return nil, err
	}
	for toolkitType, entry := range document.NewTypes {
		if err := validateRustOnlyNewType(toolkitType, entry); err != nil {
			return nil, err
		}
		for index := range entries {
			if entries[index].Type == toolkitType {
				return nil, errRustOnlyToolkitTools
			}
		}
		entries = append(entries, currentToolkitCatalogueSnapshotJSONEntry{
			Type:     toolkitType,
			Metadata: entry.Metadata,
			Settings: entry.Settings,
		})
	}
	for toolkitType, override := range document.SettingsOverrides {
		if err := applyRustOnlySettingsOverride(entries, toolkitType, override); err != nil {
			return nil, err
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Type < entries[j].Type })
	return entries, nil
}

// applyRustOnlySettingsOverride changes the settings form of a type the
// catalogue has. A property it replaces must exist, and a required name must
// be a property, so a stale override fails the load instead of passing.
func applyRustOnlySettingsOverride(
	entries []currentToolkitCatalogueSnapshotJSONEntry,
	toolkitType string,
	override rustOnlySettingsOverride,
) error {
	for index := range entries {
		if entries[index].Type != toolkitType {
			continue
		}
		settings := entries[index].Settings
		properties, ok := settings["properties"].(map[string]any)
		if !ok {
			return errRustOnlyToolkitTools
		}
		for name, schema := range override.Properties {
			if _, exists := properties[name]; !exists || schema == nil {
				return errRustOnlyToolkitTools
			}
			properties[name] = schema
		}
		for name, schema := range override.Added {
			if _, exists := properties[name]; exists || schema == nil {
				return errRustOnlyToolkitTools
			}
			properties[name] = schema
		}
		if override.Required != nil {
			required := make([]any, 0, len(*override.Required))
			for _, name := range *override.Required {
				if _, exists := properties[name]; !exists {
					return errRustOnlyToolkitTools
				}
				required = append(required, name)
			}
			settings["required"] = required
		}
		return nil
	}
	return errRustOnlyToolkitTools
}

func validateRustOnlyNewType(toolkitType string, entry rustOnlyNewType) error {
	if !validCurrentToolkitSchemaIdentifier(toolkitType) ||
		entry.Metadata == nil || entry.Settings == nil || len(entry.ArgsSchemas) == 0 {
		return errRustOnlyToolkitTools
	}
	for _, schema := range entry.ArgsSchemas {
		if schema == nil {
			return errRustOnlyToolkitTools
		}
	}
	return nil
}
