package toolkits

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/savedvalue"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/toolkitexport"
)

// storedSettings is a toolkit's settings as the row holds them. A repository
// answers them in this type so that they cannot reach a response by accident:
// it encodes with redactSettings. The handler serves formSettings instead.
type storedSettings struct{ value any }

func (s storedSettings) MarshalJSON() ([]byte, error) { return json.Marshal(redactSettings(s.value)) }

// settingsOf is the settings of a repository answer.
func settingsOf(item map[string]any) map[string]any {
	switch typed := item["settings"].(type) {
	case storedSettings:
		settings, _ := typed.value.(map[string]any)
		return settings
	case map[string]any:
		return typed
	}
	return nil
}

// formSettings answers settings as the toolkit's own project reads them
// (toolkitexport.FormSettings). Take one per request, as SettingsExporter.
// A type with no readable schema declares no field; the rule by name and by
// value still applies.
func (h *Handler) formSettings(ctx context.Context) func(toolkitType string, settings map[string]any) map[string]any {
	once := h.withSchemasReadOnce()
	return func(toolkitType string, settings map[string]any) map[string]any {
		properties, failure := once.settingsProperties(ctx, toolkitType)
		if failure != nil {
			// Which field is a secret is unknown: no typed value is served.
			return toolkitexport.Settings(settings, nil)
		}
		return toolkitexport.FormSettings(settings, properties)
	}
}

// settingsProperties is the settings schema of a type, empty for an unknown
// type. A schema that cannot be read now is a failure.
func (h *Handler) settingsProperties(ctx context.Context, toolkitType string) (map[string]any, *toolkitWriteFailure) {
	schema, failure := h.writeSchemaFor(ctx, toolkitType)
	if failure != nil {
		if failure.status >= http.StatusInternalServerError {
			return nil, failure
		}
		schema = toolkitWriteSchema{}
	}
	return withMCPClientSecretSealed(toolkitType, schema).properties, nil
}

// serveSettings puts what the project reads in the place of the stored
// settings of each toolkit in items. The repository's rows are not written to.
func (h *Handler) serveSettings(ctx context.Context, items []map[string]any) {
	form := h.formSettings(ctx)
	for index, item := range items {
		if settings := settingsOf(item); settings != nil {
			toolkitType, _ := item["type"].(string)
			items[index] = maps.Clone(item)
			items[index]["settings"] = form(toolkitType, settings)
		}
	}
}

func (h *Handler) servedToolkit(ctx context.Context, item map[string]any) map[string]any {
	items := []map[string]any{item}
	h.serveSettings(ctx, items)
	return items[0]
}

// savedValueMissing* refuse a save that leaves out a value the read showed as
// saved. The settings are replaced as a whole, so it would be lost.
const (
	savedValueMissingCode    = "saved_value_missing"
	savedValueMissingMessage = "This save leaves out a saved value. Send it back as you read it, or send an empty value to remove it."
)

