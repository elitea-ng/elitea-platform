package toolkits

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialshape"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/mcpregistry"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/toolkitexport"
	"github.com/jackc/pgx/v5"
)

var errToolkitSecretStoreUnavailable = errors.New("toolkit secret store is unavailable")

// ToolkitSecretSealer stores project secrets inside the toolkit row transaction.
type ToolkitSecretSealer interface {
	SealProjectHiddenSecrets(
		context.Context,
		pgx.Tx,
		objectids.ProjectID,
		[]configurationapp.HiddenSecretMutation,
	) error
}

// WithSecretSealer enables atomic sealing for dynamic toolkit fields.
func WithSecretSealer(sealer ToolkitSecretSealer) Option {
	return func(handler *Handler) { handler.secretSealer = sealer }
}

type transactionalToolkitRepository interface {
	CreateToolkitTx(context.Context, pgx.Tx, string, map[string]any) (map[string]any, error)
	UpdateToolkitTx(context.Context, pgx.Tx, string, string, map[string]any) (map[string]any, error)
}

func newToolkitSecretID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

// toolkitWriteFailure is one refused toolkit write: the status, the
// sentence, and the settings field it names (empty when it names none).
type toolkitWriteFailure struct {
	status  int
	message string
	field   string
	// code and fieldMessage are what the form shows beside field; empty for
	// a refused plaintext credential.
	code         string
	fieldMessage string
}

func (f *toolkitWriteFailure) write(w http.ResponseWriter) {
	body := map[string]any{"error": f.message}
	if f.field != "" {
		// The shape the toolkit form already renders beside a field
		// (settings_validation.go, toolkitSettingsFieldErrors): loc[1] is the
		// top-level settings key.
		top, _, _ := strings.Cut(f.field, ".")
		body["valid"] = false
		code, message := plaintextCredentialCode, plaintextCredentialFieldMessage
		if f.code != "" {
			code, message = f.code, f.fieldMessage
		}
		body["settings_errors"] = []map[string]any{{
			"loc":  []string{"settings", top},
			"msg":  message,
			"type": "value_error",
			"code": code,
		}}
	}
	writeJSON(w, f.status, body)
}

// plaintextCredentialCode is the stable code of a refused plaintext
// credential under a field the type schema does not declare (#2964).
const plaintextCredentialCode = "plaintext_credential"

// plaintextCredentialFieldMessage is the sentence the form shows beside it.
const plaintextCredentialFieldMessage = "This field holds a credential in plain text. " +
	"Enter credentials only in a secret field of the toolkit or of a saved configuration."

// withheldValueCode and withheldValueFieldMessage refuse the mark that an
// export puts in the place of a value (toolkitexport.Withheld): it stands for
// no value, and a run could not resolve it.
const (
	withheldValueCode         = "withheld_value"
	withheldValueFieldMessage = "The export left this value out. Enter the value."
)

// errUnknownToolkitType is the refusal of a type this deployment does not
// describe: its settings schema is unknown, so no field of it can be told to
// be a secret, and the settings cannot be stored safely (#2964).
const errUnknownToolkitType = "unknown toolkit type"

// toolkitWriteSchema is the settings schema a write is judged against.
type toolkitWriteSchema struct {
	// properties is the type's `properties` object.
	properties map[string]any
	// dynamic is a type of the dynamic catalogue (a pre-built MCP server):
	// its password-format fields are sealed, as before #2964.
	dynamic bool
}

