package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/secrethosts"
	"io"
	"maps"
	"math"
	"sort"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/dbaction"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/mcpoauth"
	"google.golang.org/protobuf/proto"
)

const maxCurrentFrozenConfigurationScopes = 256

var errInvalidCurrentFrozenConfiguration = errors.New("invalid frozen current configuration")

// CurrentConfigurationsMaterializer is the private data-plane adapter between
// a claimed index input and the current Configurations domain. Admission has
// already frozen configuration and nested-toolkit values while keeping vault
// references sealed. Claim time only redeems those frozen bytes; it never
// resolves a mutable configuration title or toolkit ID again.
//
// Plaintext exists only in this bounded response and in the claimed worker
// process that requested it. Each frozen configuration is unsecreted through
// its embedded configuration_project_id rather than the invoking project.
type CurrentConfigurationsMaterializer struct {
	unsecreter    configurationapp.CurrentExpansionUnsecreter
	prebuilt      CurrentAgentPrebuiltMCPResolver
	toolkitTokens CurrentToolkitMCPTokenLoader
}

// CurrentAgentPrebuiltMCPResolver resolves one trusted prebuilt MCP definition.
type CurrentAgentPrebuiltMCPResolver interface {
	ResolveCurrentAgentPrebuiltMCP(
		context.Context,
		objectids.ProjectID,
		objectids.UserID,
		string,
		map[string]any,
		func(map[string]any) (map[string]any, error),
	) (map[string]any, bool, error)
}

// prebuiltDestinations is what a prebuilt MCP resolver offers that names the
// address of the catalogue entry of a type: the host the secrets of a toolkit
// of that type are sent to, read from the catalogue and not copied.
type prebuiltDestinations interface {
	PrebuiltDestinations(ctx context.Context, toolkitType string, settings map[string]any) ([]string, error)
}

// withCatalogueDestinations adds the catalogue address of a prebuilt type to
// ctx. A catalogue that names none leaves ctx as it is.
func (m *CurrentConfigurationsMaterializer) withCatalogueDestinations(ctx context.Context, toolkitType string, settings map[string]any) (context.Context, error) {
	source, ok := m.prebuilt.(prebuiltDestinations)
	if !ok || !strings.HasPrefix(toolkitType, "mcp_") {
		return ctx, nil
	}
	destinations, err := source.PrebuiltDestinations(ctx, toolkitType, settings)
	if err != nil {
		return nil, err
	}
	return secrethosts.WithDestinations(ctx, destinations...), nil
}

func NewCurrentConfigurationsMaterializer(
	unsecreter configurationapp.CurrentExpansionUnsecreter,
) (*CurrentConfigurationsMaterializer, error) {
	return newCurrentConfigurationsMaterializer(unsecreter, nil)
}

// NewCurrentAgentConfigurationsMaterializer enables claim-time prebuilt MCP resolution.
func NewCurrentAgentConfigurationsMaterializer(
	unsecreter configurationapp.CurrentExpansionUnsecreter,
	prebuilt CurrentAgentPrebuiltMCPResolver,
	options ...CurrentMaterializerOption,
) (*CurrentConfigurationsMaterializer, error) {
	if prebuilt == nil {
		return nil, errors.New("current agent prebuilt MCP resolver is required")
	}
	materializer, err := newCurrentConfigurationsMaterializer(unsecreter, prebuilt)
	if err != nil {
		return nil, err
	}
	for _, option := range options {
		if option != nil {
			option(materializer)
		}
	}
	return materializer, nil
}

func newCurrentConfigurationsMaterializer(
	unsecreter configurationapp.CurrentExpansionUnsecreter,
	prebuilt CurrentAgentPrebuiltMCPResolver,
) (*CurrentConfigurationsMaterializer, error) {
	if unsecreter == nil {
		return nil, errors.New("current configuration unsecreter is required")
	}
	return &CurrentConfigurationsMaterializer{unsecreter: unsecreter, prebuilt: prebuilt}, nil
}

