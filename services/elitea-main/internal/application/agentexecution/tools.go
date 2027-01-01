package agentexecution

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"io"
	"log/slog"
	"maps"
	"math"
	"strings"
	"unicode/utf8"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/connectorapproval"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/guardrails"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/indexcatalog"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/mcpregistry"
)

const (
	currentMaxNestedSkillApplications = 25
	currentMaxNestedSkills            = 512
	currentMaxNestedSkillIconBytes    = 16 * 1024
	currentNestedSkillRegistryField   = "nested_skill_registry"
)

// CurrentApplicationVersionFreezer converts the current saved application
// version into one immutable admission snapshot. Implementations must keep
// secret references sealed; plaintext is redeemed only after a worker claim.
type CurrentApplicationVersionFreezer interface {
	FreezeCurrentApplicationVersion(
		context.Context,
		CurrentApplicationVersionFreezeRequest,
	) (json.RawMessage, error)
}

// CurrentApplicationVersionFallbackFreezer returns an out-of-band boolean
// reporting whether the root agent's retired model fell back to an authorized
// catalog model, avoiding synthetic wire fields in frozen version JSON.
type CurrentApplicationVersionFallbackFreezer interface {
	FreezeCurrentApplicationVersionWithFallback(
		context.Context,
		CurrentApplicationVersionFreezeRequest,
	) (json.RawMessage, bool, error)
}

type CurrentApplicationVersionFreezeRequest struct {
	ProjectID      objectids.ProjectID
	ActorUserID    objectids.UserID
	VersionDetails json.RawMessage
	InternalTools  json.RawMessage
	// SummaryLLMSettings comes from the resolved context strategy. A saved
	// version cannot supply the authorized summary_model snapshot itself.
	SummaryLLMSettings map[string]any
	// DefaultSummaryLLMSettings carries the actor's current Settings -> Memory
	// default_summarization model, checked before the low-tier shared default
	// when the conversation's snapshotted summary model has been retired.
	DefaultSummaryLLMSettings map[string]any
	// GovernedRun is a run admitted under the governed credential profile
	// (one that carries a security context): the connector catalogue holds
	// it to approved_only whatever the platform mode, exactly as the
	// command gate does for its worker command (governedRun =
	// SecurityContextRef != nil), so the freeze pins what the gate checks.
	GovernedRun bool
	// ContinuationScope (ContinuationScope()) is set on a continuation: the
	// run is governed when its scope carries a governed pin.
	ContinuationScope string
	// ParentExecutionID is set on a nested child freeze: the child is
	// governed when its parent execution is.
	ParentExecutionID string
	// Delegated is a freeze of an agent another agent calls (a nested saved
	// agent, a desktop agent's cloud child turn): Project Context reaches
	// only the agent the person talks to (#3572, ELITEA-0952), so the freeze
	// adds no project_context snapshot.
	Delegated bool
	// ModelOfCaller is a freeze of an agent that always runs on the model of
	// its caller (a toolkit that a chat starts, ADR-0080): no model is
	// resolved, so a project without a default model can run it too.
	ModelOfCaller bool
}

type CurrentAgentToolkitNameRequest struct {
	ProjectID   objectids.ProjectID
	UserID      objectids.UserID
	ToolkitType string
	StoredName  *string
	Settings    map[string]any
}

type CurrentAgentToolkitNameResolver interface {
	ResolveCurrentAgentToolkitName(
		context.Context,
		CurrentAgentToolkitNameRequest,
	) (string, error)
}

type CurrentAgentToolkitSettingsResolver interface {
	Resolve(
		context.Context,
		configurationapp.CurrentToolkitSettingsRequest,
	) (map[string]any, error)
}

type CurrentAgentModelCatalog interface {
	Get(
		context.Context,
		configurationapp.CurrentModelCatalogQuery,
	) (configurationapp.CurrentModelCatalogResponse, error)
}

type CurrentApplicationToolSnapshotService struct {
	settings        CurrentAgentToolkitSettingsResolver
	names           CurrentAgentToolkitNameResolver
	models          CurrentAgentModelCatalog
	guardrails      CurrentAgentGuardrailResolver
	projectContext  CurrentProjectContextResolver
	publicProjectID objectids.ProjectID
	// indexes freezes a toolkit's index catalog into the frozen tool object
	// (ADR-0030 I1). nil on the Python indexing path, where the key is not
	// written and the SDK worker serves the index tools.
	indexes CurrentAgentIndexCatalogResolver
	// connectors is the connector catalogue gate (ADR-0044 decision 1,
	// #1501). nil is the open mode.
	connectors CurrentAgentConnectorGate
	// governance answers whether the run being frozen is governed when the
	// request alone cannot say (a continuation, a nested child). nil: only
	// the process profile and request.GovernedRun govern.
	governance CurrentAgentRunGovernance
	// skillTrust says whether each attached skill version's text is the
	// project's own (#3966). nil: the freeze states no trust, and the worker
	// reads a versioned skill as untrusted.
	skillTrust CurrentSkillVersionTrustResolver
	// webTypes says whether the platform and a project allow the `web`
	// toolkit type, which the Web search module is made of. nil: no filter.
	webTypes CurrentWebToolkitTypeGate
}

// CurrentAgentRunGovernance answers whether a run carries the governed
// credential profile: a continuation inherits its scope's governed pin, a
// nested child its parent execution's security context, even on a process
// that now runs the legacy profile. It is the same fact the command gate
// reads as SecurityContextRef != nil.
type CurrentAgentRunGovernance interface {
	GovernedContinuationScope(ctx context.Context, scope string) (bool, error)
	GovernedExecution(ctx context.Context, executionID string) (bool, error)
}

// WithRunGovernance makes the freeze ask whether a continuation or a nested
// child is governed.
func (service *CurrentApplicationToolSnapshotService) WithRunGovernance(
	governance CurrentAgentRunGovernance,
) *CurrentApplicationToolSnapshotService {
	service.governance = governance
	return service
}

// WithSkillTrust makes the freeze state the trust of every skill the version
// attaches (#3966).
func (service *CurrentApplicationToolSnapshotService) WithSkillTrust(
	resolver CurrentSkillVersionTrustResolver,
) *CurrentApplicationToolSnapshotService {
	service.skillTrust = resolver
	return service
}

// ContinuationScope names the logical run a continuation resumes: the scope
// its admission pin is written and inherited under.
func ContinuationScope(conversationUUID, responseMessageID string) string {
	if conversationUUID == "" || responseMessageID == "" {
		return ""
	}
	return "agent-response:" + conversationUUID + ":" + responseMessageID
}