// writeSchemaFor finds the settings schema of toolkitType: the dynamic
// catalogue first (as the sealing has always read it), then the built-in
// catalogue (the hand-written types and the pinned SDK catalogue), then the
// projections (the Remote MCP type, the pre-built MCP servers, the admitted
// providers' toolkits). A type none of them describe is refused 400. A
// source that cannot be read refuses the write 503: a type it might hold is
// never stored unjudged.
func (h *Handler) writeSchemaFor(ctx context.Context, toolkitType string) (toolkitWriteSchema, *toolkitWriteFailure) {
	unavailable := &toolkitWriteFailure{status: http.StatusServiceUnavailable, message: "toolkit type schemas are unavailable"}
	if toolkitType == "" {
		return toolkitWriteSchema{}, &toolkitWriteFailure{status: http.StatusBadRequest, message: errUnknownToolkitType}
	}
	if h.dynamicTypeSchemas != nil {
		catalogue, err := h.dynamicTypeSchemas.ListToolkitTypeSchemas(ctx)
		if err != nil {
			return toolkitWriteSchema{}, unavailable
		}
		if typeSchema, found := catalogue[toolkitType]; found {
			properties, ok := typeSchema["properties"].(map[string]any)
			if !ok {
				return toolkitWriteSchema{}, &toolkitWriteFailure{status: http.StatusInternalServerError, message: "dynamic toolkit schema is invalid"}
			}
			return toolkitWriteSchema{properties: properties, dynamic: true}, nil
		}
	}
	var typeSchema map[string]any
	if slices.Contains(h.catalogueToolkitTypes(), toolkitType) {
		built, err := h.toolkitTypeSchema(toolkitType)
		if err != nil {
			return toolkitWriteSchema{}, unavailable
		}
		typeSchema = built
	}
	for _, source := range h.projections {
		projected, err := source.ProjectToolkitTypes(ctx)
		if err != nil {
			if typeSchema != nil {
				// The built-in schema already describes the type: a source
				// that cannot be read now only loses its additions, never
				// the write (a projection only fills, see fillSchema).
				continue
			}
			return toolkitWriteSchema{}, unavailable
		}
		for _, entry := range projected {
			if entry.Type != toolkitType && entry.Type != storedProviderToolkitAliases[toolkitType] {
				continue
			}
			if typeSchema == nil {
				typeSchema = entry.Schema
			} else {
				typeSchema = fillSchema(typeSchema, entry.Schema)
			}
		}
	}
	if typeSchema == nil {
		if isStoredProviderToolkitType(toolkitType) {
			// A platform-owned provider toolkit whose governing revision
			// projects no schema right now: revoked, not admitted under this
			// posture, or re-admitted with a descriptor that no longer lists
			// it. Admission gates the toolkit's use, not the row's existence,
			// so its settings stay editable. With no declared field, every
			// key is judged undeclared: a credential-shaped value is refused
			// and nothing is sealed.
			return toolkitWriteSchema{properties: map[string]any{}}, nil
		}
		return toolkitWriteSchema{}, &toolkitWriteFailure{status: http.StatusBadRequest, message: errUnknownToolkitType}
	}
	properties, _ := typeSchema["properties"].(map[string]any)
	return toolkitWriteSchema{properties: properties}, nil
}

// isStoredProviderToolkitType reports a type the platform stores provider
// toolkits under: an alias or the projected type it maps to.
func isStoredProviderToolkitType(toolkitType string) bool {
	if _, alias := storedProviderToolkitAliases[toolkitType]; alias {
		return true
	}
	for _, canonical := range storedProviderToolkitAliases {
		if canonical == toolkitType {
			return true
		}
	}
	return false
}

// storedProviderToolkitAliases maps the spellings a provider toolkit is
// STORED under to the type the provider hub projects for it. DeepWiki's
// `Wikis` toolkit has no type override, so it is projected as `wikis_Wikis`,
// while the platform (the wiki page, the E2E and kind seeds, the legacy
// runtime) stores and addresses it as `wikis`, and older rows as `deepwiki`
// or `deepwiki_Deepwiki`. internal/api/v2/deepwiki.AdmittedWikisToolkitTypes
// admits the same set; a test keeps the two in step. A write under an alias is
// judged against the projected schema; without the projection (the provider
// not admitted) it is an unknown type, as for the projected name.
var storedProviderToolkitAliases = map[string]string{
	"wikis":             "wikis_Wikis",
	"deepwiki":          "wikis_Wikis",
	"deepwiki_Deepwiki": "wikis_Wikis",
}