// keepStoredSettings prepares a save of an existing toolkit. The mark that a
// read serves in the place of a value means "unchanged": it becomes the value
// this toolkit holds in that field. A mark anywhere else, or one whose field
// was edited around it, is refused, naming the field.
//
// A value kept this way, and a sealed reference, stay with the address they
// were entered for: when the save changes where the toolkit connects
// (toolkitexport.Address) or its type, the person enters them again.
//
// bodyType is "" when the save does not restate the type. settings is nil
// when the save sends none and the row keeps its own.
func (h *Handler) keepStoredSettings(
	ctx context.Context, stored map[string]any, bodyType string, settings map[string]any,
) (map[string]any, *toolkitWriteFailure) {
	storedType, _ := stored["type"].(string)
	held := settingsOf(stored)
	properties, unreadable := h.withSchemasReadOnce().settingsProperties(ctx, storedType)
	if unreadable != nil {
		return nil, unreadable
	}
	served := toolkitexport.FormSettings(held, properties)
	typeChanged := bodyType != "" && bodyType != storedType

	keeping := &keptSettings{kept: map[string]bool{}, edited: map[string]bool{}}
	var next map[string]any
	if settings == nil {
		if !typeChanged {
			return nil, nil
		}
		// The row keeps its settings under another type.
		next = held
		keeping.compare(served, held, "")
	} else {
		next, _ = keeping.restore(settings, served, held, "").(map[string]any)
	}
	if len(keeping.edited) > 0 {
		return nil, withheldFailure(firstName(keeping.edited), withheldValueCode, withheldValueFieldMessage)
	}
	if settings != nil && !typeChanged {
		if field := savedValueLeftOut(served, withoutRetiredInlineSettings(storedType, held), settings); field != "" {
			return nil, withheldFailure(field, savedValueMissingCode, savedValueMissingMessage)
		}
	}
	sealedHere := map[string]bool{}
	for _, reference := range savedvalue.References(held, "") {
		sealedHere[reference.Name] = true
	}
	for _, reference := range savedvalue.References(next, "") {
		if !sealedHere[reference.Name] {
			return nil, withheldFailure(reference.Path, savedvalue.ReentryCode, savedvalue.SavedElsewhere)
		}
		keeping.kept[reference.Path] = true
	}
	if len(keeping.kept) > 0 && (typeChanged || !sameAddress(storedType, held, next, properties)) {
		return nil, withheldFailure(firstName(keeping.kept), savedvalue.ReentryCode, savedvalue.AddressChanged)
	}
	if settings == nil {
		return nil, nil
	}
	return next, nil
}

// savedValueLeftOut returns the first (sorted) setting that holds a saved
// value and that the save does not name, or "". An entry removed from a map
// the save does send, such as one header, is the person's own edit.
func savedValueLeftOut(served, held, sent map[string]any) string {
	for _, key := range slices.Sorted(maps.Keys(held)) {
		if _, named := sent[key]; named {
			continue
		}
		if holdsMark(served[key]) || len(savedvalue.References(held[key], "")) > 0 {
			return key
		}
	}
	return ""
}

// refuseSealedReferences refuses a new toolkit that names a value sealed for
// another one.
func refuseSealedReferences(settings map[string]any) *toolkitWriteFailure {
	if refusal := savedvalue.Judge(nil, settings, nil, false); refusal != nil {
		return withheldFailure(refusal.Field, savedvalue.ReentryCode, refusal.Message)
	}
	return nil
}

func withheldFailure(field, code, message string) *toolkitWriteFailure {
	return &toolkitWriteFailure{
		status: http.StatusBadRequest, message: "settings." + field + ": " + message,
		field: field, code: code, fieldMessage: message,
	}
}

func firstName(names map[string]bool) string { return slices.Min(slices.Collect(maps.Keys(names))) }

// sameAddress compares where two settings of one type connect.
func sameAddress(toolkitType string, before, after, properties map[string]any) bool {
	return toolkitexport.SameAddress(withoutRetiredInlineSettings(toolkitType, before),
		withoutRetiredInlineSettings(toolkitType, after), properties)
}

type keptSettings struct {
	kept   map[string]bool
	edited map[string]bool
}

func (k *keptSettings) restore(sent, served, held any, path string) any {
	if toolkitexport.IsWithheld(sent) {
		if reflect.DeepEqual(sent, served) {
			k.kept[path] = true
			return held
		}
		k.edited[path] = true
		return sent
	}
	switch typed := sent.(type) {
	case map[string]any:
		servedMap, _ := served.(map[string]any)
		heldMap, _ := held.(map[string]any)
		out := make(map[string]any, len(typed))
		for key, nested := range typed {
			out[key] = k.restore(nested, servedMap[key], heldMap[key], joinPath(path, key))
		}
		return out
	case []any:
		servedList, _ := served.([]any)
		heldList, _ := held.([]any)
		if len(servedList) != len(typed) || len(heldList) != len(typed) {
			// Entries moved: which value a mark stands for is unknown.
			servedList, heldList = make([]any, len(typed)), make([]any, len(typed))
		}
		out := make([]any, len(typed))
		for index, item := range typed {
			// Each entry is named, so one marked value cannot move to
			// another entry of the list.
			if !sameButMarks(item, servedList[index]) {
				servedList[index], heldList[index] = nil, nil
			}
			out[index] = k.restore(item, servedList[index], heldList[index], path)
		}
		return out
	default:
		return sent
	}
}