// governedRun decides whether the run being frozen is governed. An
// unreadable answer is an error: an unknown governance is not "legacy".
func (service *CurrentApplicationToolSnapshotService) governedRun(
	ctx context.Context,
	request CurrentApplicationVersionFreezeRequest,
) (bool, error) {
	if request.GovernedRun || service.governance == nil {
		return request.GovernedRun, nil
	}
	if request.ParentExecutionID != "" {
		governed, err := service.governance.GovernedExecution(ctx, request.ParentExecutionID)
		if err != nil || governed {
			return governed, err
		}
	}
	if request.ContinuationScope != "" {
		return service.governance.GovernedContinuationScope(ctx, request.ContinuationScope)
	}
	return false, nil
}

// CurrentAgentConnectorGate answers one project's connector catalogue view
// (connectorapproval.Gate). Under approved_only the freeze drops a toolkit
// whose connector the project may not use, and writes an approved custom MCP
// server's pinned tools into its frozen settings.
type CurrentAgentConnectorGate interface {
	ForProject(ctx context.Context, projectID objectids.ProjectID, governedRun bool) (connectorapproval.View, error)
}

// WithConnectorGate makes the freeze apply the connector catalogue.
func (service *CurrentApplicationToolSnapshotService) WithConnectorGate(
	gate CurrentAgentConnectorGate,
) *CurrentApplicationToolSnapshotService {
	service.connectors = gate
	return service
}

// CurrentAgentIndexCatalogResolver lists the searchable indexes of the
// freeze's indexing toolkits from the index registry, in one read
// (ELITEA_INDEXING_RUNTIME=rust). Every toolkit asked for is a key of the
// answer; a toolkit with no indexes maps to an empty catalog.
type CurrentAgentIndexCatalogResolver interface {
	ToolkitIndexCatalogs(ctx context.Context, projectID objectids.ProjectID, toolkitIDs []objectids.ToolkitID) (map[objectids.ToolkitID][]map[string]any, error)
}

// WithIndexCatalog makes the freezer write each I1 indexing toolkit's index
// catalog next to its settings (ADR-0030 I1). Without it no `indexes` key is
// written, which is the Python indexing path.
func (service *CurrentApplicationToolSnapshotService) WithIndexCatalog(
	resolver CurrentAgentIndexCatalogResolver,
) *CurrentApplicationToolSnapshotService {
	service.indexes = resolver
	return service
}

// CurrentAgentGuardrailResolver supplies the live toolkit guardrails policy.
//
// It is a REQUIRED dependency, not an option, and the constructor refuses a nil
// one. This is the freeze: the one point at which a blocked toolkit is removed
// from an execution that a saved agent version still names. A service
// constructed without a policy source would enforce nothing and look exactly
// like one whose operator had configured nothing — the shape of defect this
// codebase has shipped before with a nil principal validator at the composition
// root (#301/#314/#370). Making it required means a composition root that forgot
// it fails to build the service rather than silently running unguarded.
type CurrentAgentGuardrailResolver interface {
	ResolveCurrentAgentGuardrails(ctx context.Context) (guardrails.Policy, error)
}

func NewCurrentApplicationToolSnapshotService(
	settings CurrentAgentToolkitSettingsResolver,
	names CurrentAgentToolkitNameResolver,
	models CurrentAgentModelCatalog,
	guardrailPolicies CurrentAgentGuardrailResolver,
	projectContext CurrentProjectContextResolver,
	publicProjectID objectids.ProjectID,
) (*CurrentApplicationToolSnapshotService, error) {
	if settings == nil || names == nil || models == nil || guardrailPolicies == nil || projectContext == nil || !publicProjectID.Valid() {
		return nil, errors.New("current agent toolkit snapshot dependencies are required")
	}
	return &CurrentApplicationToolSnapshotService{
		settings: settings, names: names, models: models,
		guardrails: guardrailPolicies, projectContext: projectContext, publicProjectID: publicProjectID,
	}, nil
}

// FreezeCurrentApplicationVersion preserves the current generic toolkit shape,
// applies the current per-agent selected_tools restriction, and freezes every
// Configurations reference through the same resolver used by indexing. Toolkit
// behavior remains SDK-owned; this service contains no provider-specific code.
func (service *CurrentApplicationToolSnapshotService) FreezeCurrentApplicationVersion(
	ctx context.Context,
	request CurrentApplicationVersionFreezeRequest,
) (json.RawMessage, error) {
	encoded, _, err := service.FreezeCurrentApplicationVersionWithFallback(ctx, request)
	return encoded, err
}

// FreezeCurrentApplicationVersionWithFallback freezes the application version
// and reports out-of-band whether the root model fell back to a replacement
// catalog entry.
func (service *CurrentApplicationToolSnapshotService) FreezeCurrentApplicationVersionWithFallback(
	ctx context.Context,
	request CurrentApplicationVersionFreezeRequest,
) (json.RawMessage, bool, error) {
	if service == nil || service.settings == nil || service.names == nil || service.models == nil ||
		service.guardrails == nil || service.projectContext == nil ||
		!service.publicProjectID.Valid() || ctx == nil ||
		!request.ProjectID.Valid() || !request.ActorUserID.Valid() ||
		!validJSONObject(request.VersionDetails) {
		return nil, false, unsupportedStart("freeze dependencies or request identity are invalid")
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}

	version, err := decodeCurrentApplicationVersion(request.VersionDetails)
	if err != nil {
		return nil, false, unsupportedStartBecause("version details are not one decodable JSON object", err)
	}
	if settings, ok := version["llm_settings"].(map[string]any); !ok || settings == nil {
		// Checked before the catalogue read, so a turn that can never run
		// says why and costs no catalogue round trip.
		return nil, false, unsupportedStartBecause("model resolution", UnsupportedStartRefused(RefusalInvalidLLMSettings))
	}
	fellBack := false
	if !request.ModelOfCaller {
		if fellBack, err = service.freezeCurrentModels(ctx, request, version); err != nil {
			return nil, false, err
		}
	}
	normalizeCurrentAgentRuntimeProfile(ctx, version, request.ProjectID)
	tools, ok := version["tools"].([]any)
	if !ok {
		return nil, false, unsupportedStart("version tools is not an array")
	}
	encoded, err := service.finishFreezeCurrentApplicationVersion(ctx, request, version, tools)
	if err != nil {
		return nil, false, err
	}
	return encoded, fellBack, nil
}

