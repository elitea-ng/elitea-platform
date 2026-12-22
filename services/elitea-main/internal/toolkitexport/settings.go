// Package toolkitexport is the one rule for toolkit settings outside the
// toolkit's own form: an export file, a fork document, a published agent's
// detail, a version read.
//
// The rule is an allow rule. A value goes out in clear only when the type's
// settings schema declares the field, the schema does not mark it secret, its
// name does not name a secret, and the value holds nothing that looks like a
// credential. Everything else that can hold a secret is replaced by Withheld,
// so the reader of the file sees which field is missing and the import names
// it. A type with no known schema declares nothing, so nothing typed in it
// goes out.
//
// A `{{secret.NAME}}` reference is kept: it names a vault entry and holds no
// value.
package toolkitexport

import (
	"context"
	"encoding/json"
	"strings"

	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialshape"
)

// Withheld stands in an export for a value that was left out. It has the
// shape of a secret reference on purpose: an importer that does not know this
// package drops it from a secret field, as it drops every reference.
const Withheld = "{{secret.withheld_on_export}}"

// maxDepth bounds the walk; what is nested deeper is withheld unread.
const maxDepth = 32

// platformSettings are the keys the platform itself writes into the settings
// of any type, which a type schema may not declare. They hold tool names,
// field names, cached tool schemas and row ids. Their keys are not judged (a
// tool argument may be called `token`), their values are.
var platformSettings = map[string]bool{
	"selected_tools": true, "available_tools": true, "excluded_tools": true, "pinned_tools": true,
	"available_mcp_tools": true, "available_mcp_tool_schemas": true, "evidence_fields": true,
	"application_id": true, "application_version_id": true, "version_id": true,
	"import_uuid": true, "import_version_uuid": true,
}

// configurationReferenceSettings are the keys of an object that names a saved
// configuration. Any other key of such an object is configuration data.
var configurationReferenceSettings = map[string]bool{
	"elitea_title": true, "private": true, "configuration_uuid": true,
	"configuration_project_id": true, "configuration_type": true,
	configurationapp.CurrentFrozenConfigurationMarker: true,
}

// accountSettings identify the account a credential belongs to. The person
// enters them with the credential.
var accountSettings = map[string]bool{"client_id": true, "app_id": true, "api_key_type": true}

// Exporter answers a toolkit's settings as they may leave the project
// (Settings), judged against the schema of the toolkit's type. When the
// schemas cannot be read it answers an error, and settings in which every
// typed value is withheld.
type Exporter func(ctx context.Context, toolkitType string, settings map[string]any) (map[string]any, error)

// Settings returns a copy of a toolkit's settings that is safe to send out of
// the project. properties is the `properties` object of the type's settings
// schema, nil for a type nothing describes. The caller's map is never written
// to.
func Settings(settings, properties map[string]any) map[string]any {
	return object(settings, properties, 0)
}

// Values returns a copy of a JSON value that has no schema and is mostly
// platform bookkeeping (a toolkit's meta): a value under a secret name and a
// value that looks like a credential are withheld, the rest is kept.
func Values(value any) any { return scan(value, "", true, 0) }

// Variables returns a copy of a toolkit's environment variables: the names
// are kept, every typed value is withheld.
func Variables(value any) any {
	switch typed := value.(type) {
	case []any:
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = Variables(item)
		}
		return out
	case map[string]any:
		out := object(typed, nil, 0)
		if _, pair := typed["value"]; !pair {
			return out
		}
		for _, key := range nameKeys {
			if name, ok := typed[key].(string); ok && !holdsCredential(name) {
				out[key] = name
			}
		}
		return out
	default:
		return field("", value, nil, 0)
	}
}

// nameKeys name the value of a `{"name": ..., "value": ...}` pair.
var nameKeys = []string{"name", "key"}

// DropWithheld returns a copy of a JSON value without the values an export
// withheld, and records the path of each in dropped. A withheld list entry is
// left out, and the list is named once.
func DropWithheld(value any, path string, dropped map[string]bool) any {
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, nested := range typed {
			child := key
			if path != "" {
				child = path + "." + key
			}
			if IsWithheld(nested) {
				dropped[child] = true
				continue
			}
			out[key] = DropWithheld(nested, child, dropped)
		}
		return out
	case []any:
		out := make([]any, 0, len(typed))
		for _, item := range typed {
			if IsWithheld(item) {
				dropped[path] = true
				continue
			}
			out = append(out, DropWithheld(item, path, dropped))
		}
		return out
	default:
		return value
	}
}

// IsWithheld reports whether a string setting holds the Withheld mark, alone
// or inside a template such as `Bearer {{secret.withheld_on_export}}`.
func IsWithheld(value any) bool {
	text, ok := value.(string)
	return ok && strings.Contains(text, Withheld)
}

func object(settings, properties map[string]any, depth int) map[string]any {
	out := make(map[string]any, len(settings))
	for key, value := range settings {
		if key == configurationapp.RetiredPgvectorToolkitSetting || holdsCredential(key) {
			continue
		}
		schema, _ := properties[key].(map[string]any)
		if key == "value" && namesSecret(settings) {
			schema = nil
		}
		out[key] = field(key, value, schema, depth+1)
	}
	return out
}