// builtInSecretProperties is the sealing schema of a built-in type: each
// field the schema marks `secret: true` is sealed, and no other. It is the
// rule the claim-time resolver applies when it reads the vault back
// (application/configurations/toolkit_settings.go, currentToolkitSecretField),
// so a field sealed here is a field the run resolves. Every other declared
// field is known and is not walked into.
func builtInSecretProperties(properties map[string]any) map[string]any {
	sealing := make(map[string]any, len(properties))
	for name, raw := range properties {
		property, _ := raw.(map[string]any)
		if secret, _ := property["secret"].(bool); secret {
			sealing[name] = map[string]any{"format": "password"}
			continue
		}
		sealing[name] = map[string]any{}
	}
	return sealing
}

// withMCPClientSecretSealed makes client_secret a sealed field of every MCP
// type's write schema (#4043), and declares its headers (#4088): the Remote MCP (`mcp`), a pre-built server
// (`mcp_<server>`, whose catalogue schema never declares the reserved name)
// and the legacy `mcp_config`. It is the save half of the rule the run-time
// reader applies (runtimecomposition.withMCPSecretSettings), so a value a
// save stores is a value a run can read: sealed, never plain text. The
// schema's own maps are never written to.
func withMCPClientSecretSealed(toolkitType string, schema toolkitWriteSchema) toolkitWriteSchema {
	if !isMCPFamilyToolkitType(toolkitType) {
		return schema
	}
	properties := maps.Clone(schema.properties)
	if properties == nil {
		properties = map[string]any{}
	}
	property := map[string]any{}
	if declared, ok := properties["client_secret"].(map[string]any); ok {
		property = maps.Clone(declared)
	}
	// `secret` for a built-in schema's sealing, `format` for a dynamic one's.
	property["secret"], property["format"] = true, "password"
	properties["client_secret"] = property
	// The headers are declared for every MCP type, so a typed token in one
	// is sealed (withMCPHeadersSealed) rather than refused as an undeclared
	// credential: a pre-built server's catalogue schema never declares them
	// (#4088).
	if _, declared := properties[mcpregistry.HeadersSetting]; !declared {
		properties[mcpregistry.HeadersSetting] = map[string]any{"type": "object"}
	}
	schema.properties = properties
	return schema
}

// mcpTemplateCredentialHeader returns the first (sorted) header path whose
// value mixes a `{{secret.NAME}}` reference with a typed credential
// (`Bearer ghp_…{{secret.suffix}}`). Such a value cannot be sealed whole (the
// reference in it would no longer resolve) and is not sealed as a template,
// so it is refused like an undeclared credential: the token belongs in a
// project secret.
func mcpTemplateCredentialHeader(settings map[string]any) string {
	headers, ok := settings[mcpregistry.HeadersSetting].(map[string]any)
	if !ok {
		return ""
	}
	for _, name := range slices.Sorted(maps.Keys(headers)) {
		value, _ := headers[name].(string)
		if residue := mcpregistry.HeaderTemplateResidue(value); residue != "" && credentialshape.CredentialValue(residue) {
			return mcpregistry.HeadersSetting + "." + name
		}
	}
	return ""
}

// isMCPFamilyToolkitType reports the toolkit types of the MCP family: the
// Remote MCP (`mcp`), a pre-built server (`mcp_<server>`) and the legacy
// `mcp_config` (runtimecomposition.IsMCPToolkitType).
func isMCPFamilyToolkitType(toolkitType string) bool {
	return toolkitType == remoteMCPToolkitType || mcpregistry.IsPrebuiltToolkitType(toolkitType)
}

// withMCPHeadersSealed makes every typed header value of an MCP toolkit a
// sealed field of this save (#4088, D5): the value moves into the project
// vault and the row keeps a `{{secret.NAME}}` reference, which a read serves
// and the next save keeps. A value that already names a reference, and an
// empty one, is left as typed (mcpregistry.HeaderValueToSeal). The run
// resolves the reference with the rest of the toolkit's settings
// (storage.CurrentConfigurationsMaterializer), and Load Tools resolves it
// from the project vault (eliteacore.MCPSyncTools). sealing is never
// written to; a new map is returned when a header is sealed.
func withMCPHeadersSealed(toolkitType string, sealing, settings map[string]any) map[string]any {
	if !isMCPFamilyToolkitType(toolkitType) {
		return sealing
	}
	headers, ok := mcpregistry.HeaderSealingSchema(settings)
	if !ok {
		return sealing
	}
	sealing = maps.Clone(sealing)
	if sealing == nil {
		sealing = map[string]any{}
	}
	sealing[mcpregistry.HeadersSetting] = headers
	return sealing
}