// freezeCurrentModels resolves the models of the version; it answers whether the
// root model fell back to a replacement catalog entry.
func (service *CurrentApplicationToolSnapshotService) freezeCurrentModels(
	ctx context.Context,
	request CurrentApplicationVersionFreezeRequest,
	version map[string]any,
) (bool, error) {
	// One catalogue read serves the agent's model, the summary model and
	// the sub-agent models (#1936): the three used to read it apiece.
	catalog, err := service.models.Get(ctx, configurationapp.CurrentModelCatalogQuery{
		Section: configurationapp.CurrentModelSectionLLM, ProjectID: request.ProjectID,
		PublicProjectID: service.publicProjectID, IncludeShared: true,
	})
	if err != nil {
		if contextErr := ctx.Err(); contextErr != nil {
			return false, contextErr
		}
		return false, unsupportedStartBecause("model resolution", err)
	}
	fellBack, err := service.resolveCurrentAgentModel(ctx, request.ProjectID, catalog, version)
	if err != nil {
		if contextErr := ctx.Err(); contextErr != nil {
			return false, contextErr
		}
		return false, unsupportedStartBecause("model resolution", err)
	}
	if err := service.freezeCurrentSummaryModel(request.ProjectID, catalog, request.SummaryLLMSettings, request.DefaultSummaryLLMSettings, version); err != nil {
		if contextErr := ctx.Err(); contextErr != nil {
			return false, contextErr
		}
		return false, unsupportedStartBecause("summary model resolution", err)
	}
	if err := service.freezeSubagentModels(request.ProjectID, catalog, request.InternalTools, version); err != nil {
		return false, unsupportedStartBecause("sub-agent model resolution", err)
	}
	return fellBack, nil
}

func (service *CurrentApplicationToolSnapshotService) finishFreezeCurrentApplicationVersion(
	ctx context.Context,
	request CurrentApplicationVersionFreezeRequest,
	version map[string]any,
	tools []any,
) (json.RawMessage, error) {

	// The guardrails policy is resolved ONCE, before the walk, and a failed read
	// fails the whole freeze.
	//
	// Every other reader of this policy degrades permissively, because refusing
	// to render a catalogue over one unreadable row would take the product down
	// to enforce a policy that is usually empty. This reader must not: it is the
	// only place a blocked toolkit is removed from an execution that a saved
	// agent version still names, so "we could not read the policy" and "there is
	// no policy" have opposite consequences here. Running unguarded because a
	// row would not load is how a blocked tool executes.
	policy, err := service.guardrails.ResolveCurrentAgentGuardrails(ctx)
	if err != nil {
		if contextErr := ctx.Err(); contextErr != nil {
			return nil, contextErr
		}
		return nil, unsupportedStartBecause("guardrails policy resolution", err)
	}
	// The connector catalogue, resolved once like the guardrails, and like
	// them a failed read fails the freeze: an unreadable approval list is
	// not "everything approved".
	connectors := connectorapproval.View{}
	if service.connectors != nil {
		governed, governanceErr := service.governedRun(ctx, request)
		if governanceErr != nil {
			if contextErr := ctx.Err(); contextErr != nil {
				return nil, contextErr
			}
			return nil, unsupportedStartBecause("run governance resolution", governanceErr)
		}
		connectors, err = service.connectors.ForProject(ctx, request.ProjectID, governed)
		if err != nil {
			if contextErr := ctx.Err(); contextErr != nil {
				return nil, contextErr
			}
			return nil, unsupportedStartBecause("connector catalogue resolution", err)
		}
	}

	// Rebuilt rather than index-assigned: a blocked toolkit is DROPPED, which
	// changes the length.
	frozenTools := make([]any, 0, len(tools))
	// The I1 indexing toolkits whose catalog is frozen beside their settings
	// (ADR-0030 I1), by their position in frozenTools: resolved after the
	// loop in one registry read.
	var catalogToolkits []catalogToolkit
	for _, value := range tools {
		tool, ok := value.(map[string]any)
		if !ok {
			return nil, unsupportedStart("a tool entry is not an object")
		}
		toolType, ok := tool["type"].(string)
		if !ok || toolType == "" || len(toolType) > configurationapp.MaxCurrentToolkitSettingsIdentifier ||
			strings.ContainsAny(toolType, "\x00\r\n") {
			return nil, unsupportedStart("a tool entry has no usable type")
		}
		if toolType == "application" {
			var frozen map[string]any
			var ok bool
			if tool["id"] == nil {
				frozen, ok = freezeCurrentAdhocApplicationReference(
					tool,
					request.ProjectID,
					request.ActorUserID,
				)
			} else {
				frozen, ok = freezeCurrentStoredApplicationReference(tool, request.ProjectID)
			}
			if !ok {
				return nil, unsupportedStart("an application tool reference could not be frozen")
			}
			// Not guardrail-filtered. An `application` entry is a nested AGENT
			// reference, not a toolkit; its own tools are frozen by its own
			// freeze when it runs. Matching a blocked toolkit TYPE against it
			// would compare a policy about toolkits to an agent's name.
			frozenTools = append(frozenTools, frozen)
			continue
		}

		// A blocked toolkit type is dropped from the execution entirely.
		//
		// Dropped, not refused: an agent version saved before the block was
		// configured still names the toolkit, and failing the run would make one
		// administrator's guardrail break every agent that ever attached it.
		// Removing the tool is what "blocked" means — the agent runs, without it.
		if policy.ToolkitBlocked(toolType) {
			slog.WarnContext(ctx, "guardrails: dropped a blocked toolkit from an agent execution",
				"toolkit_type", toolType, "project_id", request.ProjectID)
			continue
		}
		if _, internal := mcpregistry.InternalBuilderForType(toolType); internal {
			tool["settings"] = map[string]any{"server_name": toolType}
			frozenTools = append(frozenTools, tool)
			continue
		}
		toolID, ok := jsonAnyID[objectids.ToolkitID](tool["id"])
		if !ok {
			return nil, unsupportedStart("a tool entry has no GUID id")
		}
		settings, ok := tool["settings"].(map[string]any)
		if !ok || settings == nil {
			return nil, unsupportedStart("a tool entry has no settings object")
		}
		frozen, err := service.settings.Resolve(
			ctx,
			configurationapp.CurrentToolkitSettingsRequest{
				ToolkitType: toolType,
				Settings:    settings,
				ProjectID:   request.ProjectID,
				UserID:      request.ActorUserID,
				Mode:        configurationapp.CurrentToolkitSettingsReferenceMode,
			},
		)
		if err != nil {
			if contextErr := ctx.Err(); contextErr != nil {
				return nil, contextErr
			}
			if errors.Is(err, configurationapp.ErrCurrentToolkitSchemaNotFound) {
				slog.WarnContext(ctx, "agent toolkit is unavailable in this runtime and was omitted from the execution snapshot",
					"event", "agent_toolkit_skipped",
					"reason_code", "toolkit_schema_unavailable",
					"toolkit_type", toolType,
					"toolkit_id", toolID,
					"project_id", request.ProjectID)
				continue
			}
			// #4028: a deleted or unshared credential leaves THIS toolkit
			// out, named on the turn's notice; the turn runs without it.
			if toolkitCredentialUnavailable(ctx, err) {
				entry, entryErr := service.unavailableToolkitEntry(ctx, request, tool, toolType, toolID, settings)
				if entryErr != nil {
					return nil, entryErr
				}
				frozenTools = append(frozenTools, entry)
				continue
			}
			return nil, unsupportedStartBecause("toolkit settings resolution", err)
		}
		// An unapproved connector is dropped under approved_only, as a
		// blocked toolkit is: an agent saved before the mode switched still
		// names it, and the agent runs without it. Judged on the RESOLVED
		// settings, the ones the worker dials: a configuration reference
		// can supply or replace the URL of a custom MCP toolkit.
		connector := connectors.Decide(toolType, frozen)
		if !connector.Allowed {
			slog.WarnContext(ctx, "connector catalogue: dropped an unapproved connector from an agent execution",
				"toolkit_type", toolType, "target_kind", string(connector.Kind), "project_id", request.ProjectID)
			continue
		}

		var storedName *string
		if name, exists := tool["name"]; exists && name != nil {
			text, ok := name.(string)
			if !ok {
				return nil, unsupportedStart("a tool entry name is not a string")
			}
			storedName = &text
		}
		toolkitName, err := service.names.ResolveCurrentAgentToolkitName(
			ctx,
			CurrentAgentToolkitNameRequest{
				ProjectID: request.ProjectID, UserID: request.ActorUserID,
				ToolkitType: toolType, StoredName: storedName, Settings: frozen,
			},
		)
		if err != nil {
			if contextErr := ctx.Err(); contextErr != nil {
				return nil, contextErr
			}
			return nil, unsupportedStartBecause("toolkit name resolution", err)
		}
		tool["id"] = toolID.String()
		tool["settings"] = withPinnedTools(connector,
			withoutBlockedSelectedTools(ctx, policy, toolType, toolkitName, frozen))
		tool["toolkit_name"] = toolkitName
		if service.indexes != nil && indexcatalog.Family(toolType) {
			catalogToolkits = append(catalogToolkits, catalogToolkit{position: len(frozenTools), toolkitID: toolID})
		}
		frozenTools = append(frozenTools, tool)
	}
	if err := service.freezeIndexCatalogs(ctx, request.ProjectID, frozenTools, catalogToolkits); err != nil {
		return nil, err
	}
	frozenTools, err = service.freezeWebSearchModule(ctx, request, version, frozenTools, policy, connectors)
	if err != nil {
		return nil, err
	}
	frozenTools, err = freezeCurrentInternalMCP(version, request.InternalTools, frozenTools, policy)
	if err != nil {
		return nil, err
	}
	version["tools"] = frozenTools
	if err := service.freezeCurrentInstructionSnapshots(ctx, request, version); err != nil {
		return nil, err
	}

	encoded, err := json.Marshal(version)
	if err != nil || !validJSONObject(encoded) || len(encoded) > executiondomain.MaxAgentExecutionInputBytes {
		return nil, unsupportedStart("the frozen version is unencodable or exceeds the admission size bound")
	}
	return encoded, nil
}

