package configurations

// A saved credential value stays with the address it was entered for
// (internal/savedvalue): a create, an update and a test of an unsaved form
// ask for it again when the address is another one.

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/savedvalue"
)

func savedValueFailure(refusal *savedvalue.Refusal) *configurationWriteFailure {
	if refusal == nil {
		return nil
	}
	return &configurationWriteFailure{
		status: http.StatusBadRequest, message: refusal.Message,
		field: "data." + refusal.Field, code: savedvalue.ReentryCode,
	}
}

// refuseSavedValueOfAnotherRow judges the data of a new configuration.
func refuseSavedValueOfAnotherRow(data map[string]any) *configurationWriteFailure {
	return savedValueFailure(savedvalue.Judge(nil, data, nil, false))
}

// refuseMovedSavedValue judges an update against the stored row, under its
// lock: the submitted data, or the stored data when only the type changes.
func (h *Handler) refuseMovedSavedValue(
	ctx context.Context, tx pgx.Tx, body map[string]any, schema string, configID objectids.ConfigurationID,
) (*configurationWriteFailure, error) {
	raw, hasData := body["data"]
	requestedType := strVal(body, "type")
	if !hasData && requestedType == "" {
		return nil, nil
	}
	var storedType string
	var encoded []byte
	if err := tx.QueryRow(ctx, fmt.Sprintf(
		`SELECT type, COALESCE(data, '{}'::jsonb) FROM %s.configuration WHERE id = $1 FOR UPDATE`,
		schema), configID).Scan(&storedType, &encoded); err != nil {
		return nil, err
	}
	var stored map[string]any
	if err := json.Unmarshal(encoded, &stored); err != nil {
		return invalidStoredConfiguration(), nil
	}
	after := stored
	if hasData {
		after, _ = raw.(map[string]any)
	}
	properties, _ := h.configurationDataProperties(storedType)
	return savedValueFailure(savedvalue.Judge(
		stored, after, properties, requestedType != "" && requestedType != storedType)), nil
}

// savedValueBound reports whether a test of an unsaved form may read the
// sealed values it names: one saved configuration of the project and the type
// holds them for the same address.
func (h *Handler) savedValueBound(ctx context.Context, projectID, configType string, data map[string]any) (bool, error) {
	if savedvalue.Judge(nil, data, nil, false) == nil {
		return true, nil
	}
	if h.pool == nil {
		return false, nil
	}
	schema, err := tenantschema.Quote(projectID)
	if err != nil {
		return false, nil
	}
	rows, err := h.pool.Query(ctx, fmt.Sprintf(
		`SELECT COALESCE(data, '{}'::jsonb) FROM %s.configuration WHERE type = $1`, schema), configType)
	if err != nil {
		return false, err
	}
	saved, err := pgx.CollectRows(rows, pgx.RowTo[map[string]any])
	if err != nil {
		return false, err
	}
	properties, _ := h.configurationDataProperties(configType)
	for _, stored := range saved {
		if savedvalue.Judge(stored, data, properties, false) == nil {
			return true, nil
		}
	}
	return false, nil
}

// refuseMovedProviderKey judges an update of a platform provider, whose body
// leaves out a key it keeps (mergeStoredGlobalProviderData). A key in any
// stored form counts.
// kept are the keys the merge brought back; a type change without data keeps
// them all.
func (h *Handler) refuseMovedProviderKey(
	body map[string]any, stored storedGlobalProvider, before map[string]any, kept []string,
) *configurationWriteFailure {
	requestedType := strVal(body, "type")
	typeChanged := stored.found && requestedType != "" && requestedType != stored.configType
	after, hasData := body["data"].(map[string]any)
	if !hasData {
		after = before
	}
	properties, _ := h.configurationDataProperties(stored.configType)
	secret := map[string]bool{}
	for _, field := range globalProviderSecretFields {
		secret[field] = true
	}
	if !typeChanged && savedvalue.SameAddress(before, after, properties, secret) {
		return nil
	}
	for _, field := range slices.Sorted(maps.Keys(after)) {
		name := providerSecretField(field)
		if name == "" || !holdsProviderKey(after[field]) || hasData && !slices.Contains(kept, field) {
			continue
		}
		if name == "api_token" {
			name = "api_key" // the older name of the same field; the form shows this one
		}
		return savedValueFailure(&savedvalue.Refusal{Field: name, Message: savedvalue.AddressChanged})
	}
	return nil
}

// providerSecretField is the secret field a data key names, or "". The
// gateway reads the names in any letter case.
func providerSecretField(key string) string {
	for _, field := range globalProviderSecretFields {
		if strings.EqualFold(field, key) {
			return field
		}
	}
	return ""
}

// holdsProviderKey reports a stored key. A dash is the platform's mark for a
// field with no value.
func holdsProviderKey(value any) bool {
	text, isText := value.(string)
	if !isText {
		return value != nil
	}
	text = strings.TrimSpace(text)
	return text != "" && text != "-"
}