// headerSettings are declared, non-secret settings that hold HTTP headers
// sent with every request (jira's and confluence's custom_headers). A header
// is where a token is put by hand, so they are judged like an undeclared key:
// a plaintext credential there is refused, and a `{{secret.NAME}}` reference
// is accepted (#3918 review).
var headerSettings = map[string]bool{"custom_headers": true}

// plaintextCredentialField returns the first (sorted) path, under a settings
// key the schema does not declare or under a header setting, that holds a
// credential in plain text. Other declared fields are the schema's: a secret
// one is sealed, an ordinary one is the type's own contract.
func plaintextCredentialField(settings, properties map[string]any) string {
	for _, key := range slices.Sorted(maps.Keys(settings)) {
		if headers, isObject := settings[key].(map[string]any); isObject && headerSettings[key] {
			if found := credentialshape.Finds(key, headers); len(found) > 0 {
				return found[0]
			}
			continue
		}
		if _, declared := properties[key]; declared {
			continue
		}
		if found := credentialshape.Finds("", map[string]any{key: settings[key]}); len(found) > 0 {
			return found[0]
		}
	}
	return ""
}

// retiredInlineToolkitSettings are settings keys an older create form wrote
// and no runtime reads (#3918). Jira's override declared inline url, username
// and password; the Jira family takes the origin and the credential from
// jira_configuration. A stored row keeps them, and they are tolerated on read
// and on run, with no migration. A save drops them: the form no longer shows
// them, and a plaintext password the old form stored would otherwise be
// refused by plaintextCredentialField, on a field the user cannot clear.
var retiredInlineToolkitSettings = map[string][]string{
	"jira": {"url", "username", "password"},
}

// withoutRetiredInlineSettings returns settings without the retired inline
// keys of toolkitType. The caller's map is never written to.
func withoutRetiredInlineSettings(toolkitType string, settings map[string]any) map[string]any {
	var out map[string]any
	for _, key := range retiredInlineToolkitSettings[toolkitType] {
		if _, present := settings[key]; !present {
			continue
		}
		if out == nil {
			out = maps.Clone(settings)
		}
		delete(out, key)
	}
	if out == nil {
		return settings
	}
	return out
}

// sealToolkitSettings judges and seals the settings a write stores (#2964).
// There is no store-verbatim path: an unknown type is refused, a plaintext
// credential under an undeclared field is refused naming the field, and a
// secret field's plaintext moves into the project vault in the row's own
// transaction. A write that would seal a secret without a vault fails closed.
func (h *Handler) sealToolkitSettings(
	ctx context.Context,
	toolkitType string,
	settings map[string]any,
) (map[string]any, []configurationapp.HiddenSecretMutation, *toolkitWriteFailure) {
	schema, failure := h.writeSchemaFor(ctx, toolkitType)
	if failure != nil {
		return nil, nil, failure
	}
	schema = withMCPClientSecretSealed(toolkitType, schema)
	settings = withoutRetiredInlineSettings(toolkitType, settings)
	withheld := map[string]bool{}
	toolkitexport.DropWithheld(settings, "", withheld)
	if len(withheld) > 0 {
		field := slices.Min(slices.Collect(maps.Keys(withheld)))
		return nil, nil, &toolkitWriteFailure{
			status:       http.StatusBadRequest,
			message:      "settings." + field + " holds no value: the export left it out; enter the value",
			field:        field,
			code:         withheldValueCode,
			fieldMessage: withheldValueFieldMessage,
		}
	}
	if len(settings) == 0 {
		return settings, nil, nil
	}
	field := plaintextCredentialField(settings, schema.properties)
	if field == "" && isMCPFamilyToolkitType(toolkitType) {
		field = mcpTemplateCredentialHeader(settings)
	}
	if field != "" {
		return nil, nil, &toolkitWriteFailure{
			status:  http.StatusBadRequest,
			message: "settings." + field + " holds a credential in plain text; enter credentials only in a secret field",
			field:   field,
		}
	}
	sealing := schema.properties
	if !schema.dynamic {
		sealing = builtInSecretProperties(schema.properties)
	}
	sealing = withMCPHeadersSealed(toolkitType, sealing, settings)
	sealed, mutations, err := configurationapp.SealCurrentConfigurationSecrets(
		ctx,
		settings,
		sealing,
		toolkitType,
		newToolkitSecretID,
	)
	if err != nil {
		return nil, nil, &toolkitWriteFailure{status: http.StatusBadRequest, message: "invalid toolkit settings"}
	}
	if len(mutations) > 0 && (h.pool == nil || h.secretSealer == nil) {
		return nil, nil, &toolkitWriteFailure{status: http.StatusServiceUnavailable, message: "the toolkit secret store is unavailable"}
	}
	return sealed, mutations, nil
}