// catalogToolkit names one frozen I1 indexing toolkit awaiting its catalog.
type catalogToolkit struct {
	position  int
	toolkitID objectids.ToolkitID
}

// freezeIndexCatalogs writes each I1 indexing toolkit's index catalog beside
// its settings (ADR-0030 I1), from ONE registry read for the whole freeze.
//
// A registry that cannot answer does not fail the agent start (review round
// 2): every such toolkit is frozen with an EMPTY catalog, `[]`, and the
// failure is logged. `[]` is the one value that keeps the worker and Main
// in agreement — the key is present, so the worker knows this runtime
// serves the index tools (an absent key would hand them to the SDK worker,
// which serves nothing under the Rust indexing runtime), and it serves them
// over no indexes: list_indexes answers "No indexed collections", searches
// find nothing, remove_index finds no index. The agent runs with its other
// tools; the registry's outage is an operator's concern, not the user's
// failed turn.
func (service *CurrentApplicationToolSnapshotService) freezeIndexCatalogs(
	ctx context.Context,
	projectID objectids.ProjectID,
	frozenTools []any,
	toolkits []catalogToolkit,
) error {
	if len(toolkits) == 0 {
		return nil
	}
	toolkitIDs := make([]objectids.ToolkitID, 0, len(toolkits))
	for _, toolkit := range toolkits {
		toolkitIDs = append(toolkitIDs, toolkit.toolkitID)
	}
	catalogs, err := service.indexes.ToolkitIndexCatalogs(ctx, projectID, toolkitIDs)
	if err != nil {
		if contextErr := ctx.Err(); contextErr != nil {
			return contextErr
		}
		slog.WarnContext(ctx, "index catalog resolution failed; the indexing toolkits were frozen with an empty catalog",
			"event", "index_catalog_unavailable",
			"reason_code", "registry_unavailable",
			"project_id", projectID,
			"toolkit_ids", toolkitIDs,
			"err", err)
		catalogs = nil
	}
	for _, toolkit := range toolkits {
		tool, ok := frozenTools[toolkit.position].(map[string]any)
		if !ok {
			return unsupportedStart("a frozen indexing toolkit is not an object")
		}
		catalog, present := catalogs[toolkit.toolkitID]
		if !present || catalog == nil {
			catalog = []map[string]any{}
		}
		tool[indexcatalog.Key] = catalog
	}
	return nil
}