// namesSecret reports a `{"name": ..., "value": ...}` pair whose name names a
// secret.
func namesSecret(pair map[string]any) bool {
	for _, key := range nameKeys {
		if name, ok := pair[key].(string); ok && isSecretName(name) {
			return true
		}
	}
	return false
}

// field judges one value. schema is nil for a field nothing declares.
func field(key string, value any, schema map[string]any, depth int) any {
	if holdsNothing(value) {
		return value
	}
	if depth > maxDepth {
		return Withheld
	}
	if text, ok := value.(string); ok && credentialshape.IsSecretReference(text) {
		return value
	}
	if nested, ok := value.(map[string]any); ok && namesConfiguration(key, nested) {
		return configurationReference(nested, depth)
	}
	if accountSettings[key] || isSecretName(key) || declaresSecret(schema) {
		return Withheld
	}
	if platformSettings[key] {
		return scan(value, "", false, depth)
	}
	if isHeaderSetting(key) {
		// A header value is typed by hand and has no schema; its name stays.
		return Variables(value)
	}
	switch typed := value.(type) {
	case map[string]any:
		return object(typed, schemaProperties(schema), depth)
	case []any:
		items := schemaItems(schema)
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = field("", item, items, depth+1)
		}
		return out
	case string:
		if schema == nil || holdsCredential(typed) {
			return Withheld
		}
		return typed
	case float64, json.Number, int, int64:
		if schema == nil {
			return Withheld
		}
		return typed
	default:
		return Withheld
	}
}

// scan keeps a value and withholds what looks like a credential in it.
// judgeNames also withholds what stands under a secret name.
func scan(value any, key string, judgeNames bool, depth int) any {
	if holdsNothing(value) {
		return value
	}
	if depth > maxDepth {
		return Withheld
	}
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for name, nested := range typed {
			if holdsCredential(name) {
				continue
			}
			out[name] = scan(nested, name, judgeNames, depth+1)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = scan(item, key, judgeNames, depth+1)
		}
		return out
	case string:
		if credentialshape.IsSecretReference(typed) {
			return typed
		}
		if judgeNames && isSecretName(key) || holdsCredential(typed) {
			return Withheld
		}
		return typed
	default:
		if judgeNames && isSecretName(key) {
			return Withheld
		}
		return typed
	}
}

func isHeaderSetting(key string) bool {
	lower := strings.ToLower(key)
	return lower == "headers" || strings.HasSuffix(lower, "_headers")
}

func configurationReference(reference map[string]any, depth int) map[string]any {
	out := make(map[string]any, len(reference))
	for key, value := range reference {
		if configurationReferenceSettings[key] {
			out[key] = scan(value, "", false, depth+1)
			continue
		}
		if holdsCredential(key) {
			continue
		}
		out[key] = field(key, value, nil, depth+1)
	}
	return out
}

func namesConfiguration(key string, value map[string]any) bool {
	if strings.HasSuffix(key, "_configuration") {
		return true
	}
	_, titled := value["elitea_title"]
	_, identified := value["configuration_uuid"]
	return titled || identified
}

// holdsNothing reports a value no secret fits in.
func holdsNothing(value any) bool {
	switch typed := value.(type) {
	case nil, bool:
		return true
	case string:
		return strings.TrimSpace(typed) == ""
	case map[string]any:
		return len(typed) == 0
	case []any:
		return len(typed) == 0
	}
	return false
}

func declaresSecret(schema map[string]any) bool {
	if secret, _ := schema["secret"].(bool); secret {
		return true
	}
	if writeOnly, _ := schema["writeOnly"].(bool); writeOnly {
		return true
	}
	if format, _ := schema["format"].(string); format == "password" {
		return true
	}
	for _, option := range schemaOptions(schema) {
		if declaresSecret(option) {
			return true
		}
	}
	return false
}

func schemaProperties(schema map[string]any) map[string]any {
	if properties, ok := schema["properties"].(map[string]any); ok {
		return properties
	}
	for _, option := range schemaOptions(schema) {
		if properties := schemaProperties(option); properties != nil {
			return properties
		}
	}
	return nil
}

func schemaItems(schema map[string]any) map[string]any {
	if items, ok := schema["items"].(map[string]any); ok {
		return items
	}
	for _, option := range schemaOptions(schema) {
		if items := schemaItems(option); items != nil {
			return items
		}
	}
	return nil
}

func schemaOptions(schema map[string]any) []map[string]any {
	var options []map[string]any
	for _, keyword := range []string{"anyOf", "oneOf", "allOf"} {
		switch typed := schema[keyword].(type) {
		case []any:
			for _, raw := range typed {
				if option, ok := raw.(map[string]any); ok {
					options = append(options, option)
				}
			}
		case []map[string]any:
			options = append(options, typed...)
		}
	}
	return options
}