// sameButMarks reports a list entry sent back as it was served, when it holds
// a mark. An entry with no mark is always the person's own.
func sameButMarks(sent, served any) bool {
	return !holdsMark(sent) || reflect.DeepEqual(sent, served)
}

func holdsMark(value any) bool {
	dropped := map[string]bool{}
	toolkitexport.DropWithheld([]any{value}, "", dropped)
	return len(dropped) > 0
}

// compare records every field that a read serves as a mark.
func (k *keptSettings) compare(served, held any, path string) {
	marks := map[string]bool{}
	toolkitexport.DropWithheld(served, path, marks)
	maps.Copy(k.kept, marks)
}

func joinPath(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

// errAmbiguousSettings refuses marks that more than one toolkit could mean.
var errAmbiguousSettings = errors.New("the marked settings match no single toolkit")

// ResolveMCPConnection answers the stored address and headers of the MCP
// toolkit that a form shows with these marked ones. Load Tools sends what the
// form shows and names no toolkit. The answer is the stored pair as a whole,
// so a value goes to the address it was entered for. found is false when no
// toolkit of the project, or more than one with other values, matches.
func (h *Handler) ResolveMCPConnection(
	ctx context.Context, projectID objectids.ProjectID, toolkitType, address string, headers map[string]string,
) (string, map[string]string, bool, error) {
	if h.pool == nil {
		return "", nil, false, nil
	}
	schema, err := tenantschema.Quote(strconv.FormatInt(projectID.Int64(), 10))
	if err != nil {
		return "", nil, false, err
	}
	if toolkitType == "" {
		toolkitType = remoteMCPToolkitType
	}
	rows, err := h.pool.Query(ctx, fmt.Sprintf(
		`SELECT COALESCE(settings, '{}'::jsonb) FROM %s.elitea_tools WHERE type = $1 ORDER BY id`, schema), toolkitType)
	if err != nil {
		return "", nil, false, err
	}
	all, err := pgx.CollectRows(rows, pgx.RowTo[map[string]any])
	if err != nil {
		return "", nil, false, err
	}
	form := h.formSettings(ctx)
	var foundAddress string
	var foundHeaders map[string]string
	found := false
	for _, held := range all {
		candidateAddress, candidateHeaders, ok := matchConnection(form(toolkitType, held), held, address, headers)
		if !ok {
			continue
		}
		if found && (candidateAddress != foundAddress || !maps.Equal(candidateHeaders, foundHeaders)) {
			return "", nil, false, errAmbiguousSettings
		}
		foundAddress, foundHeaders, found = candidateAddress, candidateHeaders, true
	}
	return foundAddress, foundHeaders, found, nil
}

func matchConnection(served, held map[string]any, address string, headers map[string]string) (string, map[string]string, bool) {
	servedAddress, _ := served["url"].(string)
	heldAddress, _ := held["url"].(string)
	if servedAddress != address {
		return "", nil, false
	}
	servedHeaders, _ := served["headers"].(map[string]any)
	heldHeaders, _ := held["headers"].(map[string]any)
	out := maps.Clone(headers)
	for name, value := range headers {
		if !toolkitexport.IsWithheld(value) {
			continue
		}
		heldValue, isText := heldHeaders[name].(string)
		if !isText || servedHeaders[name] != value {
			return "", nil, false
		}
		out[name] = heldValue
	}
	return heldAddress, out, true
}