// freezeCurrentStoredApplicationReference preserves the current EliteATool
// application shape used by saved agents and pipelines. Application references
// contain identity only; they must never pass through the generic configuration
// resolver or carry provider credentials in their settings.
//
// The settings hold the agent and version ids and, on a link written since
// #4690, a third optional key, application_project_id: the project that owns
// the linked agent. A missing key means the project of the parent, so a link
// written before it exists reads the same. The key is validated here and is
// left out of the frozen copy when it names the project the run is in, which
// is what a missing key means: a worker that was built before the key existed
// refuses a reference with a third settings key, and the frozen copy of every
// same-project link (all that any write path produces) stays byte for byte
// what it was, so no digest of a frozen version changes. A key that names
// another project stays, because the run must not read it as the parent's.
func freezeCurrentStoredApplicationReference(tool map[string]any, project objectids.ProjectID) (map[string]any, bool) {
	toolID, validToolID := jsonAnyID[objectids.ToolkitID](tool["id"])
	name, validName := boundedCurrentAgentReferenceString(tool["name"], false)
	_, validDescription := optionalBoundedCurrentAgentReferenceString(tool["description"])
	authorID, validAuthorID := jsonAnyID[objectids.UserID](tool["author_id"])
	toolkitName, validToolkitName := boundedCurrentAgentReferenceString(tool["toolkit_name"], false)
	agentType, validAgentType := boundedCurrentAgentReferenceString(tool["agent_type"], false)
	createdAt, validCreatedAt := boundedCurrentAgentReferenceString(tool["created_at"], false)
	settings, validSettings := tool["settings"].(map[string]any)
	meta, validMeta := tool["meta"].(map[string]any)
	variables, validVariables := tool["variables"].([]any)
	isPinned, validPinned := tool["is_pinned"].(bool)
	if !validToolID || !validName || !validDescription || !validAuthorID ||
		!validToolkitName || toolkitName != name || !validAgentType || !validCreatedAt ||
		!validSettings || !validMeta || !validVariables || len(variables) != 0 ||
		!validPinned || isPinned || tool["author"] != nil || tool["online"] != nil ||
		tool["icon_meta"] != nil || tool["indexes_count"] != nil {
		return nil, false
	}
	applicationID, validApplicationID := jsonAnyID[objectids.ApplicationID](settings["application_id"])
	versionID, validVersionID := jsonAnyID[objectids.ApplicationVersionID](settings["application_version_id"])
	linkedProject, hasLinkedProject := settings[storedApplicationProjectKey]
	if !validApplicationID || !validVersionID || len(settings) != 2+boolInt(hasLinkedProject) {
		return nil, false
	}
	frozenSettings := map[string]any{
		"application_id":         applicationID.String(),
		"application_version_id": versionID.String(),
	}
	if hasLinkedProject {
		linkedProjectID, validLinkedProject := jsonAnyID[objectids.ProjectID](linkedProject)
		if !validLinkedProject {
			return nil, false
		}
		if linkedProjectID != project {
			frozenSettings[storedApplicationProjectKey] = linkedProjectID.String()
		}
	}
	nestedSkills, validNestedSkills := freezeCurrentNestedSkillRegistry(
		tool[currentNestedSkillRegistryField],
	)
	if !validNestedSkills {
		return nil, false
	}

	tool["id"] = toolID.String()
	tool["author_id"] = authorID.String()
	tool["settings"] = frozenSettings
	tool["meta"] = meta
	tool["variables"] = variables
	tool["agent_type"] = agentType
	tool["created_at"] = createdAt
	if nestedSkills == nil {
		delete(tool, currentNestedSkillRegistryField)
	} else {
		tool[currentNestedSkillRegistryField] = nestedSkills
	}
	return tool, true
}

// storedApplicationProjectKey is the optional third settings key of a saved
// child link: the project that owns the linked agent.
const storedApplicationProjectKey = "application_project_id"

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

// freezeCurrentAdhocApplicationReference admits only the current same-project
// application reference emitted by ResolveCurrentAdhocTurn. The child application
// remains SDK-owned and is fetched by its application/version identity;
// no child configuration or credential material is copied into the command.
func freezeCurrentAdhocApplicationReference(
	tool map[string]any,
	projectID objectids.ProjectID,
	actorUserID objectids.UserID,
) (map[string]any, bool) {
	toolID, hasToolID := tool["id"]
	_, hasNestedSkills := tool[currentNestedSkillRegistryField]
	expectedFields := 11
	if hasNestedSkills {
		expectedFields++
	}
	if len(tool) != expectedFields || !hasToolID || toolID != nil {
		return nil, false
	}
	name, validName := boundedCurrentAgentReferenceString(tool["name"], false)
	toolkitName, validToolkitName := boundedCurrentAgentReferenceString(tool["toolkit_name"], false)
	description, validDescription := boundedCurrentAgentReferenceString(tool["description"], true)
	agentType, validAgentType := boundedCurrentAgentReferenceString(tool["agent_type"], false)
	createdAt, validCreatedAt := boundedCurrentAgentReferenceString(tool["created_at"], false)
	authorID, validAuthorID := jsonAnyID[objectids.UserID](tool["author_id"])
	participantID, validParticipantID := jsonAnyID[objectids.ParticipantID](tool["participant_id"])
	toolProjectID, validProjectID := jsonAnyID[objectids.ProjectID](tool["project_id"])
	settings, validSettings := tool["settings"].(map[string]any)
	if !validName || !validToolkitName || name != toolkitName || !validDescription ||
		!validAgentType || !validCreatedAt ||
		!validAuthorID || authorID != actorUserID || !validParticipantID ||
		!validProjectID || toolProjectID != projectID || !validSettings ||
		len(settings) != 4 || !emptyCurrentAgentJSONArray(settings["variables"]) ||
		!emptyCurrentAgentJSONArray(settings["selected_tools"]) {
		return nil, false
	}
	applicationID, validApplicationID := jsonAnyID[objectids.ApplicationID](settings["application_id"])
	versionID, validVersionID := jsonAnyID[objectids.ApplicationVersionID](settings["application_version_id"])
	if !validApplicationID || !validVersionID {
		return nil, false
	}
	nestedSkills, validNestedSkills := freezeCurrentNestedSkillRegistry(
		tool[currentNestedSkillRegistryField],
	)
	if !validNestedSkills {
		return nil, false
	}

	frozen := map[string]any{
		"type":           "application",
		"name":           name,
		"description":    description,
		"author_id":      authorID.String(),
		"participant_id": participantID.String(),
		"project_id":     toolProjectID.String(),
		"settings": map[string]any{
			"variables":              []any{},
			"application_id":         applicationID.String(),
			"selected_tools":         []any{},
			"application_version_id": versionID.String(),
		},
		"id":           nil,
		"toolkit_name": toolkitName,
		"agent_type":   agentType,
		"created_at":   createdAt,
	}
	if nestedSkills != nil {
		frozen[currentNestedSkillRegistryField] = nestedSkills
	}
	return frozen, true
}