func (h *Handler) createToolkitWithSecrets(
	ctx context.Context,
	projectID string,
	body map[string]any,
	mutations []configurationapp.HiddenSecretMutation,
) (map[string]any, error) {
	return h.writeToolkitWithSecrets(ctx, projectID, mutations, func(repo transactionalToolkitRepository, tx pgx.Tx) (map[string]any, []string, error) {
		item, err := repo.CreateToolkitTx(ctx, tx, projectID, body)
		return item, nil, err
	})
}

// updateToolkitWithSecrets writes an update in one transaction with the seal
// of its new secrets and the purge of the ones it drops (#4102): the hidden
// names the stored settings referenced that the written settings do not.
func (h *Handler) updateToolkitWithSecrets(
	ctx context.Context,
	projectID string,
	toolkitID string,
	body map[string]any,
	mutations []configurationapp.HiddenSecretMutation,
) (map[string]any, error) {
	return h.writeToolkitWithSecrets(ctx, projectID, mutations, func(repo transactionalToolkitRepository, tx pgx.Tx) (map[string]any, []string, error) {
		written, replaces := body["settings"]
		var previous []string
		if replaces {
			var err error
			previous, err = storedHiddenReferences(ctx, tx, projectID, toolkitID)
			if err != nil {
				return nil, nil, err
			}
		}
		item, err := repo.UpdateToolkitTx(ctx, tx, projectID, toolkitID, body)
		if err != nil {
			return nil, nil, err
		}
		return item, droppedHiddenReferences(previous, written), nil
	})
}

// writeToolkitWithSecrets runs write, then seals the mutations and purges the
// names write dropped, in one transaction: any failure rolls everything back.
func (h *Handler) writeToolkitWithSecrets(
	ctx context.Context,
	projectID string,
	mutations []configurationapp.HiddenSecretMutation,
	write func(transactionalToolkitRepository, pgx.Tx) (map[string]any, []string, error),
) (map[string]any, error) {
	repo, ok := h.repo.(transactionalToolkitRepository)
	if !ok || h.pool == nil || h.secretSealer == nil {
		return nil, errToolkitSecretStoreUnavailable
	}
	project, ok := objectids.Param[objectids.ProjectID](projectID)
	if !ok {
		return nil, fmt.Errorf("invalid project")
	}
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	item, dropped, err := write(repo, tx)
	if err != nil {
		return nil, err
	}
	if len(mutations) > 0 {
		if err := h.secretSealer.SealProjectHiddenSecrets(ctx, tx, project, mutations); err != nil {
			return nil, fmt.Errorf("%w: %w", errToolkitSecretStoreUnavailable, err)
		}
	}
	if err := h.purgeDroppedSecrets(ctx, tx, projectID, project, dropped); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return item, nil
}