func (m *CurrentConfigurationsMaterializer) MaterializeContent(
	ctx context.Context,
	authorization ContentAuthorization,
	source []byte,
	maxBytes int64,
) ([]byte, error) {
	if ctx == nil || maxBytes <= 0 || int64(len(source)) > maxBytes {
		return nil, ErrContentRejected
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if authorization.CapabilityID == executiondomain.AgentApplicationCapability ||
		authorization.CapabilityID == executiondomain.AgentAdhocCapability {
		projectID, ok := guidCurrentMaterialization[objectids.ProjectID](authorization.ResourceProjectID)
		if !ok {
			return nil, ErrContentRejected
		}
		actorID, ok := guidCurrentMaterialization[objectids.UserID](authorization.ActorID)
		if !ok {
			return nil, ErrContentRejected
		}
		if authorization.SemanticRole != executiondomain.AgentExecutionRequestRole {
			return nil, ErrContentRejected
		}
		return m.materializeAgentExecution(
			ctx,
			projectID,
			actorID,
			authorization.CapabilityID,
			source,
			maxBytes,
		)
	}
	if authorization.CapabilityID == executiondomain.ToolkitExecuteReadCapability {
		projectID, ok := guidCurrentMaterialization[objectids.ProjectID](authorization.ResourceProjectID)
		if !ok {
			return nil, ErrContentRejected
		}
		if _, ok := guidCurrentMaterialization[objectids.UserID](authorization.ActorID); !ok ||
			authorization.SemanticRole != executiondomain.ToolkitExecuteReadRequestRole {
			return nil, ErrContentRejected
		}
		return m.materializeToolkitExecuteRead(ctx, projectID, source, maxBytes)
	}
	if authorization.CapabilityID == executiondomain.ToolkitAvailableToolsCapability {
		projectID, ok := guidCurrentMaterialization[objectids.ProjectID](authorization.ResourceProjectID)
		if !ok {
			return nil, ErrContentRejected
		}
		actorID, ok := guidCurrentMaterialization[objectids.UserID](authorization.ActorID)
		if !ok {
			return nil, ErrContentRejected
		}
		switch authorization.SemanticRole {
		case executiondomain.ToolkitAvailableToolsSettingsRole:
			return m.materializeToolkitDiscovery(ctx, projectID, actorID, authorization.ToolkitType, source, maxBytes)
		case "toolkit.available_tools.runtime_context":
			return m.materializeToolkitRuntimeContext(ctx, authorization, source, maxBytes)
		default:
			return nil, ErrContentRejected
		}
	}
	if authorization.CapabilityID == executiondomain.ToolkitCallToolCapability {
		projectID, ok := guidCurrentMaterialization[objectids.ProjectID](authorization.ResourceProjectID)
		if !ok {
			return nil, ErrContentRejected
		}
		if _, ok := guidCurrentMaterialization[objectids.UserID](authorization.ActorID); !ok {
			return nil, ErrContentRejected
		}
		switch authorization.SemanticRole {
		case executiondomain.ToolkitCallToolSettingsRole:
			return m.materializeToolkit(ctx, projectID, source, maxBytes)
		case executiondomain.ToolkitCallToolArgumentsRole:
			return source, nil
		case executiondomain.ToolkitCallToolRuntimeContextRole:
			return m.materializeToolkitRuntimeContext(ctx, authorization, source, maxBytes)
		default:
			return nil, ErrContentRejected
		}
	}
	if authorization.CapabilityID != executiondomain.IndexIngestCapability {
		// The shared content listener also serves validation inputs. Those bytes
		// have no frozen configured-toolkit references and remain byte-for-byte
		// stable.
		return source, nil
	}

	projectID, ok := guidCurrentMaterialization[objectids.ProjectID](authorization.ResourceProjectID)
	if !ok {
		return nil, ErrContentRejected
	}
	if _, ok := guidCurrentMaterialization[objectids.UserID](authorization.ActorID); !ok {
		return nil, ErrContentRejected
	}

	switch authorization.SemanticRole {
	case executiondomain.IndexToolkitConfigurationRole:
		return m.materializeToolkit(ctx, projectID, source, maxBytes)
	case executiondomain.IndexToolParametersRole,
		executiondomain.IndexLLMConfigurationRole,
		executiondomain.IndexMCPTokensRole:
		return m.materializeProjectObject(ctx, projectID, source, maxBytes)
	case executiondomain.IndexLLMModelRole:
		if !validCurrentMaterializationString(source) {
			return nil, ErrContentRejected
		}
		return source, nil
	case executiondomain.IndexEmbeddingBindingRole:
		// Admission already canonicalized and digested this non-secret
		// immutable document. It must be returned byte-for-byte so the worker
		// can verify the exact source digest and must never enter unsecreting.
		return source, nil
	default:
		return nil, ErrContentRejected
	}
}

func (m *CurrentConfigurationsMaterializer) materializeToolkitExecuteRead(
	ctx context.Context,
	projectID objectids.ProjectID,
	source []byte,
	maxBytes int64,
) ([]byte, error) {
	var request runtimev1.ToolkitExecuteReadInputV1
	if err := proto.Unmarshal(source, &request); err != nil {
		return nil, ErrContentRejected
	}
	canonical, err := proto.MarshalOptions{Deterministic: true}.Marshal(&request)
	if err != nil || !bytes.Equal(canonical, source) {
		clearContentBytes(canonical)
		return nil, ErrContentRejected
	}
	clearContentBytes(canonical)

	toolkit, err := m.materializeToolkit(ctx, projectID, request.GetToolkit(), maxBytes)
	if err != nil {
		return nil, err
	}
	request.Toolkit = toolkit
	result, err := proto.MarshalOptions{Deterministic: true}.Marshal(&request)
	if err != nil || len(result) == 0 || int64(len(result)) > maxBytes {
		clearContentBytes(result)
		return nil, ErrContentRejected
	}
	return result, nil
}

func (m *CurrentConfigurationsMaterializer) materializeAgentExecution(
	ctx context.Context,
	projectID objectids.ProjectID,
	actorID objectids.UserID,
	capabilityID string,
	source []byte,
	maxBytes int64,
) ([]byte, error) {
	var request runtimev1.AgentExecutionInputV1
	if err := proto.Unmarshal(source, &request); err != nil {
		return nil, ErrContentRejected
	}
	canonical, err := proto.MarshalOptions{Deterministic: true}.Marshal(&request)
	if err != nil || !bytes.Equal(canonical, source) {
		clearContentBytes(canonical)
		return nil, ErrContentRejected
	}
	clearContentBytes(canonical)

	walker := currentFrozenConfigurationWalker{unsecreter: m.unsecreter}
	switch capabilityID {
	case executiondomain.AgentApplicationCapability:
		application, decodeErr := decodeCurrentMaterializationObject(request.GetApplication())
		if decodeErr != nil {
			return nil, ErrContentRejected
		}
		version, ok := application["version_details"].(map[string]any)
		if !ok || version == nil {
			return nil, ErrContentRejected
		}
		tools, ok := version["tools"].([]any)
		if !ok {
			return nil, ErrContentRejected
		}
		if err := m.materializeCurrentAgentTools(ctx, projectID, actorID, tools, &walker); err != nil {
			return nil, currentMaterializationError(ctx, err)
		}
		version["tools"] = tools
		if err := m.materializeDBActionSnapshot(ctx, projectID, application, version, &walker); err != nil {
			return nil, currentMaterializationError(ctx, err)
		}
		application["version_details"] = version
		request.Application, err = encodeCurrentMaterializationObject(application, maxBytes)
		if err != nil {
			return nil, err
		}
	case executiondomain.AgentAdhocCapability:
		tools, decodeErr := decodeCurrentMaterializationArray(request.GetTools())
		if decodeErr != nil {
			return nil, ErrContentRejected
		}
		if err := m.materializeCurrentAgentTools(ctx, projectID, actorID, tools, &walker); err != nil {
			return nil, currentMaterializationError(ctx, err)
		}
		request.Tools, err = encodeCurrentMaterializationArray(tools, maxBytes)
		if err != nil {
			return nil, err
		}
	default:
		return nil, ErrContentRejected
	}
	if err := m.materializeDelegatedCredentials(ctx, projectID, actorID, &request, maxBytes); err != nil {
		return nil, err
	}

	result, err := proto.MarshalOptions{Deterministic: true}.Marshal(&request)
	if err != nil || len(result) == 0 || int64(len(result)) > maxBytes {
		clearContentBytes(result)
		return nil, ErrContentRejected
	}
	return result, nil
}

// maxDelegatedCredentialReferences is the open-card cap (contract §5): a wake
// carries at most one reference per open card.
const maxDelegatedCredentialReferences = 16

// materializeDBActionSnapshot redeems each frozen `sql` configuration in
// version["db_action_snapshot"] strictly for the claimed Worker:
//   - verifies the snapshot envelope (project_id, application_id, version_id)
//     and every rule's PolicyDigest and BindingDigest via FrozenSnapshot.Verify;
//   - enforces a strict flat key allowlist on `sql_configuration` (no unknown
//     keys or nested maps that could traverse into a foreign project's vault);
//   - verifies CurrentFrozenConfigurationMarker, configuration_type=="sql", and
//     configuration_project_id == claimed projectID;
//   - requires a sealed vault secret reference on `password` and unsecrets
//     strictly that `password` field (never host, username, or metadata);
//   - strips CurrentFrozenConfigurationMarker and validates + zeroes the
//     materialized credential before returning to the Worker.
func (m *CurrentConfigurationsMaterializer) materializeDBActionSnapshot(
	ctx context.Context,
	projectID objectids.ProjectID,
	application map[string]any,
	version map[string]any,
	walker *currentFrozenConfigurationWalker,
) error {
	rawSnapshot, exists := version["db_action_snapshot"]
	if !exists || rawSnapshot == nil {
		return nil
	}
	snapshotMap, ok := rawSnapshot.(map[string]any)
	if !ok || snapshotMap == nil {
		return errInvalidCurrentFrozenConfiguration
	}
	appID, ok := clientJSONID[objectids.ApplicationID](application["id"])
	if !ok {
		return errInvalidCurrentFrozenConfiguration
	}
	versionID, ok := clientJSONID[objectids.ApplicationVersionID](application["version_id"])
	if !ok {
		return errInvalidCurrentFrozenConfiguration
	}
	if nestedVersionID, exists := version["id"]; exists && nestedVersionID != nil {
		parsedNested, nestedOK := clientJSONID[objectids.ApplicationVersionID](nestedVersionID)
		if !nestedOK || parsedNested != versionID {
			return errInvalidCurrentFrozenConfiguration
		}
	}

	// Re-encode and strictly decode the snapshot envelope so FrozenSnapshot.Verify
	// validates schema_version, project_id, application_id, version_id, unique
	// valid rule names, PolicyDigest (across every policy field), and BindingDigest.
	snapshotBytes, err := json.Marshal(snapshotMap)
	if err != nil {
		return errInvalidCurrentFrozenConfiguration
	}
	var decoded dbaction.FrozenSnapshot
	decoder := json.NewDecoder(bytes.NewReader(snapshotBytes))
	decoder.DisallowUnknownFields()
	decoder.UseNumber()
	if err := decoder.Decode(&decoded); err != nil {
		return errInvalidCurrentFrozenConfiguration
	}
	if err := decoded.Verify(projectID, appID, versionID); err != nil {
		return errInvalidCurrentFrozenConfiguration
	}

	rawRules, ok := snapshotMap["rules"].([]any)
	if !ok || len(rawRules) != len(decoded.Rules) {
		return errInvalidCurrentFrozenConfiguration
	}
	for i, rawRule := range rawRules {
		ruleMap, ok := rawRule.(map[string]any)
		if !ok || ruleMap == nil {
			return errInvalidCurrentFrozenConfiguration
		}
		sqlCfg, ok := ruleMap["sql_configuration"].(map[string]any)
		if !ok || sqlCfg == nil || !validFlatDBSnapshotSQLConfig(sqlCfg) {
			return errInvalidCurrentFrozenConfiguration
		}
		ownerProjectID, marked, err := currentFrozenConfigurationOwner(sqlCfg)
		if err != nil || !marked || ownerProjectID != projectID {
			return errInvalidCurrentFrozenConfiguration
		}
		if cfgType, _ := sqlCfg["configuration_type"].(string); cfgType != "sql" {
			return errInvalidCurrentFrozenConfiguration
		}
		sealedReference, ok := sqlCfg["password"].(string)
		if !ok || !configurationapp.IsCurrentSecretReference(sealedReference) || len(sealedReference) > dbaction.MaxSQLPasswordBytes {
			return errInvalidCurrentFrozenConfiguration
		}
		if walker.configurations >= maxCurrentFrozenConfigurationScopes {
			return errInvalidCurrentFrozenConfiguration
		}
		if err := walker.visit(ctx, 0); err != nil {
			return err
		}
		walker.configurations++
		unsecretedPasswordMap, err := m.unsecreter.Unsecret(secrethosts.ForSettings(ctx, "sql", sqlCfg), ownerProjectID, map[string]any{"password": sealedReference})
		if err != nil {
			return err
		}
		materialized := make(map[string]any, len(sqlCfg))
		for k, v := range sqlCfg {
			if k == configurationapp.CurrentFrozenConfigurationMarker {
				continue
			}
			materialized[k] = v
		}
		materialized["password"] = unsecretedPasswordMap["password"]
		cred, err := dbaction.ParseMaterializedSQLCredential(decoded.Rules[i].Dialect, materialized)
		if err != nil {
			return errInvalidCurrentFrozenConfiguration
		}
		cred.Zero()
		ruleMap["sql_configuration"] = materialized
		rawRules[i] = ruleMap
	}
	snapshotMap["rules"] = rawRules
	version["db_action_snapshot"] = snapshotMap
	return nil
}

func validFlatDBSnapshotSQLConfig(cfg map[string]any) bool {
	if len(cfg) == 0 || len(cfg) > 9 {
		return false
	}
	for k, v := range cfg {
		switch k {
		case configurationapp.CurrentFrozenConfigurationMarker,
			"configuration_uuid", "configuration_project_id", "configuration_type",
			"host", "port", "username", "password", "dialect":
		default:
			return false
		}
		switch v.(type) {
		case nil, bool, string, int, int32, int64, float64, json.Number:
		default:
			return false
		}
	}
	return true
}

// materializeDelegatedCredentials resolves a fan-out wake's
// mcp_token_references (FU-250) through the one release path, for the live
// claim's project and actor, and projects each token into mcp_tokens under
// its resource. The references never leave Main. A grant that no longer
// resolves (revoked, expired, another actor's) is dropped: the Worker then
// ends that branch typed (graph.fanout.credential_unavailable) and never
// resumes it "authorized". A malformed reference refuses the content.
func (m *CurrentConfigurationsMaterializer) materializeDelegatedCredentials(
	ctx context.Context, projectID objectids.ProjectID, actorID objectids.UserID, request *runtimev1.AgentExecutionInputV1, maxBytes int64,
) error {
	references := request.GetMcpTokenReferences()
	if len(references) == 0 {
		return nil
	}
	if m.toolkitTokens == nil || len(references) > maxDelegatedCredentialReferences {
		return ErrContentRejected
	}
	tokens, err := decodeCurrentMaterializationObject(request.GetMcpTokens())
	if err != nil {
		return ErrContentRejected
	}
	for _, reference := range references {
		toolkitID, toolkitOK := guidCurrentMaterialization[objectids.ToolkitID](reference.GetToolkitId())
		if !toolkitOK || reference.GetRevision() == 0 ||
			reference.GetRevision() > math.MaxInt64 || reference.GetReference() == "" {
			return ErrContentRejected
		}
		resource := reference.GetResource()
		if _, duplicate := tokens[resource]; duplicate {
			return ErrContentRejected
		}
		binding := mcpoauth.TokenBinding{ProjectID: projectID, ActorID: actorID, ToolkitID: toolkitID, Resource: resource}
		projected, err := m.resolveMCPTokenReference(ctx, binding, reference.GetReference(), int64(reference.GetRevision()))
		if errors.Is(err, mcpoauth.ErrTokenUnavailable) {
			continue
		}
		if err != nil {
			return currentMaterializationError(ctx, err)
		}
		tokens[resource] = projected
	}
	encoded, err := encodeCurrentMaterializationObject(tokens, maxBytes)
	if err != nil {
		return err
	}
	request.McpTokens = encoded
	request.McpTokenReferences = nil
	return nil
}

func (m *CurrentConfigurationsMaterializer) materializeCurrentAgentTools(
	ctx context.Context,
	projectID objectids.ProjectID,
	actorID objectids.UserID,
	tools []any,
	walker *currentFrozenConfigurationWalker,
) error {
	if walker == nil {
		return errInvalidCurrentFrozenConfiguration
	}
	for index, value := range tools {
		tool, ok := value.(map[string]any)
		if !ok {
			return errInvalidCurrentFrozenConfiguration
		}
		settings, ok := tool["settings"].(map[string]any)
		if !ok || settings == nil {
			return errInvalidCurrentFrozenConfiguration
		}
		// #4028: a toolkit the freeze left out (its credential is gone) has
		// nothing to redeem; the worker names it on the turn's notice.
		if _, leftOut := tool[agentexecutionapp.FrozenToolkitUnavailableReasonKey]; leftOut {
			continue
		}
		toolkitType, ok := tool["type"].(string)
		if !ok || toolkitType == "" || len(toolkitType) > configurationapp.MaxCurrentToolkitSettingsIdentifier ||
			strings.ContainsAny(toolkitType, "\x00\r\n") {
			return errInvalidCurrentFrozenConfiguration
		}
		var materialized map[string]any
		var err error
		if toolkitType == "mcp_config" || strings.HasPrefix(toolkitType, "mcp_") {
			if m.prebuilt == nil {
				return errInvalidCurrentFrozenConfiguration
			}
			catalogueCtx, err := m.withCatalogueDestinations(ctx, toolkitType, settings)
			if err != nil {
				return err
			}
			materialized, ok, err = m.prebuilt.ResolveCurrentAgentPrebuiltMCP(
				ctx,
				projectID,
				actorID,
				toolkitType,
				settings,
				func(admitted map[string]any) (map[string]any, error) {
					return walker.materializeOwnedMap(secrethosts.ForSettings(catalogueCtx, toolkitType, admitted), projectID, admitted, 0, true)
				},
			)
			if err != nil {
				return err
			}
			if !ok || materialized == nil {
				return errInvalidCurrentFrozenConfiguration
			}
		} else if toolkitType == "mcp" {
			materialized, err = m.materializeMCPSettings(ctx, projectID, settings, walker)
			if err != nil {
				return err
			}
		} else {
			materialized, err = walker.materializeOwnedMap(secrethosts.ForSettings(ctx, toolkitType, settings), projectID, settings, 0, true)
			if err != nil {
				return err
			}
		}
		tool["settings"] = materialized
		tools[index] = tool
	}
	return nil
}

func (m *CurrentConfigurationsMaterializer) materializeToolkit(
	ctx context.Context,
	projectID objectids.ProjectID,
	source []byte,
	maxBytes int64,
) ([]byte, error) {
	toolkit, err := decodeCurrentMaterializationObject(source)
	if err != nil {
		return nil, ErrContentRejected
	}
	if _, ok := toolkit["settings"].(map[string]any); !ok {
		return nil, ErrContentRejected
	}
	toolkitType, ok := toolkit["type"].(string)
	if !ok || toolkitType == "" || len(toolkitType) > configurationapp.MaxCurrentToolkitSettingsIdentifier ||
		strings.ContainsAny(toolkitType, "\x00\r\n") {
		return nil, ErrContentRejected
	}

	walker := currentFrozenConfigurationWalker{unsecreter: m.unsecreter}
	var headers any
	settings, _ := toolkit["settings"].(map[string]any)
	_, hasHeaders := settings[mcpHeadersSetting]
	mcpHeaders := isCurrentMCPToolkitType(toolkitType) && hasHeaders
	if mcpHeaders {
		// #4088: the headers are redeemed from the project vault only.
		headers = settings[mcpHeadersSetting]
		settings = maps.Clone(settings)
		delete(settings, mcpHeadersSetting)
		toolkit = maps.Clone(toolkit)
		toolkit["settings"] = settings
	}
	settingsCtx, err := m.withCatalogueDestinations(ctx, toolkitType, settings)
	if err != nil {
		return nil, currentMaterializationError(ctx, err)
	}
	materialized, err := walker.materializeOwnedMap(secrethosts.ForSettings(settingsCtx, toolkitType, settings), projectID, toolkit, 0, true)
	if err != nil {
		return nil, currentMaterializationError(ctx, err)
	}
	if mcpHeaders {
		materializedSettings, ok := materialized["settings"].(map[string]any)
		if !ok {
			return nil, ErrContentRejected
		}
		// The headers go to the address the expanded settings hold.
		resolved, err := m.projectOnlyHeaders(secrethosts.ForExpandedSettings(settingsCtx, toolkitType, settings, materializedSettings), projectID, headers)
		if err != nil {
			return nil, currentMaterializationError(ctx, err)
		}
		materializedSettings[mcpHeadersSetting] = resolved
	}
	return encodeCurrentMaterializationObject(materialized, maxBytes)
}

// currentFrozenConfigurationWalker masks nested configuration scopes while a
// parent object is unsecreted. That prevents an unresolved reference owned by
// one configuration from accidentally falling through to another project's
// vault. The masked subtree is independently materialized through the project
// identity frozen into its configuration metadata and then restored.
type currentFrozenConfigurationWalker struct {
	unsecreter     configurationapp.CurrentExpansionUnsecreter
	nodes          int
	configurations int
}

type currentFrozenConfigurationRestore struct {
	replace     bool
	replacement any
	object      map[string]*currentFrozenConfigurationRestore
	array       map[int]*currentFrozenConfigurationRestore
}

func (w *currentFrozenConfigurationWalker) materializeOwnedMap(
	ctx context.Context,
	projectID objectids.ProjectID,
	object map[string]any,
	depth int,
	countRoot bool,
) (map[string]any, error) {
	if countRoot {
		if err := w.visit(ctx, depth); err != nil {
			return nil, err
		}
	}

	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	masked := make(map[string]any, len(object))
	restores := make(map[string]*currentFrozenConfigurationRestore)
	for _, key := range keys {
		value, restore, err := w.maskNestedConfigurations(ctx, object[key], depth+1)
		if err != nil {
			return nil, err
		}
		masked[key] = value
		if restore != nil {
			restores[key] = restore
		}
	}

	unsecreted, err := w.unsecreter.Unsecret(ctx, projectID, masked)
	if err != nil {
		return nil, err
	}
	if unsecreted == nil {
		return nil, errInvalidCurrentFrozenConfiguration
	}
	for key, restore := range restores {
		value, exists := unsecreted[key]
		if !exists {
			return nil, errInvalidCurrentFrozenConfiguration
		}
		value, err = restore.apply(value)
		if err != nil {
			return nil, err
		}
		unsecreted[key] = value
	}
	return unsecreted, nil
}

func (w *currentFrozenConfigurationWalker) maskNestedConfigurations(
	ctx context.Context,
	value any,
	depth int,
) (any, *currentFrozenConfigurationRestore, error) {
	if err := w.visit(ctx, depth); err != nil {
		return nil, nil, err
	}

	switch value := value.(type) {
	case map[string]any:
		projectID, configuration, err := currentFrozenConfigurationOwner(value)
		if err != nil {
			return nil, nil, err
		}
		if configuration {
			if w.configurations >= maxCurrentFrozenConfigurationScopes {
				return nil, nil, errInvalidCurrentFrozenConfiguration
			}
			w.configurations++
			nestedCtx := ctx
			if nestedType, _ := value["configuration_type"].(string); nestedType != "" {
				nestedCtx = secrethosts.WithType(ctx, nestedType)
			}
			materialized, err := w.materializeOwnedMap(nestedCtx, projectID, value, depth, false)
			if err != nil {
				return nil, nil, err
			}
			delete(materialized, configurationapp.CurrentFrozenConfigurationMarker)
			return nil, &currentFrozenConfigurationRestore{
				replace:     true,
				replacement: materialized,
			}, nil
		}

		keys := make([]string, 0, len(value))
		for key := range value {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		masked := make(map[string]any, len(value))
		restores := make(map[string]*currentFrozenConfigurationRestore)
		for _, key := range keys {
			child, restore, err := w.maskNestedConfigurations(ctx, value[key], depth+1)
			if err != nil {
				return nil, nil, err
			}
			masked[key] = child
			if restore != nil {
				restores[key] = restore
			}
		}
		if len(restores) == 0 {
			return masked, nil, nil
		}
		return masked, &currentFrozenConfigurationRestore{object: restores}, nil
	case []any:
		masked := make([]any, len(value))
		restores := make(map[int]*currentFrozenConfigurationRestore)
		for index := range value {
			child, restore, err := w.maskNestedConfigurations(ctx, value[index], depth+1)
			if err != nil {
				return nil, nil, err
			}
			masked[index] = child
			if restore != nil {
				restores[index] = restore
			}
		}
		if len(restores) == 0 {
			return masked, nil, nil
		}
		return masked, &currentFrozenConfigurationRestore{array: restores}, nil
	case string, json.Number, nil, bool:
		return value, nil, nil
	default:
		return nil, nil, errInvalidCurrentFrozenConfiguration
	}
}

func (w *currentFrozenConfigurationWalker) visit(ctx context.Context, depth int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if depth > configurationapp.MaxCurrentToolkitSettingsDepth ||
		w.nodes >= configurationapp.MaxCurrentToolkitSettingsNodes {
		return errInvalidCurrentFrozenConfiguration
	}
	w.nodes++
	return nil
}

func (r *currentFrozenConfigurationRestore) apply(value any) (any, error) {
	if r == nil {
		return value, nil
	}
	if r.replace {
		return r.replacement, nil
	}
	if len(r.object) != 0 {
		object, ok := value.(map[string]any)
		if !ok {
			return nil, errInvalidCurrentFrozenConfiguration
		}
		for key, restore := range r.object {
			child, exists := object[key]
			if !exists {
				return nil, errInvalidCurrentFrozenConfiguration
			}
			child, err := restore.apply(child)
			if err != nil {
				return nil, err
			}
			object[key] = child
		}
		return object, nil
	}
	if len(r.array) != 0 {
		array, ok := value.([]any)
		if !ok {
			return nil, errInvalidCurrentFrozenConfiguration
		}
		for index, restore := range r.array {
			if index < 0 || index >= len(array) {
				return nil, errInvalidCurrentFrozenConfiguration
			}
			child, err := restore.apply(array[index])
			if err != nil {
				return nil, err
			}
			array[index] = child
		}
		return array, nil
	}
	return value, nil
}

func currentFrozenConfigurationOwner(object map[string]any) (objectids.ProjectID, bool, error) {
	marker, hasMarker := object[configurationapp.CurrentFrozenConfigurationMarker]
	uuid, hasUUID := object["configuration_uuid"]
	projectID, hasProjectID := object["configuration_project_id"]
	configurationType, hasType := object["configuration_type"]
	if !hasMarker {
		if hasProjectID || (hasUUID && hasType) {
			return objectids.ProjectID{}, false, errInvalidCurrentFrozenConfiguration
		}
		return objectids.ProjectID{}, false, nil
	}
	marked, markerOK := marker.(bool)
	if !markerOK || !marked || !hasUUID || !hasProjectID || !hasType {
		return objectids.ProjectID{}, false, errInvalidCurrentFrozenConfiguration
	}
	uuidString, uuidOK := uuid.(string)
	typeString, typeOK := configurationType.(string)
	if !uuidOK || uuidString == "" || len(uuidString) > configurationapp.MaxCurrentToolkitSettingsIdentifier ||
		strings.ContainsAny(uuidString, "\x00\r\n") ||
		!typeOK || typeString == "" || len(typeString) > configurationapp.MaxCurrentToolkitSettingsIdentifier ||
		strings.ContainsAny(typeString, "\x00\r\n") {
		return objectids.ProjectID{}, false, errInvalidCurrentFrozenConfiguration
	}
	parsed, ok := currentFrozenConfigurationProjectID(projectID)
	if !ok {
		return objectids.ProjectID{}, false, errInvalidCurrentFrozenConfiguration
	}
	return parsed, true, nil
}

func currentFrozenConfigurationProjectID(value any) (objectids.ProjectID, bool) {
	return clientJSONID[objectids.ProjectID](value)
}

func (m *CurrentConfigurationsMaterializer) materializeProjectObject(
	ctx context.Context,
	projectID objectids.ProjectID,
	source []byte,
	maxBytes int64,
) ([]byte, error) {
	object, err := decodeCurrentMaterializationObject(source)
	if err != nil {
		return nil, ErrContentRejected
	}
	materialized, err := m.unsecreter.Unsecret(ctx, projectID, object)
	if err != nil {
		return nil, currentMaterializationError(ctx, err)
	}
	return encodeCurrentMaterializationObject(materialized, maxBytes)
}

func decodeCurrentMaterializationObject(source []byte) (map[string]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(source))
	decoder.UseNumber()
	var object map[string]any
	if err := decoder.Decode(&object); err != nil || object == nil {
		return nil, ErrContentRejected
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, ErrContentRejected
	}
	return object, nil
}

func decodeCurrentMaterializationArray(source []byte) ([]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(source))
	decoder.UseNumber()
	var array []any
	if err := decoder.Decode(&array); err != nil || array == nil {
		return nil, ErrContentRejected
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, ErrContentRejected
	}
	return array, nil
}