func freezeCurrentNestedSkillRegistry(value any) ([]any, bool) {
	if value == nil {
		return nil, true
	}
	entries, ok := value.([]any)
	if !ok || len(entries) == 0 || len(entries) > currentMaxNestedSkillApplications {
		return nil, false
	}
	result := make([]any, 0, len(entries))
	totalSkills := 0
	seenApplications := make(map[string]struct{}, len(entries))
	for _, rawEntry := range entries {
		entry, ok := rawEntry.(map[string]any)
		if !ok || len(entry) != 4 {
			return nil, false
		}
		applicationID, validApplicationID := jsonAnyID[objectids.ApplicationID](entry["application_id"])
		versionID, validVersionID := jsonAnyID[objectids.ApplicationVersionID](entry["application_version_id"])
		applicationName, validApplicationName := boundedCurrentAgentReferenceString(
			entry["application_name"],
			false,
		)
		skills, validSkills := entry["skills"].([]any)
		identity := applicationID.String() + ":" + versionID.String()
		if !validApplicationID || !validVersionID || !validApplicationName ||
			!validSkills || len(skills) == 0 {
			return nil, false
		}
		if _, duplicate := seenApplications[identity]; duplicate {
			return nil, false
		}
		seenApplications[identity] = struct{}{}
		frozenSkills := make([]any, 0, len(skills))
		seenSkills := make(map[objectids.SkillID]struct{}, len(skills))
		for _, rawSkill := range skills {
			totalSkills++
			if totalSkills > currentMaxNestedSkills {
				return nil, false
			}
			skill, ok := rawSkill.(map[string]any)
			if !ok || len(skill) != 3 {
				return nil, false
			}
			skillID, validSkillID := jsonAnyID[objectids.SkillID](skill["skill_id"])
			name, validName := skill["name"].(string)
			iconMeta := skill["icon_meta"]
			if !validSkillID || !validName || name == "" || !utf8.ValidString(name) ||
				utf8.RuneCountInString(name) > 256 || strings.ContainsAny(name, "\x00\r\n") {
				return nil, false
			}
			if _, duplicate := seenSkills[skillID]; duplicate {
				return nil, false
			}
			seenSkills[skillID] = struct{}{}
			if iconMeta != nil {
				if _, object := iconMeta.(map[string]any); !object {
					return nil, false
				}
				encoded, err := json.Marshal(iconMeta)
				if err != nil || len(encoded) > currentMaxNestedSkillIconBytes {
					return nil, false
				}
			}
			frozenSkills = append(frozenSkills, map[string]any{
				"skill_id": skillID.String(), "name": name, "icon_meta": iconMeta,
			})
		}
		result = append(result, map[string]any{
			"application_id": applicationID.String(), "application_version_id": versionID.String(),
			"application_name": applicationName, "skills": frozenSkills,
		})
	}
	return result, true
}

func boundedCurrentAgentReferenceString(value any, allowEmpty bool) (string, bool) {
	text, ok := value.(string)
	return text, ok && (allowEmpty || text != "") &&
		len(text) <= configurationapp.MaxCurrentToolkitSettingsIdentifier &&
		!strings.ContainsAny(text, "\x00\r\n")
}

func optionalBoundedCurrentAgentReferenceString(value any) (*string, bool) {
	if value == nil {
		return nil, true
	}
	text, ok := value.(string)
	return &text, ok && len(text) <= configurationapp.MaxCurrentToolkitSettingsIdentifier &&
		!strings.ContainsAny(text, "\x00\r\n")
}

func emptyCurrentAgentJSONArray(value any) bool {
	items, ok := value.([]any)
	return ok && len(items) == 0
}

func (service *CurrentApplicationToolSnapshotService) resolveCurrentAgentModel(
	ctx context.Context,
	projectID objectids.ProjectID,
	catalog configurationapp.CurrentModelCatalogResponse,
	version map[string]any,
) (bool, error) {
	delete(version, "model_fallback")
	settings, ok := version["llm_settings"].(map[string]any)
	if !ok || settings == nil {
		return false, UnsupportedStartRefused(RefusalInvalidLLMSettings)
	}
	// This is Configurations-owned metadata. A stored or caller-projected value
	// must never select the SDK model client implementation.
	delete(settings, "openai_compatible")
	// Legacy Configurations-owned metadata. A stored or caller-supplied value
	// must never select a model integration or leak into Worker strict schemas.
	delete(settings, "integration_uid")

	modelName, _ := settings["model_name"].(string)
	modelProjectID, modelProjectSet := jsonAnyID[objectids.ProjectID](settings["model_project_id"])
	selected, found := selectCurrentAgentModel(
		catalog.Items, modelName, modelProjectID, modelProjectSet, projectID, service.publicProjectID,
	)
	fellBack := false
	if !found {
		selected, found = fallbackTaskCatalogModel(catalog, projectID, service.publicProjectID)
		if !found {
			return false, UnsupportedStartRefused(RefusalModelUnavailable)
		}
		fellBack = true
		settings["model_name"] = selected.Name
		settings["model_project_id"] = selected.ProjectID.String()
		normalizeCurrentAgentModelFamily(settings, selected)
	} else {
		if !modelProjectSet {
			settings["model_project_id"] = selected.ProjectID.String()
		}
		_, hasTemperature := settings["temperature"]
		if !hasTemperature || currentAgentModelFamilyConflict(settings, selected) {
			normalizeCurrentAgentModelFamily(settings, selected)
		}
	}
	compatible := false
	if selected.OpenAICompatible != nil {
		compatible = *selected.OpenAICompatible
	}
	if value, exists := settings["max_tokens"]; exists && value != nil {
		maxTokens, valid := currentAgentJSONInteger(value)
		if !valid || maxTokens == 0 || maxTokens < -1 || maxTokens > math.MaxInt32 {
			return false, UnsupportedStartRefused(RefusalInvalidLLMSettings)
		}
		if maxTokens > 0 && selected.MaxOutputTokens != nil &&
			*selected.MaxOutputTokens > 0 && maxTokens > int64(*selected.MaxOutputTokens) {
			maxTokens = int64(*selected.MaxOutputTokens)
		}
		// OpenAI-compatible providers define Auto by omission. Keep the sentinel
		// in the immutable snapshot so the worker can omit the wire field. Native
		// Anthropic requires max_tokens, so Auto uses the configured model limit.
		lowerModelName := strings.ToLower(selected.Name)
		nativeAnthropic := !compatible && (strings.Contains(lowerModelName, "anthropic") || strings.Contains(lowerModelName, "claude"))
		if maxTokens == -1 && nativeAnthropic {
			if selected.MaxOutputTokens == nil || *selected.MaxOutputTokens <= 0 ||
				*selected.MaxOutputTokens > math.MaxInt32 {
				return false, UnsupportedStartRefused(RefusalModelUnavailable)
			}
			maxTokens = int64(*selected.MaxOutputTokens)
			// Preserve Auto for runtimes that budget each provider request.
			// The numeric value remains available to older SDK workers.
			settings["max_tokens_auto"] = true
		}
		settings["max_tokens"] = maxTokens
	}
	settings["openai_compatible"] = compatible
	if err := freezeCurrentModelReasoning(ctx, version, settings, selected); err != nil {
		return false, err
	}
	version["llm_settings"] = settings
	if err := freezeCurrentModelContextLimits(version, selected); err != nil {
		return false, err
	}
	return fellBack, nil
}

// RevalidateSummaryModel re-checks a previously frozen summary snapshot against
// the current catalog so paused/resumed conversations recover if that summary
// model was retired while paused.
func (service *CurrentApplicationToolSnapshotService) RevalidateSummaryModel(
	ctx context.Context,
	projectID objectids.ProjectID,
	current *runtimev1.SummaryModelSnapshotV1,
	userDefault map[string]any,
) (*runtimev1.SummaryModelSnapshotV1, error) {
	if current == nil || service == nil || service.models == nil {
		return current, nil
	}
	catalog, err := service.models.Get(ctx, configurationapp.CurrentModelCatalogQuery{
		Section: configurationapp.CurrentModelSectionLLM, ProjectID: projectID,
		PublicProjectID: service.publicProjectID, IncludeShared: true,
	})
	if err != nil {
		if contextErr := ctx.Err(); contextErr != nil {
			return nil, contextErr
		}
		return nil, unsupportedStartBecause("summary model revalidation", err)
	}
	return revalidateSummaryModelSnapshot(projectID, service.publicProjectID, catalog, current, userDefault)
}

// fallbackTaskCatalogModel resolves an authorized fallback model when a saved
// task model was retired from the catalog.
func fallbackTaskCatalogModel(
	catalog configurationapp.CurrentModelCatalogResponse,
	projectID, publicProjectID objectids.ProjectID,
) (configurationapp.CurrentModelCatalogItem, bool) {
	hasConfiguredDefault := catalog.DefaultModelName != nil && *catalog.DefaultModelName != ""
	if hasConfiguredDefault && catalog.DefaultModelProjectID != nil && catalog.DefaultModelProjectID.Valid() {
		if item, ok := selectCurrentAgentModel(
			catalog.Items, *catalog.DefaultModelName, *catalog.DefaultModelProjectID, true, projectID, publicProjectID,
		); ok {
			return item, true
		}
	}
	for _, item := range catalog.Items {
		if publicProjectID.Valid() && item.ProjectID == publicProjectID && item.Shared && item.Default &&
			isAuthorizedCatalogModel(item, projectID, publicProjectID) {
			return item, true
		}
	}
	for _, item := range catalog.Items {
		if isAuthorizedCatalogModel(item, projectID, publicProjectID) && item.Default {
			return item, true
		}
	}
	// If the catalog declared a default name that has since gone stale/missing
	// from catalog.Items, also fall back to low-tier / any authorized item.
	if !hasConfiguredDefault && (catalog.LowTierDefaultModelName == nil || *catalog.LowTierDefaultModelName == "") {
		return configurationapp.CurrentModelCatalogItem{}, false
	}
	return fallbackLowTierSummaryModel(catalog, projectID, publicProjectID)
}

// currentAgentRuntimeDirectAgentType is the agent_type the runtime's direct
// (non-pipeline) agent profile is named by. The STORED name is different — see
// normalizeCurrentAgentRuntimeProfile.
const currentAgentRuntimeDirectAgentType = "agent"

// currentAgentStoredDirectAgentType is what the platform actually stores for a
// direct agent. `versionFromBody` defaults an empty agent_type to it
// (internal/api/v2/applications/handler.go:2447) and the write validator admits
// only openai/react/dial/pipeline (handler.go:2378), so a version authored
// through the product's own API can never carry the runtime's spelling.
//
// The two names are the same thing: the old application named a direct agent
// `agent` and renamed it to `openai`, which the previous UI still carries as an
// import-time rewrite (apps/elitea-ui/src/[fsd]/entities/import-wizard/lib/
// helpers/importWizardModels.helpers.js:31-32 — "Rename agent_type 'agent' to
// 'openai' for backward compatibility").
const currentAgentStoredDirectAgentType = "openai"

// normalizeCurrentAgentRuntimeProfile conforms the immutable snapshot to the
// contract the runtime validates, for the one field where what the product
// STORES and what the runtime ACCEPTS were allowed to drift apart: `agent_type`
// "openai" becomes "agent", at the top level and on every nested application
// reference in `tools`. It runs on the frozen copy only — nothing here is
// written back to the version row.
//
// Without it the runtime refuses every stored direct agent as an unsupported
// profile (services/elitea-worker-rust/src/agents/assembly.rs:575-578, and
// agents/application_tools.rs:1043 for the nested case). The browser sees that
// refusal as a turn that is admitted, streams nothing, and stops.
//
// A `pipeline` agent_type is left alone: the runtime names that one identically.
// `react` and `dial` are left alone too — the runtime genuinely does not
// implement them, and renaming them would turn an honest refusal into an agent
// that silently runs as something else.
//
// It also removes `internal_mcp` from the version's internal-tool list — see
// dropCurrentAgentInternalMCP.
func normalizeCurrentAgentRuntimeProfile(ctx context.Context, version map[string]any, projectID objectids.ProjectID) {
	normalizeCurrentAgentTypeField(version)
	tools, ok := version["tools"].([]any)
	if !ok {
		return
	}
	for _, value := range tools {
		if tool, ok := value.(map[string]any); ok {
			normalizeCurrentAgentTypeField(tool)
		}
	}
}

func normalizeCurrentAgentTypeField(holder map[string]any) {
	if agentType, ok := holder["agent_type"].(string); ok &&
		agentType == currentAgentStoredDirectAgentType {
		holder["agent_type"] = currentAgentRuntimeDirectAgentType
	}
}

func selectCurrentAgentModel(
	items []configurationapp.CurrentModelCatalogItem,
	name string,
	modelProjectID objectids.ProjectID,
	modelProjectSet bool,
	projectID objectids.ProjectID,
	publicProjectID objectids.ProjectID,
) (configurationapp.CurrentModelCatalogItem, bool) {
	if name == "" || (modelProjectSet && !modelProjectID.Valid()) {
		return configurationapp.CurrentModelCatalogItem{}, false
	}
	if modelProjectSet {
		for _, item := range items {
			if item.Name == name && item.ProjectID == modelProjectID &&
				isAuthorizedCatalogModel(item, projectID, publicProjectID) {
				return item, true
			}
		}
		return configurationapp.CurrentModelCatalogItem{}, false
	}
	for _, preferredProject := range []objectids.ProjectID{projectID, publicProjectID} {
		for _, item := range items {
			if item.Name == name && item.ProjectID == preferredProject &&
				isAuthorizedCatalogModel(item, projectID, publicProjectID) {
				return item, true
			}
		}
	}
	return configurationapp.CurrentModelCatalogItem{}, false
}