func encodeCurrentMaterializationObject(object map[string]any, maxBytes int64) ([]byte, error) {
	encoded, err := json.Marshal(object)
	if err != nil || len(encoded) == 0 || int64(len(encoded)) > maxBytes {
		clearContentBytes(encoded)
		return nil, ErrContentRejected
	}
	return encoded, nil
}

func encodeCurrentMaterializationArray(array []any, maxBytes int64) ([]byte, error) {
	encoded, err := json.Marshal(array)
	if err != nil || len(encoded) == 0 || int64(len(encoded)) > maxBytes {
		clearContentBytes(encoded)
		return nil, ErrContentRejected
	}
	return encoded, nil
}

func validCurrentMaterializationString(source []byte) bool {
	decoder := json.NewDecoder(bytes.NewReader(source))
	var value string
	if err := decoder.Decode(&value); err != nil || value == "" {
		return false
	}
	var trailing any
	return errors.Is(decoder.Decode(&trailing), io.EOF)
}

// guidCurrentMaterialization reads an id from the claim of an authorization:
// the canonical text of a GUID.
func guidCurrentMaterialization[T ~[16]byte](value string) (T, bool) {
	return objectids.Param[T](value)
}

func currentMaterializationError(ctx context.Context, err error) error {
	if contextErr := ctx.Err(); contextErr != nil {
		return contextErr
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	// A reference that a list of allowed hosts refuses keeps its message: it
	// names the secret and the host, never a value.
	var refusal *secrethosts.Refusal
	if errors.As(err, &refusal) {
		return fmt.Errorf("%w: %w", ErrContentRejected, refusal)
	}
	if errors.Is(err, configurationapp.ErrInvalidCurrentExpansion) ||
		errors.Is(err, configurationapp.ErrCurrentExpansionNotFound) ||
		errors.Is(err, configurationapp.ErrCurrentExpansionRecursion) ||
		errors.Is(err, configurationapp.ErrCurrentExpansionForbidden) ||
		errors.Is(err, configurationapp.ErrInvalidCurrentToolkitSettings) ||
		errors.Is(err, configurationapp.ErrCurrentToolkitSettingsValidation) ||
		errors.Is(err, ErrCurrentUnsecretRejected) ||
		errors.Is(err, errInvalidCurrentFrozenConfiguration) {
		return ErrContentRejected
	}
	return ErrContentUnavailable
}

var _ ContentMaterializer = (*CurrentConfigurationsMaterializer)(nil)

// MaterializeCurrentApplicationVersion redeems a child's frozen settings only
// after RuntimeApplicationVersionService has authorized its parent claim.
func (m *CurrentConfigurationsMaterializer) MaterializeCurrentApplicationVersion(
	ctx context.Context,
	projectID objectids.ProjectID, actorID objectids.UserID,
	applicationID objectids.ApplicationID, versionID objectids.ApplicationVersionID,
	source json.RawMessage,
) (json.RawMessage, error) {
	if m == nil || !projectID.Valid() || !actorID.Valid() || !applicationID.Valid() || !versionID.Valid() || ctx == nil {
		return nil, ErrContentRejected
	}
	version, err := decodeCurrentMaterializationObject(source)
	if err != nil {
		return nil, ErrContentRejected
	}
	tools, ok := version["tools"].([]any)
	if !ok {
		return nil, ErrContentRejected
	}
	walker := currentFrozenConfigurationWalker{unsecreter: m.unsecreter}
	if err := m.materializeCurrentAgentTools(ctx, projectID, actorID, tools, &walker); err != nil {
		return nil, ErrContentRejected
	}
	if err := m.materializeDBActionSnapshot(
		ctx,
		projectID,
		map[string]any{"id": applicationID.String(), "version_id": versionID.String()},
		version,
		&walker,
	); err != nil {
		return nil, currentMaterializationError(ctx, err)
	}
	result, err := json.Marshal(version)
	if err != nil || len(result) > maxRuntimeApplicationVersionResponseBytes {
		return nil, ErrContentRejected
	}
	return result, nil
}