// currentAgentModelFamilyConflict reports a temperature beside a thinking
// setting on a model that refuses one. off, and the stored none, think on no
// step, so they take a temperature on every form. A toggle or fixed form
// takes one beside any setting (ADR-0038 decision 2; the worker's
// check_temperature applies the same rule).
func currentAgentModelFamilyConflict(settings map[string]any, model configurationapp.CurrentModelCatalogItem) bool {
	_, hasTemperature := settings["temperature"]
	if !hasTemperature || settings["temperature"] == nil {
		return false
	}
	reasoning, _ := settings["reasoning_effort"].(string)
	if reasoning == "" || reasoning == "none" || reasoning == configurationapp.ReasoningEffortOff {
		return false
	}
	return configurationapp.ReasoningControlRefusesTemperature(currentModelReasoningControl(model))
}

// currentModelReasoningControl is the model's resolved control form, or ""
// when it declares none.
func currentModelReasoningControl(model configurationapp.CurrentModelCatalogItem) string {
	if model.ReasoningControl == nil {
		return ""
	}
	return *model.ReasoningControl
}

func normalizeCurrentAgentModelFamily(settings map[string]any, model configurationapp.CurrentModelCatalogItem) {
	reasoning := model.SupportsReasoning != nil && *model.SupportsReasoning
	if reasoning {
		// A toggle or fixed form keeps an authored temperature. The key is
		// still written when absent: see the found branch of
		// resolveCurrentAgentModel for why it must exist.
		if _, exists := settings["temperature"]; !exists ||
			configurationapp.ReasoningControlRefusesTemperature(currentModelReasoningControl(model)) {
			settings["temperature"] = nil
		}
		if effort, _ := settings["reasoning_effort"].(string); effort == "" {
			settings["reasoning_effort"] = "medium"
		}
		return
	}
	settings["reasoning_effort"] = nil
	if value, exists := settings["temperature"]; !exists || value == nil {
		settings["temperature"] = 0.7
	}
}

func decodeCurrentApplicationVersion(source []byte) (map[string]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(source))
	decoder.UseNumber()
	var value map[string]any
	if err := decoder.Decode(&value); err != nil || value == nil {
		return nil, unsupportedStart("version details are not a JSON object")
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, unsupportedStart("version details carry trailing JSON")
	}
	return value, nil
}

func positiveCurrentAgentJSONInteger(value any) (int64, bool) {
	parsed, valid := currentAgentJSONInteger(value)
	return parsed, valid && parsed > 0 && parsed <= math.MaxInt32
}

func currentAgentJSONInteger(value any) (int64, bool) {
	var parsed int64
	switch typed := value.(type) {
	case json.Number:
		integer, err := typed.Int64()
		if err != nil {
			return 0, false
		}
		parsed = integer
	case int32:
		parsed = int64(typed)
	case int64:
		parsed = typed
	case int:
		parsed = int64(typed)
	default:
		return 0, false
	}
	return parsed, true
}

var _ CurrentApplicationVersionFreezer = (*CurrentApplicationToolSnapshotService)(nil)

// withoutBlockedSelectedTools removes blocked tool names from one toolkit's
// frozen `selected_tools`.
//
// `selected_tools` is the per-agent restriction the SDK honours when it builds
// the toolkit, so a name removed here is a tool the worker never constructs. The
// toolkit's INSTANCE name is offered to the match alongside its type, because an
// operator may have named either.
//
// The map is rebuilt only when something is actually removed. The common case is
// an empty policy or a toolkit none of whose tools are blocked, and rebuilding
// on every toolkit of every execution to change nothing is a cost paid for
// nothing.
func withoutBlockedSelectedTools(
	ctx context.Context,
	policy guardrails.Policy,
	toolkitType string,
	toolkitName string,
	settings map[string]any,
) map[string]any {
	if policy.Empty() || settings == nil {
		return settings
	}
	selected, ok := settings["selected_tools"].([]any)
	if !ok || len(selected) == 0 {
		return settings
	}

	kept := make([]any, 0, len(selected))
	for _, entry := range selected {
		name, ok := entry.(string)
		if ok && policy.ToolBlocked(toolkitType, name) {
			slog.WarnContext(ctx, "guardrails: dropped a blocked tool from an agent execution",
				"toolkit_type", toolkitType, "toolkit_name", toolkitName, "tool", name)
			continue
		}
		// A non-string entry is kept rather than dropped. This function enforces
		// a guardrail; it is not the shape validator, and silently discarding an
		// entry it did not understand would hide a malformed selection behind a
		// security feature.
		kept = append(kept, entry)
	}
	if len(kept) == len(selected) {
		return settings
	}

	rebuilt := make(map[string]any, len(settings))
	for key, value := range settings {
		rebuilt[key] = value
	}
	rebuilt["selected_tools"] = kept
	return rebuilt
}

// withPinnedTools writes an approved custom MCP server's pinned tools into
// its frozen settings (connectorapproval.PinnedToolsSetting): the worker
// keeps only the listed tools whose live digest matches. Every other toolkit
// keeps its settings, without a `read` category an approver did not give.
func withPinnedTools(decision connectorapproval.Decision, settings map[string]any) map[string]any {
	if !decision.Gated || decision.Kind != connectorapproval.TargetCustomMCP || settings == nil {
		return withoutUnapprovedReads(settings)
	}
	rebuilt := make(map[string]any, len(settings))
	maps.Copy(rebuilt, settings)
	rebuilt[connectorapproval.PinnedToolsSetting] = connectorapproval.PinsSetting(decision.Pins)
	return rebuilt
}

// withoutUnapprovedReads drops the category `read` from pins that did not come
// from a connector approval. A tool that only reads runs without a question
// under the discovery floor (ADR-0080), so only an approver may say it.
func withoutUnapprovedReads(settings map[string]any) map[string]any {
	pins, ok := settings[connectorapproval.PinnedToolsSetting].([]any)
	if !ok {
		return settings
	}
	kept := make([]any, 0, len(pins))
	changed := false
	for _, raw := range pins {
		pin, isObject := raw.(map[string]any)
		if category, _ := pin["category"].(string); !isObject || !strings.EqualFold(strings.TrimSpace(category), "read") {
			kept = append(kept, raw)
			continue
		}
		pin = maps.Clone(pin)
		delete(pin, "category")
		kept = append(kept, pin)
		changed = true
	}
	if !changed {
		return settings
	}
	rebuilt := maps.Clone(settings)
	rebuilt[connectorapproval.PinnedToolsSetting] = kept
	return rebuilt
}
