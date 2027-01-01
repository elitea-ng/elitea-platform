package toolkits

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/faults/httperr"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/entityfolders"
	toolkitrun "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/toolkitrun"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/connectorapproval"
	refreshapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/inventoryrefresh"
	discovery "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitdiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/discoveryoff"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolkittargets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/toolrelation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/marketplace"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/publicproject"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/toolkitexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/toolkitnaming"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/entitylimits"
)

type Tool struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Type        string         `json:"type"`
	Description string         `json:"description,omitempty"`
	OwnerID     string         `json:"owner_id,omitempty"`
	Settings    map[string]any `json:"settings,omitempty"`
}

type Repository interface {
	ListTypes(ctx context.Context, projectID string) ([]string, error)
	AvailableTools(ctx context.Context, projectID, toolkitID string) ([]Tool, error)
	DiscoverTools(ctx context.Context, projectID, toolkitType string) ([]Tool, error)
	ValidateToolkit(ctx context.Context, projectID, toolkitID string) (bool, error)
	ForkToolkit(ctx context.Context, projectID string, body map[string]any) (Tool, error)

	// CRUD for toolkit instances (/tools/ and /tool/ paths)
	ListToolkits(ctx context.Context, projectID string, page, pageSize int) ([]map[string]any, int, error)
	// ListToolkitInstances is ListToolkits narrowed by filter; total is the
	// filtered total. ListToolkits is the empty-filter call.
	ListToolkitInstances(ctx context.Context, projectID string, filter InstanceListFilter, page, pageSize int) ([]map[string]any, int, error)
	CreateToolkit(ctx context.Context, projectID string, body map[string]any) (map[string]any, error)
	GetToolkit(ctx context.Context, projectID, toolkitID string) (map[string]any, error)
	UpdateToolkit(ctx context.Context, projectID, toolkitID string, body map[string]any) (map[string]any, error)
	DeleteToolkit(ctx context.Context, projectID, toolkitID string) error
	// DeleteToolkitRowFirst deletes the toolkit row and, in the same
	// transaction, lets journal record the engine-side cleanup the row's type
	// owes (#1244). A row that does not exist is not an error. See
	// toolkit_data.go.
	DeleteToolkitRowFirst(ctx context.Context, projectID, toolkitID string, journal ToolkitCleanupJournal) error
}

// NOTE(#126): a ToolTester interface and a `tester` field stood here, plus
// TestToolRequest/TestToolResponse aliases onto internal/infra/indexersvc. The
// only implementation was that prototype Redis RPC client, which no composition
// root ever assigned, so both tool-testing endpoints have always answered 503.
// The transport was retired (see the IndexerDeps note in
// internal/api/router.go) and the seam went with it. #194 records the gap.

// ToolkitArgumentSchemaSource supplies one built-in toolkit type's per-tool
// argument JSON Schemas, keyed by tool name. found=false means the type is not
// a built-in SDK toolkit; an empty map means it is, and legitimately declares no
// argument schemas (mcp, mcp_config and openapi discover their tools at runtime).
//
// It is an interface here, and injected by the composition root, because the
// only implementation lives in internal/runtimecomposition — the package that
// owns the digest-pinned SDK snapshot. That package already imports ten sibling
// internal/api/v2 packages, so importing it from an api package would invert the
// dependency and put this package one edge away from an import cycle.
type ToolkitArgumentSchemaSource interface {
	ToolkitArgumentSchemas(toolkitType string) (map[string]map[string]any, bool, error)
}

// ToolkitSettingsDefinitionSource supplies the JSON Schema definitions one
// built-in toolkit type's SETTINGS properties reference: the "$defs" block, and
// the properties that "$ref" into it, keyed by property name. found=false means
// the type is not a built-in SDK toolkit.
//
// It is a second, separate seam from ToolkitArgumentSchemaSource because the
// two answer different questions from different pinned files — argument schemas
// describe a TOOL's inputs, definitions describe a SETTINGS field's referenced
// configuration — and because the implementation joins two snapshots that only
// internal/runtimecomposition owns. The same dependency rule applies: that
// package imports this one, so the interface lives here and the composition
// root injects the implementation.
//
// Unassigned, the endpoint serves settings schemas with no "$defs" at all. The
// web client then produces no property of kind `configuration`, so the toolkit
// credential picker and the index schedule credential select are both
// unreachable — the defect #330 records.
type ToolkitSettingsDefinitionSource interface {
	ToolkitSettingsDefinitions(toolkitType string) (map[string]any, map[string]any, bool, error)
}

// ToolkitTypeSchemaSource supplies actor-independent dynamic toolkit schemas.
type ToolkitTypeSchemaSource interface {
	ListToolkitTypeSchemas(context.Context) (map[string]map[string]any, error)
}

type Handler struct {
	// reasoningModels reads a model's reasoning data for the save-time
	// thinking rule (reasoning.go). Nil skips it.
	reasoningModels ReasoningModelCatalog

	repo                Repository
	pool                *pgxpool.Pool
	argumentSchemas     ToolkitArgumentSchemaSource
	settingsDefinitions ToolkitSettingsDefinitionSource
	dynamicTypeSchemas  ToolkitTypeSchemaSource
	guardrails          GuardrailPolicySource
	// catalogue serves the settings schema and metadata of every built-in SDK
	// toolkit type. Nil restores the eight hand-written types below.
	catalogue ToolkitCatalogueSource
	// workerCapability decides whether a catalogued type is offered as
	// creatable. Nil offers every catalogued type.
	workerCapability ToolkitCapabilitySource
	// memoryOnVectorStore serves the memory type with its memory_scope setting
	// (WithMemoryOnVectorStore).
	memoryOnVectorStore bool
	// workerImplementation is the plain "python"/"rust" name of the worker
	// image this deployment runs, served as-is by RuntimeCapabilities. See
	// WithWorkerImplementation (capabilities_handler.go).
	workerImplementation string
	// refreshGrants records who saved an Inventory toolkit's automatic
	// refresh (inventory_refresh_grants.go). Nil records nothing.
	refreshGrants InventoryRefreshRecorder
	// imageGenerationModel is the deployment's image model (#1969), the same
	// value the worker's runtime.json carries; empty means none configured.
	imageGenerationModel string
	// projectImageModels names the image model a project of its own runs the
	// image_generation tool on (WithProjectImageModels, issue 4233). Nil: the
	// deployment's model only.
	projectImageModels ProjectImageModelSource
	// projectWebSearch answers the Web search module's availability
	// (WithProjectWebSearch). Nil: unavailable.
	projectWebSearch ProjectWebSearchSource
	// chatDiscovery answers the Auto-discovery field (WithChatDiscovery).
	// Nil: the field is absent.
	chatDiscovery ChatDiscoverySource
	// allowProjectOwnLLMs is the deployment's project-own-LLM policy, served
	// by RuntimeCapabilities (WithAllowProjectOwnLLMs). Nil: not stated.
	allowProjectOwnLLMs *bool
	// codeSandboxLanguages are the languages the deployment's code sandbox
	// serves (WithCodeSandbox); the pyodide internal tool is available only
	// when there is at least one.
	codeSandboxLanguages []string
	// settingsValidator resolves a credential reference before it is persisted.
	// Nil restores the pre-#613 behaviour: every save accepted unresolved. See
	// settings_validation.go.
	settingsValidator ToolkitSettingsValidator
	secretSealer      ToolkitSecretSealer
	// typePolicy is the operator's per-project toolkit TYPE policy (shared
	// migration 0114). Nil serves every type, which is what every deployment
	// did before the policy existed. See type_policy.go for the composition
	// contract this handler's catalogue path must keep.
	typePolicy ToolkitTypePolicySource
	// connectors is the connector catalogue gate (ADR-0044 decision 1,
	// #1501). Nil is the open mode. See connector_gate.go.
	connectors *connectorapproval.Gate
	// projections contribute catalogue entries no snapshot can hold: the
	// pre-built MCP servers an operator registered, and the toolkits an
	// admitted provider publishes. See projection.go for the merge contract.
	projections []ToolkitTypeProjection
	// toolRuns runs one toolkit tool synchronously (#340). Nil restores the
	// `503 indexer service not available` both test routes answered before a
	// producer existed, which is the honest answer where no runtime is
	// composed.
	toolRuns  toolkitrun.UseCase
	discovery discovery.UseCase
	// toolkitCleanup is the journal in which Delete records, in the row's own
	// transaction, the engine-side deletion an application's toolkit owes (an
	// Inventory graph). Nil deletes the row alone. See toolkit_data.go.
	toolkitCleanup ToolkitCleanupJournal
}

// WithToolRuns supplies the synchronous tool-run use case. Without it the two
// test routes keep their 503.
func WithToolRuns(runs toolkitrun.UseCase) Option {
	return func(h *Handler) { h.toolRuns = runs }
}

// Option configures a Handler at construction, matching the pattern
// internal/api/v2/secrets uses for its permission resolver.
type Option func(*Handler)

// WithArgumentSchemas supplies the toolkit argument schemas served by
// ListTypeSchemas. Without it the endpoint falls back to the built-in tool name
// lists below, which carry no argument schemas at all — see ListTypeSchemas.
func WithArgumentSchemas(source ToolkitArgumentSchemaSource) Option {
	return func(h *Handler) { h.argumentSchemas = source }
}

// WithSettingsDefinitions supplies the settings "$defs" served by
// ListTypeSchemas. Without it the endpoint serves settings schemas that
// reference nothing — see ToolkitSettingsDefinitionSource.
func WithSettingsDefinitions(source ToolkitSettingsDefinitionSource) Option {
	return func(h *Handler) { h.settingsDefinitions = source }
}

// WithDynamicTypeSchemas adds enabled dynamic toolkit types to the UI catalogue.
func WithDynamicTypeSchemas(source ToolkitTypeSchemaSource) Option {
	return func(h *Handler) { h.dynamicTypeSchemas = source }
}

// NewHandler builds the toolkit handler.
//
// The catalogue projections are installed here, from the pool this constructor
// already receives, rather than threaded through RouterConfig. That is the same
// decision the guardrails source records in internal/api/router.go: a dependency
// that needs nothing but the pool does not earn a router field. It also keeps
// the whole projection change inside this package.
//
// Order is fixed and is the collision rule: the generic Remote MCP type is
// contributed first, so neither a catalogue row keyed `mcp` nor a provider that
// published a toolkit named `mcp` can replace it.
func NewHandler(pool *pgxpool.Pool, opts ...Option) *Handler {
	h := &Handler{repo: &pgRepo{pool: pool}, pool: pool}
	h.projections = []ToolkitTypeProjection{
		remoteMCPProjection{},
		newPrebuiltMCPProjection(pool),
		newProviderHubProjection(pool),
	}
	for _, opt := range opts {
		opt(h)
	}
	return h
}

// NewHandlerWithRepo builds the handler over a supplied repository, with no
// pool.
//
// It installs the SAME projection sources as NewHandler, over a nil pool. The
// two constructors must not disagree about what the catalogue contains: a unit
// suite that saw a smaller catalogue than the running binary would report a
// green result for a shape no deployment serves. Over a nil pool the two
// database-backed halves contribute nothing, and the Remote MCP type — which
// needs no database — is served, exactly as it is in production.
func NewHandlerWithRepo(repo Repository, opts ...Option) *Handler {
	h := &Handler{repo: repo}
	h.projections = []ToolkitTypeProjection{
		remoteMCPProjection{},
		newPrebuiltMCPProjection(nil),
		newProviderHubProjection(nil),
	}
	for _, opt := range opts {
		opt(h)
	}
	return h
}

// NewPostgresRepository exposes the same Postgres-backed Repository NewHandler
// builds internally (`&pgRepo{pool: pool}`), for a caller that needs the
// reader WITHOUT this package's Handler/catalogue/projections around it.
//
// Issue #881's draft-suggestion handler is exactly that caller: it needs
// ListToolkits (the project's toolkit INSTANCES, for candidate suggestions)
// but has no reason to depend on toolkit type schemas, MCP projections, or
// any of this package's other HTTP-facing machinery. Before this, the only
// way to reach a toolkit-instance reader from outside this package was
// through Handler's own unexported repo field — this is the minimal,
// intentional crack in that encapsulation.
func NewPostgresRepository(pool *pgxpool.Pool) Repository {
	return &pgRepo{pool: pool}
}

// knownToolkitTypes is the baseline list of toolkit types the legacy indexer
// supports. DB types are merged in at runtime so newly-registered types appear
// automatically.
var knownToolkitTypes = []string{
	"datasource",
	"file_loader",
	"web_loader",
	"confluence_loader",
	"github_loader",
	"jira_loader",
	"s3_loader",
	"openapi",
	"mcp",
	"database",
	"custom",
}

// ListTypes serves the toolkit type list.
//
// This route keeps its fallback on purpose. The static knownToolkitTypes list
// is a correct answer on its own, and the create-toolkit form must stay usable
// when the tenant read fails. The route therefore stays at 200. But the
// degradation is now recorded (#381). Before, the repository turned the failure
// into an empty list and a nil error, and the handler dropped the error with
// `_`, so a dead pool served the static list and left no trace anywhere.
func (h *Handler) ListTypes(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	dbTypes, err := h.repo.ListTypes(r.Context(), projectID)
	if err != nil {
		slog.ErrorContext(r.Context(), "toolkit_types: tenant type read failed; serving the static type list only",
			"project_id", projectID, "err", err)
		dbTypes = nil
	}

	// Merge DB types with known list, deduplicating.
	seen := make(map[string]struct{})
	merged := make([]string, 0, len(knownToolkitTypes)+len(dbTypes))
	for _, t := range knownToolkitTypes {
		if _, ok := seen[t]; !ok {
			seen[t] = struct{}{}
			merged = append(merged, t)
		}
	}
	for _, t := range dbTypes {
		if _, ok := seen[t]; !ok {
			seen[t] = struct{}{}
			merged = append(merged, t)
		}
	}

	// The operator's type policy, then guardrails. Both run over the MERGED
	// list, and in this order: see type_policy.go's contract. Guardrails stay
	// last so a blocked type cannot re-enter through the tenant read or through
	// a policy row.
	merged = filterTypesByPolicy(
		h.catalogueFilter(r.Context(), "toolkit_types", projectID), merged)
	merged = filterBlockedToolkitTypes(h.guardrailPolicy(r.Context(), "toolkit_types"), merged)

	writeJSON(w, http.StatusOK, map[string]any{"rows": merged, "total": len(merged)})
}

// toolkitTypeSchemas defines the JSON Schema for each toolkit type's SETTINGS —
// the fields a user fills in when creating a toolkit of that type (bucket,
// repository, connection_string, …).
//
// Its selected_tools.args_schemas entries are NOT authoritative and are
// replaced, per type, by ListTypeSchemas: the tool ARGUMENT schemas come from
// the digest-pinned SDK snapshot embedded in internal/runtimecomposition
// (current_toolkit_schema_snapshot.json, generated from the exact elitea-sdk
// revision the Python workers were admitted to run by a script deleted in
// #1312; types added after that pin come from rustonly, see
// docs/contributing/adding-types.md). That snapshot is the only
// source in this repository that reflects the tools and arguments the workers
// actually accept; the names below were hand-written and several of them — every
// artifact tool except index_data, for instance — name no SDK tool at all.
//
// The map is now an OVERRIDE, not the catalogue. Four of its keys — database,
// custom, datasource and application — are the elitea_core-native types the SDK
// does not define at all, and they exist nowhere else. Three more — artifact,
// github and openapi — also exist in the SDK catalogue. The artifact and openapi
// entries still win, because they carry client contract the SDK model does
// not: openapi's ui_component and its "a URL is not fetched" description,
// artifact's bare bucket field. github is served from the catalogue whenever
// one is composed (toolkitTypeSchema in type_catalogue.go); its entry here is
// the fallback for a handler built without one.
//
// jira has NO entry (#3918). Its old one declared only inline url, username
// and password, which no runtime reads (the Jira family takes the URL and the
// credential from jira_configuration), and it hid the settings the runtime
// does read: api_version, limit, labels, verify_ssl, additional_fields and
// custom_headers. Jira is served from the pinned catalogue like every other SDK
// type. A toolkit saved with the old inline keys still loads and runs (the
// runtime ignores them), and its next save drops them
// (retiredInlineToolkitSettings in secret_sealing.go).
//
// Every OTHER type is served from the pinned SDK catalogue snapshot. See
// type_catalogue.go.
//
// Note that the snapshot's own "properties" are NOT a replacement for the
// settings schemas here: they are an annotation projection (configuration_model,
// configuration_types, toolkit_name) covering only annotated fields, so e.g.
// artifact's bucket and github's repository do not appear in them at all.
//
// One of those annotations IS authoritative, however. configuration_types marks
// a settings field as a reference to a saved configuration, and ListTypeSchemas
// expands it into a "$defs" entry plus a "$ref" property that replaces the
// hand-written stub of the same name (see withSettingsDefinitions). The entries
// below therefore do not declare the *_configuration fields themselves; the
// pinned SDK snapshot names them. github's access_token is the
// pre-configuration inline shape and is left as it is in the fallback entry.
var toolkitTypeSchemas = map[string]map[string]any{
	// SDK runtime/toolkits/mcp.py::McpToolkit.toolkit_config_schema defines
	// these connection settings. Tools remain remote discovery results.
	"mcp": {
		"type":          "object",
		"title":         "mcp",
		"name_required": true,
		"required":      []any{"url"},
		"metadata": map[string]any{
			"label":            "Remote MCP",
			"categories":       []any{"other"},
			"extra_categories": []any{"remote tools", "sse", "http"},
		},
		"properties": map[string]any{
			"url": map[string]any{
				"type": "string", "title": "URL", "description": "MCP server HTTP URL",
			},
			// A save moves each typed value into the project vault and keeps a
			// reference (withMCPHeadersSealed, #4088); the form says so.
			"headers": map[string]any{
				"type": "object", "title": "Headers", "default": nil,
				"additionalProperties": map[string]any{"type": "string"},
				"description": "HTTP headers sent with every request to the server. Saving moves each value into " +
					"the project secrets and shows it as a {{secret.NAME}} reference. A value can also name a " +
					"project secret, for example Bearer {{secret.my_token}}.",
			},
			"client_id": map[string]any{
				"type": "string", "title": "Client ID", "default": nil,
				"description": "Optional OAuth client identifier. Leave it empty for dynamic registration.",
			},
			// `secret: true` is what moves the value into the project vault on
			// save (builtInSecretProperties); this entry wins over the
			// projection's, so it must say so itself (#4043).
			"client_secret": map[string]any{
				"type": "string", "title": "Client Secret", "default": nil,
				"format": "password", "writeOnly": true, "secret": true,
			},
			"scopes": map[string]any{
				"type": "array", "title": "Scopes", "default": nil,
				"items": map[string]any{"type": "string"},
			},
			// The descriptions are the form's info tooltips (#3951).
			"timeout": map[string]any{
				"type": "integer", "title": "Timeout", "default": 300,
				"minimum": 1, "maximum": 3600,
				"description": "Request timeout in seconds (1-3600)",
			},
			"selected_tools": map[string]any{
				"type": "array", "title": "Selected Tools", "default": []any{},
				"items": map[string]any{"type": "string"}, "args_schemas": map[string]any{},
			},
			"enable_caching": map[string]any{
				"type": "boolean", "title": "Enable Caching", "default": true,
				"description": "Enable caching of tool schemas and responses",
			},
			"cache_ttl": map[string]any{
				"type": "integer", "title": "Cache TTL", "default": 300,
				"minimum": 60, "maximum": 3600,
				"description": "Cache TTL in seconds (60-3600)",
			},
			"ssl_verify": map[string]any{
				"type": "boolean", "title": "Verify TLS Certificates", "default": true,
				"description": "Native execution requires verified TLS certificates.",
			},
			// #3952: the SDK's setting, honoured by the native worker
			// (libs/rust/agent-runtime/src/toolkits/mcp.rs, capped_description).
			"max_tool_description_length": map[string]any{
				"type": "integer", "title": "Max Tool Description Length", "default": 0,
				"minimum":     0,
				"description": "Maximum agent-facing MCP tool description length in characters (0 keeps the full description)",
				"tooltip": "Use 0 to preserve full MCP tool descriptions. A positive value " +
					"shortens descriptions at a readable boundary and logs a warning.",
			},
		},
	},
	"artifact": {
		"type": "object",
		// The SDK's own schema requires `bucket` (a `str` field with no
		// default; ArtifactWrapper refuses a toolkit without one), and so does
		// the save (refuseMissingToolkitBucket). Served here so the create form
		// asks for it instead of saving into a 400.
		"required": []any{"bucket"},
		"properties": map[string]any{
			"bucket":          map[string]any{"type": "string"},
			"embedding_model": map[string]any{"type": "string"},
			"selected_tools": map[string]any{
				"type": "object",
				"args_schemas": map[string]any{
					"index_data":      map[string]any{"type": "object"},
					"search_data":     map[string]any{"type": "object"},
					"list_buckets":    map[string]any{"type": "object"},
					"list_artifacts":  map[string]any{"type": "object"},
					"read_artifact":   map[string]any{"type": "object"},
					"upload_artifact": map[string]any{"type": "object"},
					"delete_artifact": map[string]any{"type": "object"},
				},
			},
		},
	},
	"github": {
		"type": "object",
		"properties": map[string]any{
			"repository":   map[string]any{"type": "string"},
			"access_token": map[string]any{"type": "string"},
			"selected_tools": map[string]any{
				"type": "object",
				"args_schemas": map[string]any{
					"get_issue":           map[string]any{"type": "object"},
					"list_issues":         map[string]any{"type": "object"},
					"create_issue":        map[string]any{"type": "object"},
					"update_issue":        map[string]any{"type": "object"},
					"comment_on_issue":    map[string]any{"type": "object"},
					"get_pull_request":    map[string]any{"type": "object"},
					"list_pull_requests":  map[string]any{"type": "object"},
					"create_pull_request": map[string]any{"type": "object"},
					"get_file_content":    map[string]any{"type": "object"},
					"list_files":          map[string]any{"type": "object"},
					"search_code":         map[string]any{"type": "object"},
					"create_file":         map[string]any{"type": "object"},
					"update_file":         map[string]any{"type": "object"},
					"delete_file":         map[string]any{"type": "object"},
					"list_branches":       map[string]any{"type": "object"},
					"create_branch":       map[string]any{"type": "object"},
				},
			},
		},
	},
	"openapi": {
		"type":          "object",
		"title":         "openapi",
		"name_required": true,
		"required":      []any{"openapi_configuration", "spec"},
		"metadata": map[string]any{
			"label":            "OpenAPI",
			"icon_url":         "openapi.svg",
			"categories":       []any{"integrations"},
			"extra_categories": []any{"api", "openapi", "swagger"},
		},
		"properties": map[string]any{
			"base_url": map[string]any{
				"anyOf": []any{
					map[string]any{"type": "string"},
					map[string]any{"type": "null"},
				},
				"default":     nil,
				"title":       "Base Url",
				"description": "Optional base URL override. Use it when the specification has no absolute server URL.",
			},
			// INLINE ONLY, and the description says so.
			//
			// It used to read "OpenAPI specification as a URL or raw JSON or
			// YAML text", paraphrasing the SDK field's own
			// "OpenAPI specification (URL or raw JSON/YAML text)". No component
			// in this system has ever fetched that URL:
			//
			//   - the native worker refuses one outright — parse_source returns
			//     UnsupportedSource for a string starting http:// or https://
			//     (libs/rust/agent-runtime/src/toolkits/families/openapi/spec.rs);
			//   - the SDK worker does not fetch either: _parse_openapi_spec
			//     (elitea_sdk/tools/openapi/api_wrapper.py:513) only runs
			//     json.loads then yaml.safe_load, and a bare URL parses to a
			//     string, so it ends at "OpenAPI spec must parse to an object";
			//   - elitea-main never reads it over the network at all —
			//     DiscoverTools answers from the stored row;
			//   - the create form's editor parses the pasted text with the same
			//     JSON-then-YAML pair (OpenAPISchemaInput.tsx) and shows no
			//     operations for a URL. Its placeholder already says
			//     "Enter or drag&drop your OpenAPI schema here, or choose file"
			//     and needs no correction.
			//
			// So the promise had no implementation anywhere, and a user who
			// believed it saved a toolkit that fails at its first tool call
			// rather than at save time. Fetching it here instead would put an
			// outbound request on a tenant-authored URL inside elitea-main,
			// which has no egress allowlist and deliberately does not build one
			// — the standing rule, stated at internal/api/v2/configurations/
			// check_connection.go:10-14, is that the gateway owns the SSRF-safe
			// egress guard (#13) and "elitea-main must not reimplement that
			// guard to reach the same provider a second, unguarded way".
			// Server-side spec fetching is therefore a gateway-side feature, not
			// a line in this map; the description now states the shape that is
			// actually implemented.
			"spec": map[string]any{
				"type":         "string",
				"title":        "Spec",
				"description":  "OpenAPI specification as raw JSON or YAML text. A URL is not fetched.",
				"ui_component": "openapi_spec",
			},
			"selected_tools": map[string]any{
				"type":         "array",
				"title":        "Selected Tools",
				"description":  "Optional operation IDs to enable. An empty list enables all operations.",
				"default":      []any{},
				"items":        map[string]any{"type": "string"},
				"args_schemas": map[string]any{},
			},
		},
	},
	"database": {
		"type": "object",
		"properties": map[string]any{
			"connection_string": map[string]any{"type": "string"},
			"selected_tools": map[string]any{
				"type": "object",
				"args_schemas": map[string]any{
					"query":          map[string]any{"type": "object"},
					"list_tables":    map[string]any{"type": "object"},
					"describe_table": map[string]any{"type": "object"},
				},
			},
		},
	},
	"custom": {
		"type": "object",
		"properties": map[string]any{
			"selected_tools": map[string]any{
				"type":         "object",
				"args_schemas": map[string]any{},
			},
		},
	},
	"datasource": {
		"type": "object",
		"properties": map[string]any{
			"selected_tools": map[string]any{
				"type": "object",
				"args_schemas": map[string]any{
					"search_data": map[string]any{"type": "object"},
					"index_data":  map[string]any{"type": "object"},
				},
			},
		},
	},
	"application": {
		"type": "object",
		"properties": map[string]any{
			"application_id":         map[string]any{"type": "string", "format": "uuid"},
			"application_version_id": map[string]any{"type": "string", "format": "uuid"},
			"selected_tools": map[string]any{
				"type": "object",
				"args_schemas": map[string]any{
					"ask_agent": map[string]any{"type": "object"},
				},
			},
		},
	},
	// imagegen ports the TOOLKIT half of the legacy imagegen plugin
	// (legacy/plugins/imagegen/methods/descriptor.py:43-88): generate_image and
	// edit_image, calling the gateway's /llm/v1/images/{generations,edits} and
	// landing every result in the project's artifact bucket. It is a
	// hand-written entry, not a pinned-SDK-catalogue one, because its
	// credential is the project's own image-generation MODEL — no new
	// credential type — via the image_generation_model field's
	// configuration_model annotation (apps/elitea-web's
	// useCredentialLikeFieldSlot.tsx already renders that by field name).
	//
	// The plugin's OTHER half — its generic descriptor/health/invoke/
	// invocations provider-hub route surface — is deliberately NOT ported
	// here: it stays deferred to ADR-0012/P3, which is not yet Approved
	// (elitea-platform #864).
	"imagegen": {
		"type": "object",
		"properties": map[string]any{
			"image_generation_model": map[string]any{
				"type":                "string",
				"description":         "The project's image-generation-capable model.",
				"configuration_model": "image_generation",
			},
			"bucket": map[string]any{
				"type":        "string",
				"description": "Artifact bucket that generated and edited images are saved to.",
			},
			"name_prefix": map[string]any{
				"type":        "string",
				"description": "Filename prefix applied to every saved image.",
				"default":     "generated-",
			},
			"selected_tools": map[string]any{
				"type": "object",
				"args_schemas": map[string]any{
					"generate_image": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"prompt": map[string]any{"type": "string", "description": "Text prompt describing the image to generate."},
							"size":   map[string]any{"type": "string", "description": "Image size, e.g. 1024x1024. Leave empty for the model's default."},
							"n":      map[string]any{"type": "integer", "description": "Number of images to generate.", "default": 1},
						},
						"required": []any{"prompt"},
					},
					"edit_image": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"image":  map[string]any{"type": "string", "description": "Artifact filepath (/{bucket}/{filename}) of the source image to edit."},
							"prompt": map[string]any{"type": "string", "description": "Text prompt describing the edit to apply."},
							"mask":   map[string]any{"type": "string", "description": "Optional artifact filepath (/{bucket}/{filename}) of a mask image."},
						},
						"required": []any{"image", "prompt"},
					},
				},
			},
		},
	},
}

// writeToolkitInternalError logs the cause and answers a fixed 500 body.
//
// A raw `err.Error()` crosses a trust boundary. A pgx error names the database
// user, database, host and port when the server is unreachable, and table or
// constraint names otherwise. Give the caller a stable message. Keep the cause
// in the log, where the operator reads it.
//
// This is the `{"error": …}` twin of writeIndexInternalError
// (index_write.go:105), which serves the `{"ok": false, "error": …}` index
// routes. Use the shape the route already answers with.
func writeToolkitInternalError(w http.ResponseWriter, r *http.Request, operation, message string, err error) {
	httperr.Write(w, r, slog.Default(), http.StatusInternalServerError,
		faults.New(faults.ToolkitOperationFailed, err, slog.String("operation", operation)))
}

// ListTypeSchemas serves the toolkit TYPE catalogue: a map of toolkit type name
// to its settings JSON Schema, with each type's per-tool argument schemas at
// properties.selected_tools.args_schemas — the exact path the web client indexes
// into (apps/elitea-web/src/features/toolkits/ui/test-tools/
// useGetSelectedToolSchema.ts and ui/form/ToolBase/).
//
// The catalogue is assembled by toolkitTypeCatalogue in type_catalogue.go from
// four pinned sources: the SDK settings schemas and metadata, the per-tool
// argument schemas, the configuration definitions, and the worker capability
// projection. toolkitTypeSchemas below is the fifth, and it is an OVERRIDE for
// the keys it names rather than the catalogue itself.
//
// Each type also carries a "$defs" block beside its properties, holding the
// configuration definitions its settings reference. The web client keys its
// whole configuration-property kind off that block, so a type schema without it
// renders no credential picker at all.
func (h *Handler) ListTypeSchemas(w http.ResponseWriter, r *http.Request) {
	h.listTypeSchemas(w, r, false)
}

// DiscoverTypeSchemas lists names or returns one complete, policy-filtered schema.
func (h *Handler) DiscoverTypeSchemas(w http.ResponseWriter, r *http.Request) {
	h.listTypeSchemas(w, r, true)
}

func (h *Handler) listTypeSchemas(w http.ResponseWriter, r *http.Request, discovery bool) {
	catalogue, err := h.toolkitTypeCatalogue(r.Context())
	if err != nil {
		// A built-in snapshot that will not yield its schemas is a broken
		// binary, not a client error, and serving the placeholder tool lists
		// instead would reproduce the empty create-index form silently.
		writeToolkitInternalError(w, r, "list_type_schemas",
			"failed to build the toolkit type catalogue", err)
		return
	}
	// The projected half — pre-built MCP servers, the generic Remote MCP type
	// and the admitted providers' toolkits — composes here, between the
	// built-in catalogue and the guardrails. See projection.go for the contract
	// this single call holds with toolkitTypeCatalogue.
	catalogue = mergeProjectedTypes(catalogue, h.projectedToolkitTypes(r.Context())...)
	// The projected provider types missed the worker verdict the built-in
	// half got inside toolkitTypeCatalogue; they get it here (#3982).
	catalogue = h.applyWorkerVerdictToProviderTypes(catalogue)
	// The catalogue's RETURN SITE. `toolkitTypeCatalogue` decides which types
	// exist; these two steps decide who may see them, in this order and no
	// other — type_policy.go states the contract and why each rule is there.
	catalogue = applyTypePolicyToCatalogue(
		h.catalogueFilter(r.Context(), "list_type_schemas", chi.URLParam(r, "projectID")),
		catalogue,
	)
	catalogue = applyGuardrailsToCatalogue(
		h.guardrailPolicy(r.Context(), "list_type_schemas"), catalogue,
	)
	if discovery {
		selected := r.URL.Query().Get("type")
		projected := make(map[string]map[string]any)
		for name, schema := range catalogue {
			if selected == name {
				settings, err := h.agentToolkitSettingsSchema(name, schema)
				if err != nil {
					writeToolkitInternalError(w, r, "discover_type_schema", "failed to build toolkit settings schema", err)
					return
				}
				projected[name] = settings
				break
			}
			if selected == "" {
				projected[name] = map[string]any{"metadata": schema["metadata"]}
			}
		}
		writeJSON(w, http.StatusOK, projected)
		return
	}
	writeJSON(w, http.StatusOK, catalogue)
}

func (h *Handler) toolkitArgumentSchemas(toolkitType string) (map[string]map[string]any, bool, error) {
	if h == nil || h.argumentSchemas == nil {
		return nil, false, nil
	}
	return h.argumentSchemas.ToolkitArgumentSchemas(toolkitType)
}

func (h *Handler) toolkitSettingsDefinitions(
	toolkitType string,
) (map[string]any, map[string]any, bool, error) {
	if h == nil || h.settingsDefinitions == nil {
		return nil, nil, false, nil
	}
	return h.settingsDefinitions.ToolkitSettingsDefinitions(toolkitType)
}

// withSettingsDefinitions copies one type's settings schema with the "$defs"
// block added at the schema root and the configuration properties merged into
// properties. The root is where the web client reads them: it hands one type's
// schema to convertToolkitSchema, which takes its $defs key set from
// Object.keys(schema.$defs).
//
// A configuration property REPLACES the hand-written entry of the same name.
// The pinned SDK snapshot is authoritative about which settings field is a
// configuration reference, and the hand-written stubs predate that: a bare
// {"type":"object"} stub is sorted by the client into the ordinary-property
// bucket and rendered as a plain object field.
// Settings that no configuration property names are carried over untouched.
func withSettingsDefinitions(
	settingsSchema map[string]any,
	definitions map[string]any,
	configurationProperties map[string]any,
) map[string]any {
	typeSchema := make(map[string]any, len(settingsSchema)+1)
	for key, value := range settingsSchema {
		typeSchema[key] = value
	}
	settingsProperties, _ := settingsSchema["properties"].(map[string]any)
	properties := make(map[string]any, len(settingsProperties)+len(configurationProperties))
	for key, value := range settingsProperties {
		properties[key] = value
	}
	for key, value := range configurationProperties {
		properties[key] = value
	}
	typeSchema["properties"] = properties
	typeSchema["$defs"] = definitions
	return typeSchema
}

// withArgumentSchemas copies one type's settings schema with
// properties.selected_tools.args_schemas replaced. Only the three nodes on that
// path are rebuilt; the settings properties beside selected_tools are carried
// over as they are, and are never written to.
func withArgumentSchemas(
	settingsSchema map[string]any,
	argsSchemas map[string]map[string]any,
) map[string]any {
	typeSchema := make(map[string]any, len(settingsSchema))
	for key, value := range settingsSchema {
		typeSchema[key] = value
	}
	settingsProperties, _ := settingsSchema["properties"].(map[string]any)
	properties := make(map[string]any, len(settingsProperties)+1)
	for key, value := range settingsProperties {
		properties[key] = value
	}
	selectedTools := map[string]any{"type": "object"}
	if existing, ok := settingsProperties["selected_tools"].(map[string]any); ok {
		for key, value := range existing {
			selectedTools[key] = value
		}
	}
	selectedTools["args_schemas"] = argsSchemas
	properties["selected_tools"] = selectedTools
	typeSchema["properties"] = properties
	return typeSchema
}

// availableToolsReadFailed and discoverToolsReadFailed are the named reasons
// that the two tool-list reads report. The client gets the reason and no
// database detail. The log line carries the wrapped driver error (#381 AC6).
const (
	availableToolsReadFailed = "available tools read failed"
	discoverToolsReadFailed  = "discover tools read failed"
)

// AvailableTools lists the tools that one toolkit instance has.
//
// A read fault must not answer 200 with an empty list (#381). An empty list is a
// correct state for a toolkit with no attached tools. A failed read that copies
// that same body removes the only signal that keeps the two apart. The screen
// then shows "no tools" for a dead pool, for a missing tenant schema and for a
// bad row. No record shows that a read was tried and lost. This handler keeps
// the two outcomes apart. No tools gives 200 and an empty list. A lost read
// gives 500 and a named reason.
func (h *Handler) AvailableTools(w http.ResponseWriter, r *http.Request) {
	if h.discovery == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "toolkit discovery unavailable"})
		return
	}
	projectID, ok := objectids.Param[objectids.ProjectID](chi.URLParam(r, "projectID"))
	if !ok {
		writeJSON(w, 400, map[string]any{"error": "invalid project id"})
		return
	}
	toolkitID, ok := objectids.Param[objectids.ToolkitID](chi.URLParam(r, "toolkitID"))
	if !ok {
		writeJSON(w, 400, map[string]any{"error": "invalid toolkit id"})
		return
	}
	user, found := auth.UserFromContext(r.Context())
	if !found {
		writeJSON(w, 401, map[string]any{"error": "authentication required"})
		return
	}
	actorID, err := objectids.ParseUserID(user.UserID)
	if err != nil {
		actorID, _ = objectids.ParseUserID(user.ID)
	}
	if !actorID.Valid() {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "authentication required"})
		return
	}
	request := discovery.Request{ProjectID: projectID, ActorUserID: actorID, ToolkitID: toolkitID, MCPAuthorizationReference: r.Header.Get("X-MCP-Authorization-Reference")}
	if request.Validate() != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid toolkit discovery identity"})
		return
	}
	result, err := h.discovery.AvailableTools(r.Context(), request)
	if err != nil {
		toolkitrun.WriteRequestError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, result)
}

// DiscoverTools lists the tools that one toolkit type offers. It keeps the two
// outcomes apart for the same reason that AvailableTools does (#381).
func (h *Handler) DiscoverTools(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	toolkitType := chi.URLParam(r, "toolkitType")
	// The type is in the URL, so a blocked one is refused outright rather than
	// answered with an empty list: "this type is blocked" and "this project has
	// no toolkits of this type" are different facts.
	if h.refuseBlockedToolkitType(w, r, "toolkit_discover_tools", toolkitType) {
		return
	}
	tools, err := h.repo.DiscoverTools(r.Context(), projectID, toolkitType)
	if err != nil {
		slog.ErrorContext(r.Context(), "toolkit_discover_tools: "+discoverToolsReadFailed,
			"project_id", projectID, "toolkit_type", toolkitType, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": discoverToolsReadFailed})
		return
	}
	tools = filterBlockedTools(h.guardrailPolicy(r.Context(), "toolkit_discover_tools"), tools)
	writeJSON(w, http.StatusOK, map[string]any{"tools": tools, "total": len(tools)})
}

func (h *Handler) ValidateToolkit(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	toolkitID := toolkitKey(chi.URLParam(r, "toolkitID"))
	valid, err := h.repo.ValidateToolkit(r.Context(), projectID, toolkitID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"valid": false,
			"settings_errors": []map[string]any{
				{"loc": []string{"embedding_model"}, "msg": err.Error(), "type": "value_error"},
			},
		})
		return
	}
	if !valid {
		writeJSON(w, http.StatusBadRequest, map[string]any{"valid": false})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"valid": true})
}

func (h *Handler) ForkToolkit(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}
	if forked, _ := body["type"].(string); h.refuseBlockedToolkitType(w, r, "fork_toolkit", forked) {
		return
	}
	if forked, _ := body["type"].(string); forked != "" {
		forkedSettings, _ := body["settings"].(map[string]any)
		if h.refuseUnapprovedConnector(w, r, "fork_toolkit", projectID, forked, forkedSettings) {
			return
		}
	}
	// A fork is a new toolkit with the settings of its source: the target scope
	// judges them as a save.
	// A failed read answers with an error: the fork is not made unjudged. A
	// body with no source copies nothing, so there is nothing to judge.
	if named, _ := body["source_id"].(string); named != "" {
		source, err := h.repo.GetToolkit(r.Context(), projectID, guidText(named))
		if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, tenantschema.ErrInvalidProjectID) {
			httperr.Write(w, r, slog.Default(), http.StatusNotFound, faults.New(faults.ApiNotFound, err))
			return
		}
		if err != nil {
			writeIndexInternalError(w, r, "fork_toolkit", "failed to read the toolkit", err)
			return
		}
		sourceType, _ := source["type"].(string)
		if h.refuseMissingAllowedTargets(w, r, newToolkitSave(r, "fork_toolkit", body), sourceType, settingsOf(source)) {
			return
		}
	}
	tool, err := h.repo.ForkToolkit(r.Context(), projectID, body)
	if err != nil {
		// This route answers `{"ok": false, …}`, so it uses the index helper
		// rather than writeToolkitInternalError. Both hide the cause.
		writeIndexInternalError(w, r, "fork_toolkit", "failed to fork the toolkit", err)
		return
	}
	writeJSON(w, http.StatusOK, tool)
}

// TestTool runs ONE tool of ONE saved toolkit and answers with what it
// returned (#340).
//
// It answered `503 indexer service not available` until the producer in
// internal/application/toolkitcalltool existed. It still does where no runtime
// is composed, because a deployment with no worker genuinely cannot run a tool
// — see toolkitrun.WriteUnavailable for why that sentence is unchanged.
//
// This route, `POST /test_tool/prompt_lib/{projectID}/{toolID}`, is shadowed by
// nothing and is reachable in EVERY deployment. Its sibling below shares a path
// with the index-start route and is reachable only where the runtime is absent;
// the route decision is recorded in internal/application/toolkitcalltool/doc.go.
func (h *Handler) TestTool(w http.ResponseWriter, r *http.Request) {
	h.runToolkitTool(w, r, chi.URLParam(r, "toolID"))
}

// TestToolkitTool is the same run reached through the legacy path,
// `POST /test_toolkit_tool/prompt_lib/{projectID}`, which names the toolkit in
// the body rather than the route.
//
// NOTE(#340): where the runtime IS composed this handler is unreachable —
// indexingapi.CurrentIndexStartPath is the same string and chi resolves the
// explicit registration before the subrouter's wildcard. It is not deleted,
// because it is the only handler on that path in a runtime-less deployment, and
// no test asserts it is dead. See the package doc named above.
func (h *Handler) TestToolkitTool(w http.ResponseWriter, r *http.Request) {
	h.runToolkitTool(w, r, "")
}

// runToolkitTool is the body both routes share, so the two cannot drift apart
// on what a tool error looks like.
func (h *Handler) runToolkitTool(w http.ResponseWriter, r *http.Request, routeToolkitID string) {
	if h == nil || h.toolRuns == nil {
		// Drain nothing and decide nothing: with no use case there is no run to
		// describe, and the answer is the same absence it always was.
		toolkitrun.WriteUnavailable(w)
		return
	}
	projectID, ok := objectids.Param[objectids.ProjectID](chi.URLParam(r, "projectID"))
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid project id"})
		return
	}
	user, found := auth.UserFromContext(r.Context())
	if !found {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "authentication required"})
		return
	}
	actorUserID, ok := user.OwningUserID()
	if !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "authentication required"})
		return
	}
	var toolkitID objectids.ToolkitID
	if routeToolkitID != "" {
		if toolkitID, ok = objectids.Param[objectids.ToolkitID](routeToolkitID); !ok {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "invalid toolkit id"})
			return
		}
	}
	r.Body = http.MaxBytesReader(w, r.Body, toolkitrun.MaxRequestBodyBytes)
	request, err := toolkitrun.DecodeRequest(
		r, projectID, actorUserID, toolkitID,
	)
	if err != nil {
		toolkitrun.WriteInvalidRequest(w)
		return
	}
	outcome, err := h.toolRuns.RunTool(r.Context(), request)
	if err != nil {
		toolkitrun.WriteRequestError(w, r, err)
		return
	}
	toolkitrun.WriteOutcome(w, outcome)
}

func (h *Handler) ExportToolkit(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	toolkitID := toolkitKey(chi.URLParam(r, "toolkitID"))
	ctx := r.Context()

	s, schemaOK := tenantSchema(w, projectID)
	if !schemaOK {
		return
	}
	var name, toolType, desc string
	var settings, envVars, meta []byte
	err := h.pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT name, type, COALESCE(description, ''), COALESCE(settings::text, '{}'),
			COALESCE(env_vars::text, '[]'), COALESCE(meta::text, '{}')
		FROM %s.elitea_tools WHERE id = $1`, s), toolkitID).Scan(
		&name, &toolType, &desc, &settings, &envVars, &meta)
	if err != nil {
		httperr.Write(w, r, slog.Default(), http.StatusNotFound, faults.New(faults.ApiNotFound, err))
		return
	}

	var settingsObj map[string]any
	var envVarsObj, metaObj any
	// DB columns are stored as valid JSON; Unmarshal into any cannot fail for well-formed rows.
	_ = json.Unmarshal(settings, &settingsObj)
	_ = json.Unmarshal(envVars, &envVarsObj)
	_ = json.Unmarshal(meta, &metaObj)

	exported, err := h.SettingsExporter()(ctx, toolType, settingsObj)
	if err != nil {
		writeToolkitInternalError(w, r, "export_toolkit", "failed to export the toolkit", err)
		return
	}
	fork := r.URL.Query().Get("fork") == "true"
	result := map[string]any{
		"id":          toolkitID,
		"name":        name,
		"type":        toolType,
		"description": desc,
		"settings":    exported,
		"env_vars":    toolkitexport.Variables(envVarsObj),
		"meta":        toolkitexport.Values(metaObj),
		"forked":      fork,
	}
	writeJSON(w, http.StatusOK, result)
}

func (h *Handler) IndexMeta(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	toolkitID := toolkitKey(chi.URLParam(r, "toolkitID"))
	ctx := r.Context()

	s, schemaOK := tenantSchema(w, projectID)
	if !schemaOK {
		return
	}
	q := fmt.Sprintf(`SELECT id, name, status, progress, created_at FROM %s.index_meta WHERE toolkit_id = $1 ORDER BY created_at DESC, id`, s)
	rows, err := h.pool.Query(ctx, q, toolkitID)
	if err != nil {
		// Was: `writeJSON(w, http.StatusOK, map[string]any{"items": []any{},
		// "total": 0})`. Two defects in one line, both found while mounting the
		// web client's Indexes tab (#149):
		//
		//  1. It answers a DIFFERENT SHAPE than the success path below, which
		//     writes a bare JSON array. A caller that (correctly) reads this
		//     endpoint as an array got an object instead and crashed —
		//     measured as an `e.map is not a function` error boundary on
		//     /app/toolkits/all/{id}.
		//  2. It reports 200 for a failed query, so a genuinely broken or
		//     missing `index_meta` table looks exactly like "this toolkit has
		//     no indexes yet". That is precisely how the missing table went
		//     unnoticed: `p_1.index_meta` was absent from
		//     `internal/infra/db/migrations/001_initial.sql` (added in the
		//     same change as this one) and every request quietly took this
		//     branch.
		//
		// A read that could not run is an error, not an empty list.
		//
		// The body carries a fixed message, never `err.Error()`. The raw pgx
		// error names the database user, database, host and port when the
		// server is unreachable, and constraint or table names otherwise.
		slog.ErrorContext(ctx, "index_meta_list: index_meta read failed", "error", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "failed to list indexes"})
		return
	}
	defer rows.Close()

	var items []map[string]any
	for rows.Next() {
		var id, name, status string
		var progress float64
		var createdAt any
		if err := rows.Scan(&id, &name, &status, &progress, &createdAt); err != nil {
			continue
		}
		items = append(items, map[string]any{"id": id, "name": name, "status": status, "progress": progress, "created_at": createdAt})
	}
	if items == nil {
		items = []map[string]any{}
	}
	writeJSON(w, http.StatusOK, items)
}

func (h *Handler) IndexMetaGet(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	// A text that is no GUID names no index: it stays the nil GUID.
	indexMetaID, _ := objectids.Param[objectids.ObjectID](chi.URLParam(r, "indexMetaID"))
	ctx := r.Context()

	s, schemaOK := tenantSchema(w, projectID)
	if !schemaOK {
		return
	}
	q := fmt.Sprintf(`SELECT id, name, status, progress, created_at FROM %s.index_meta WHERE id = $1`, s)
	var id, name, status string
	var progress float64
	var createdAt any
	err := h.pool.QueryRow(ctx, q, indexMetaID).Scan(&id, &name, &status, &progress, &createdAt)
	if err != nil {
		httperr.Write(w, r, slog.Default(), http.StatusNotFound, faults.New(faults.ApiNotFound, err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "name": name, "status": status, "progress": progress, "created_at": createdAt})
}

// IndexMetaUpdate, IndexMetaDelete and IndexCancel live in index_write.go.
// They used to be three one-line stubs here that answered `{"ok":true}`/204
// without touching the database (#180).

// NOTE(#394): `func (h *Handler) IndexTypes` stood here, mounted at
// GET /index_types/prompt_lib/{projectID} in internal/api/router.go.
//
// It was the PROTOTYPE catalogue. It began as a six-element slice written by
// hand — file_loader, web_loader, confluence_loader, github_loader,
// jira_loader, s3_loader — each with an invented display name, description and
// `supported_extensions` list. Nothing produced those values: no SDK, no
// snapshot, no database, no configuration. #367 replaced the wrong 200 with a
// 501 refusal, and #394 deletes the refusal with the route.
//
// internal/api/v2/indextypes answers this path now, from the snapshot pinned
// out of the SDK (elitea_sdk/runtime/langchain/document_loaders/constants.py,
// materialized as
// internal/runtimecomposition/current_index_types_snapshot.json). It is a
// strict superset in content and a different shape — document/image/code
// extension maps rather than a loader list — so the guess was not even a
// subset a client could safely narrow to.

// Paging and filter bounds of the toolkit-instance list.
const (
	defaultInstanceListLimit = 20
	maxInstanceListLimit     = 100
	// maxInstanceQueryRunes matches the width of elitea_tools.name (VARCHAR(128)).
	maxInstanceQueryRunes = 128
)

// InstanceListFilter narrows the toolkit-instance list. The zero value selects
// every row, application links included, which is what the raw callers need.
//
// MCP set (true or false) is the picker's typed listing: it also drops the
// `application` rows (agent-as-tool links), like the legacy toolkits_listing
// does. Callers that need those rows leave MCP nil.
type InstanceListFilter struct {
	// MCP keeps (true) or drops (false) MCP toolkits; nil applies no MCP filter.
	MCP *bool
	// Query is a case-insensitive literal substring of name or description.
	Query string
	// Types keeps the rows whose `type` equals one of these exactly (the
	// repeatable `type` parameter, #2189); empty applies no type filter.
	Types []string
	// ActorID is the caller's user id: the toolkits and MCPs that caller
	// pinned come first (#3957). Zero, for a caller with no owning user or an
	// internal read, orders by age alone.
	ActorID objectids.UserID
}

// parseInstanceListFilter reads the optional `mcp` and `query` parameters. The
// error text is safe to return to the caller.
func parseInstanceListFilter(values url.Values) (InstanceListFilter, error) {
	var filter InstanceListFilter
	if values.Has("mcp") {
		switch values.Get("mcp") {
		case "true":
			filter.MCP = boolPtr(true)
		case "false":
			filter.MCP = boolPtr(false)
		default:
			return filter, errors.New("mcp must be true or false")
		}
	}
	query := strings.TrimSpace(values.Get("query"))
	// A NUL byte or invalid UTF-8 makes PostgreSQL refuse the parameter.
	if !utf8.ValidString(query) || strings.ContainsRune(query, 0) {
		return filter, errors.New("query is not valid text")
	}
	if utf8.RuneCountInString(query) > maxInstanceQueryRunes {
		return filter, fmt.Errorf("query must be at most %d characters", maxInstanceQueryRunes)
	}
	filter.Query = query
	types, err := parseInstanceTypes(values["type"])
	if err != nil {
		return filter, err
	}
	filter.Types = types
	return filter, nil
}

const (
	maxInstanceTypeValues = 32
	maxInstanceTypeRunes  = 64
)

// parseInstanceTypes reads the repeatable `type` parameter: blank values are
// skipped, duplicates dropped, and a count or a value out of bounds is a 400.
func parseInstanceTypes(raw []string) ([]string, error) {
	// Counted before blanks and duplicates are dropped, as the contract's
	// maxItems is: a long run of repeats is refused, not absorbed.
	if len(raw) > maxInstanceTypeValues {
		return nil, fmt.Errorf("at most %d type values", maxInstanceTypeValues)
	}
	var types []string
	seen := map[string]bool{}
	for _, value := range raw {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			continue
		}
		if !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
			return nil, errors.New("type is not valid text")
		}
		if utf8.RuneCountInString(value) > maxInstanceTypeRunes {
			return nil, fmt.Errorf("type must be at most %d characters", maxInstanceTypeRunes)
		}
		seen[value] = true
		types = append(types, value)
	}
	return types, nil
}

func boolPtr(v bool) *bool { return &v }

// List returns the toolkit instances of a project. Optional `mcp` and `query`
// parameters filter on the server (see InstanceListFilter), so the picker's
// MCP and toolkit sections each page their own rows.
func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")

	// UI sends limit/offset
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	if limit < 1 || limit > maxInstanceListLimit {
		limit = defaultInstanceListLimit
	}
	if offset < 0 {
		offset = 0
	}
	page := (offset / limit) + 1

	filter, err := parseInstanceListFilter(r.URL.Query())
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	// The public project's lists have no pins (the web offers none there), so
	// it keeps the age order, as the web list does.
	if user, ok := auth.UserFromContext(r.Context()); ok && projectID != publicproject.IDString() {
		if actor, ok := user.OwningUserID(); ok {
			filter.ActorID = actor
		}
	}

	items, total, err := h.repo.ListToolkitInstances(r.Context(), projectID, filter, page, limit)
	if err != nil {
		httperr.Write(w, r, slog.Default(), http.StatusInternalServerError,
			faults.New(faults.ToolkitOperationFailed, err, slog.String("operation", "list_toolkits")))
		return
	}
	if items == nil {
		items = []map[string]any{}
	}
	items = slices.Clone(items)
	h.serveSettings(r.Context(), items)
	writeJSON(w, http.StatusOK, map[string]any{"rows": items, "total": total})
}

// Create creates a new toolkit instance.
func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	user, _ := auth.UserFromContext(r.Context())
	// The new toolkit records its author, so a request that names no person is
	// refused.
	authorID, signedIn := user.OwningUserID()
	if !signedIn {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "authentication required"})
		return
	}
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}

	if refuseOverlongText(w, body) {
		return
	}
	if err := validateToolkitCreate(body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if settings, ok := body["settings"].(map[string]any); ok && h.refuseToolkitReasoning(w, r, projectID, settings) {
		return
	}
	dropRetiredToolkitSettings(body)

	createdType, _ := body["type"].(string)
	if h.refuseBlockedToolkitType(w, r, "create_toolkit", createdType) {
		return
	}
	// The connector catalogue (ADR-0044 decision 1): under approved_only the
	// type, the pre-built MCP server or the custom MCP URL must be approved
	// for this project.
	createdSettings, _ := body["settings"].(map[string]any)
	if h.refuseUnapprovedConnector(w, r, "create_toolkit", projectID, createdType, createdSettings) {
		return
	}
	// A create with no settings at all has no bucket or URL either (review
	// S2): a file-store toolkit or a Remote MCP is judged as if it sent empty
	// settings. An update without settings is a rename and stays unjudged.
	if _, hasSettings := body["settings"].(map[string]any); !hasSettings &&
		h.refuseMissingRequiredSetting(w, r, newToolkitSave(r, "create_toolkit", body), createdType, map[string]any{}) {
		return
	}
	// A create with no settings has no list either: judged as empty settings.
	if _, hasSettings := body["settings"].(map[string]any); !hasSettings &&
		h.refuseMissingAllowedTargets(w, r, newToolkitSave(r, "create_toolkit", body), createdType, map[string]any{}) {
		return
	}
	// The credential gate, between the type refusal and the write, so a refused
	// save persists nothing. validateToolkitCreate above only checks that a
	// github body NAMES a `github_configuration` key; this is the only thing on
	// the write path that resolves what that key points at.
	if settings, ok := body["settings"].(map[string]any); ok {
		// Before the validator, so it resolves the map that will actually be
		// stored: a defaulted key is part of the saved settings, not an
		// afterthought applied behind the check (#978).
		h.applyCatalogueSettingsDefaults(r, "create_toolkit", createdType, settings)
		if h.refuseUnresolvableToolkitSettings(w, r, newToolkitSave(r, "create_toolkit", body), createdType, settings) {
			return
		}
	}
	if failure := refuseSealedReferences(createdSettings); failure != nil {
		failure.write(w)
		return
	}
	// Every create is judged, with or without settings: a row of a type
	// this deployment does not describe is never stored (#2964).
	createSettings, _ := body["settings"].(map[string]any)
	sealed, secretMutations, failure := h.sealToolkitSettings(r.Context(), createdType, createSettings)
	if failure != nil {
		failure.write(w)
		return
	}
	if _, ok := body["settings"].(map[string]any); ok {
		body["settings"] = sealed
	}
	body["_author_id"] = authorID.String()
	var item map[string]any
	var err error
	if len(secretMutations) > 0 {
		item, err = h.createToolkitWithSecrets(r.Context(), projectID, body, secretMutations)
	} else {
		item, err = h.repo.CreateToolkit(r.Context(), projectID, body)
	}
	if err != nil {
		writeToolkitInternalError(w, r, "create_toolkit", "failed to create the toolkit", err)
		return
	}
	h.recordInventoryRefresh(r.Context(), projectID, item)
	item = h.servedToolkit(r.Context(), item)
	writeJSON(w, http.StatusCreated, item)
}

func validateToolkitCreate(body map[string]any) error {
	toolType, _ := body["type"].(string)
	settings, _ := body["settings"].(map[string]any)

	switch toolType {
	case "github":
		if settings == nil {
			return fmt.Errorf("settings is required for github toolkit")
		}
		repo, _ := settings["repository"].(string)
		if repo == "" {
			return fmt.Errorf("settings.repository is required for github toolkit")
		}
		if settings["github_configuration"] == nil {
			return fmt.Errorf("settings.github_configuration is required for github toolkit")
		}
	}
	return nil
}

// Get returns a single toolkit instance.
//
// 404 means the toolkit is not in this project: no row, or an id that cannot
// name one. Any other read failure is a 500. It used to be a 404 too, and the
// web editor, which leaves for the toolkit list on a 404, then sent a person
// away from a toolkit that exists whenever the read failed (issue 3390).
func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	toolkitID := toolkitKey(chi.URLParam(r, "toolkitID"))
	if _, ok := objectids.Param[objectids.ToolkitID](toolkitID); !ok {
		httperr.Write(w, r, slog.Default(), http.StatusNotFound, faults.New(faults.ApiNotFound, fmt.Errorf("%q is not a toolkit id", toolkitID)))
		return
	}
	item, err := h.repo.GetToolkit(r.Context(), projectID, toolkitID)
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, tenantschema.ErrInvalidProjectID) {
		httperr.Write(w, r, slog.Default(), http.StatusNotFound, faults.New(faults.ApiNotFound, err))
		return
	}
	if err != nil {
		writeToolkitInternalError(w, r, "get_toolkit", "failed to read the toolkit", err)
		return
	}
	item = h.servedToolkit(r.Context(), item)
	writeJSON(w, http.StatusOK, item)
}

// Update updates a toolkit instance (handles PUT and PATCH).
// Also handles tool-entity relation changes when body contains has_relation.
func (h *Handler) Update(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	toolkitID := toolkitKey(chi.URLParam(r, "toolkitID"))
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}

	// Detect tool-entity relation operation (add_tool_to / remove_tool_from)
	if _, hasRelation := body["has_relation"]; hasRelation {
		h.updateToolRelation(w, r, projectID, toolkitID, body)
		return
	}
	if refuseOverlongText(w, body) {
		return
	}
	dropRetiredToolkitSettings(body)

	// A body that names a blocked type is refused. A body that omits `type` is
	// not: an update that does not restate the type cannot be used to introduce
	// a blocked one, and refusing it would make an existing toolkit of a
	// newly-blocked type impossible to edit — including impossible to point at
	// something harmless before deleting it.
	updatedType, _ := body["type"].(string)
	if h.refuseBlockedToolkitType(w, r, "update_toolkit", updatedType) {
		return
	}
	// A field the read served as a mark keeps the stored value, for this
	// toolkit and this address only (form_settings.go). First, so every check
	// below judges what is stored.
	sent, _ := body["settings"].(map[string]any)
	storedAddress := toolkitexport.IsWithheld(sent["url"])
	if !h.keepStoredValues(w, r, projectID, toolkitID, updatedType, body) {
		return
	}
	// The connector catalogue (ADR-0044 decision 1): an update that restates
	// the type or replaces the settings configures the connector, so it is
	// judged on what the toolkit becomes (the body's type and settings, the
	// stored ones where the body omits them). A rename is not judged, so an
	// unapproved toolkit can still be renamed and deleted.
	if newSettings, hasSettings := body["settings"].(map[string]any); hasSettings || updatedType != "" {
		if h.refuseUnapprovedUpdate(w, r, projectID, toolkitID, updatedType, newSettings, hasSettings, storedAddress) {
			return
		}
	}
	// An update that changes the TYPE to a file-store type (or to a Remote
	// MCP) and sends no settings keeps the stored settings, so it is judged
	// against them: a toolkit must not become a bucketless pptx or a URL-less
	// MCP through a type-only PATCH (review round 2). A body that restates
	// the type the row already has changes nothing and stays unjudged like a
	// rename, so a stored row that predates the rule can still be renamed by
	// a client that always sends the type (B3 review).
	if _, hasSettings := body["settings"].(map[string]any); !hasSettings && updatedType != "" {
		if judgesRequiredSetting(updatedType) {
			// Fails CLOSED (review round 3): a stored row that cannot be
			// read is not saved unjudged.
			stored, err := h.repo.GetToolkit(r.Context(), projectID, toolkitID)
			if errors.Is(err, pgx.ErrNoRows) {
				httperr.Write(w, r, slog.Default(), http.StatusNotFound, faults.New(faults.ApiNotFound, err))
				return
			}
			if err != nil {
				writeToolkitInternalError(w, r, "update_toolkit", "failed to read the toolkit", err)
				return
			}
			storedSettings := settingsOf(stored)
			if storedSettings == nil {
				storedSettings = map[string]any{}
			}
			storedType, _ := stored["type"].(string)
			if storedType != updatedType && h.refuseMissingRequiredSetting(w, r, newToolkitSave(r, "update_toolkit", body), updatedType, storedSettings) {
				return
			}
		}
		// A type-only change into a family that can write keeps the stored
		// settings, so it is judged against them like a save with settings.
		// A failed read answers with an error: the save is not made unjudged.
		if toolkittargets.HasTargets(updatedType) {
			stored, err := h.repo.GetToolkit(r.Context(), projectID, toolkitID)
			if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, tenantschema.ErrInvalidProjectID) {
				httperr.Write(w, r, slog.Default(), http.StatusNotFound, faults.New(faults.ApiNotFound, err))
				return
			}
			if err != nil {
				writeToolkitInternalError(w, r, "update_toolkit", "failed to read the toolkit", err)
				return
			}
			if storedType, _ := stored["type"].(string); storedType != updatedType &&
				h.refuseMissingAllowedTargets(w, r, newToolkitSave(r, "update_toolkit", body), updatedType, settingsOf(stored)) {
				return
			}
		}
	}
	// Only a body that actually REPLACES settings is validated. UpdateToolkit
	// builds a partial UPDATE (each of `type` and `settings` is independently
	// optional), so a PATCH that merely renames a toolkit carries no settings —
	// and validating a nil map as `{}` would refuse renames of a toolkit that is
	// already broken, which is the one edit most likely to be an attempt to fix
	// it. The type comes from the body when it restates one and from the stored
	// row otherwise; a failed read degrades to the unvalidated save rather than
	// making the toolkit uneditable.
	if settings, ok := body["settings"].(map[string]any); ok && h.refuseToolkitReasoning(w, r, projectID, settings) {
		return
	}
	if settings, ok := body["settings"].(map[string]any); ok {
		if updatedType == "" {
			updatedType = h.storedToolkitType(r.Context(), projectID, toolkitID)
		}
		// UpdateToolkit REPLACES the settings column with this map, so a key
		// the body omits is a key the stored row loses — the same absence
		// that dies at materialization on create (#978). Defaulted here for
		// that reason, and only for keys the body does not mention at all.
		h.applyCatalogueSettingsDefaults(r, "update_toolkit", updatedType, settings)
		if h.refuseUnresolvableToolkitSettings(w, r, newToolkitSave(r, "update_toolkit", body), updatedType, settings) {
			return
		}
	}
	// An update that replaces the settings or restates the type is judged
	// against the type the row holds after it (#2964); a rename is not.
	var secretMutations []configurationapp.HiddenSecretMutation
	if settings, ok := body["settings"].(map[string]any); ok || updatedType != "" {
		if updatedType == "" {
			// Read with its error here: an unknown-type 400 must mean the
			// stored type is unknown, never that the row is missing or the
			// store is down.
			stored, readErr := h.repo.GetToolkit(r.Context(), projectID, toolkitID)
			switch {
			case errors.Is(readErr, pgx.ErrNoRows) || errors.Is(readErr, tenantschema.ErrInvalidProjectID):
				httperr.Write(w, r, slog.Default(), http.StatusNotFound, faults.New(faults.ApiNotFound, readErr))
				return
			case readErr != nil:
				writeToolkitInternalError(w, r, "update_toolkit", "failed to read the toolkit", readErr)
				return
			}
			updatedType, _ = stored["type"].(string)
			// storedToolkitType degraded to "" above, so the settings were
			// judged without a type. The presence rules need none of the
			// configurations graph: apply them now that the type is known,
			// so a failed read cannot let a URL-less Remote MCP through.
			if ok && h.refuseMissingRequiredSetting(w, r, newToolkitSave(r, "update_toolkit", body), updatedType, settings) {
				return
			}
			if ok && h.refuseMissingAllowedTargets(w, r, newToolkitSave(r, "update_toolkit", body), updatedType, settings) {
				return
			}
		}
		sealed, mutations, failure := h.sealToolkitSettings(r.Context(), updatedType, settings)
		if failure != nil {
			failure.write(w)
			return
		}
		if ok {
			body["settings"] = sealed
		}
		secretMutations = mutations
	}
	var item map[string]any
	var err error
	if len(secretMutations) > 0 || h.purgesOnUpdate(body) {
		item, err = h.updateToolkitWithSecrets(
			r.Context(), projectID, toolkitID, body, secretMutations)
	} else {
		item, err = h.repo.UpdateToolkit(r.Context(), projectID, toolkitID, body)
	}
	if err != nil {
		writeToolkitInternalError(w, r, "update_toolkit", "failed to update the toolkit", err)
		return
	}
	if _, replaced := body["settings"]; replaced {
		h.recordInventoryRefresh(r.Context(), projectID, item)
	}
	item = h.servedToolkit(r.Context(), item)
	writeJSON(w, http.StatusOK, item)
}

// keepStoredValues applies keepStoredSettings to an update body. It answers
// false when it wrote the refusal.
func (h *Handler) keepStoredValues(w http.ResponseWriter, r *http.Request, projectID, toolkitID, bodyType string, body map[string]any) bool {
	settings, hasSettings := body["settings"].(map[string]any)
	if raw, present := body["settings"]; present && !hasSettings {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": fmt.Sprintf("settings must be an object, not %s", jsonKind(raw))})
		return false
	}
	if !hasSettings && bodyType == "" {
		return true
	}
	stored, err := h.repo.GetToolkit(r.Context(), projectID, toolkitID)
	switch {
	case errors.Is(err, pgx.ErrNoRows) || errors.Is(err, tenantschema.ErrInvalidProjectID):
		httperr.Write(w, r, slog.Default(), http.StatusNotFound, faults.New(faults.ApiNotFound, err))
		return false
	case err != nil:
		writeToolkitInternalError(w, r, "update_toolkit", "failed to read the toolkit", err)
		return false
	}
	kept, failure := h.keepStoredSettings(r.Context(), stored, bodyType, settings)
	if failure != nil {
		failure.write(w)
		return false
	}
	if hasSettings {
		body["settings"] = kept
	}
	return true
}

func jsonKind(value any) string {
	switch value.(type) {
	case nil:
		return "null"
	case []any:
		return "a list"
	}
	return "a single value"
}

func (h *Handler) updateToolRelation(w http.ResponseWriter, r *http.Request, projectID, toolID string, body map[string]any) {
	ctx := r.Context()
	s, schemaOK := tenantSchema(w, projectID)
	if !schemaOK {
		return
	}
	// Both ids are GUIDs (a number or any other text names no object).
	entityVersionID := guidText(body["entity_version_id"])
	entityID := guidText(body["entity_id"])
	toolID = toolkitKey(toolID)
	// The stored type is always the canonical one, whatever the caller sends
	// (#3349): a pipeline is an application too, and a run reads only
	// toolrelation.EntityType rows, so an attachment stored as `pipeline`
	// showed in the editor and was missing from every run.
	entityType := toolrelation.EntityType
	hasRelation, _ := body["has_relation"].(bool)

	// Guard: block changes to published/embedded versions. The same rules
	// serve the permission trimming report's removals (toolrelation).
	if err := toolrelation.CheckVersionEditable(ctx, h.pool, s, entityVersionID); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": toolrelation.PublishedVersionMessage})
		return
	}

	// An agent installed from the Marketplace keeps the tools its snapshot
	// holds: attaching another one changes its definition (ADR-0051 decision 3).
	// The permission trimming report removes through its own path.
	if marketplace.IsInstalledVersion(ctx, h.pool, s, entityVersionID) {
		writeJSON(w, http.StatusConflict, map[string]any{"error": marketplace.ReadOnlyCode, "msg": marketplace.ReadOnlyMessage})
		return
	}

	if hasRelation {
		selectedTools, hasSelectedTools, err := selectedToolsPayload(body)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		if !hasSelectedTools {
			selectedTools = nil
		}
		keepReady, err := keepReadyPayload(body)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		if err := toolrelation.Attach(ctx, h.pool, s, entityVersionID, entityID, entityType, toolID, selectedTools, keepReady); err != nil {
			writeToolkitInternalError(w, r, "update_tool_relation", "failed to add the tool relation", err)
			return
		}
	} else {
		if _, err := toolrelation.Detach(ctx, h.pool, s, entityVersionID, toolID); err != nil {
			writeToolkitInternalError(w, r, "update_tool_relation", "failed to remove the tool relation", err)
			return
		}
	}
	writeJSON(w, http.StatusCreated, map[string]any{"message": "ok"})
}

// keepReadyPayload reads "Keep ready" of the link off the relation request body
// (ADR-0073). Absent or null is nil: the stored value stays, which is what an
// older client that does not know the key relies on. Anything but true or
// false is refused.
func keepReadyPayload(body map[string]any) (*bool, error) {
	raw, present := body["keep_ready"]
	if !present || raw == nil {
		return nil, nil
	}
	on, ok := raw.(bool)
	if !ok {
		return nil, fmt.Errorf("keep_ready must be true or false")
	}
	return &on, nil
}

// selectedToolsPayload reads the per-mapping `selected_tools` list off the
// relation request body.
//
// ABSENT vs EMPTY, deliberately distinguished (#248). The same body serves two
// different intents on this one route:
//
//   - An ATTACH (`ToolMenu`, and the import/clone paths) sends no
//     `selected_tools` key at all — it has nothing to say about the selection.
//     Treating that as "select nothing" would wipe a selection the user saved
//     earlier, every time the toolkit was re-attached or the same mapping was
//     touched for any other reason.
//   - A SELECTION EDIT sends the full resulting list, and `[]` ("I unchecked
//     the last tool") is a meaningful value that must be stored.
//
// So presence of the key — not its length — decides whether the column is
// written, exactly the distinction `applications.replaceVersionVariables`'
// callers already draw (`hasVariables` on the update path vs `len(...) > 0` on
// the create path). A JSON `null` is treated as absent for the same reason: it
// carries no list.
//
// The value must be a JSON array of strings. Anything else is rejected rather
// than coerced: the column is read back verbatim by
// `applications.fetchVersionDetails` into `version_details.tools[].selected_tools`,
// and the UI indexes it as a string list.
func selectedToolsPayload(body map[string]any) ([]byte, bool, error) {
	raw, present := body["selected_tools"]
	if !present || raw == nil {
		return nil, false, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, false, fmt.Errorf("selected_tools must be an array of tool names")
	}
	names := make([]string, 0, len(list))
	for _, entry := range list {
		name, ok := entry.(string)
		if !ok {
			return nil, false, fmt.Errorf("selected_tools must be an array of tool names")
		}
		names = append(names, name)
	}
	encoded, err := json.Marshal(names)
	if err != nil {
		return nil, false, fmt.Errorf("selected_tools must be an array of tool names")
	}
	return encoded, true, nil
}

// Delete removes a toolkit instance. With a cleanup journal wired the delete is
// ROW-FIRST: one transaction removes the row and records the engine-side
// deletion an application's toolkit owes (an Inventory graph), which a
// reconciler then performs — see toolkit_data.go. The request never waits for
// or depends on the engine.
func (h *Handler) Delete(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	toolkitID := toolkitKey(chi.URLParam(r, "toolkitID"))
	var err error
	purging, canPurge := h.repo.(purgingToolkitRepository)
	switch purger := h.hiddenSecretPurger(); {
	case canPurge && purger != nil:
		// The hidden secrets the row referenced go with it unless something
		// else still references them (#4102).
		err = purging.DeleteToolkitPurging(r.Context(), projectID, toolkitID, h.toolkitCleanup, purger)
	case h.toolkitCleanup != nil:
		err = h.repo.DeleteToolkitRowFirst(r.Context(), projectID, toolkitID, h.toolkitCleanup)
	default:
		err = h.repo.DeleteToolkit(r.Context(), projectID, toolkitID)
	}
	if err != nil {
		writeToolkitInternalError(w, r, "delete_toolkit", "failed to delete the toolkit", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type pgRepo struct {
	pool *pgxpool.Pool
}

type toolkitQueryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// ListTypes reports the toolkit types that the tenant schema holds.
//
// The error is now returned to the caller. Before #381 this function turned a
// failed query into an empty list and a nil error, so the handler could not
// know that the read was lost. The handler continues to serve the static type
// list when the read fails, because the create-toolkit form needs a type list
// to stay usable. The difference is that the handler now records the
// degradation. See the ListTypes handler above.
func (r *pgRepo) ListTypes(ctx context.Context, projectID string) ([]string, error) {
	s, err := tenantschema.Quote(projectID)
	if err != nil {
		return nil, err
	}
	q := fmt.Sprintf(`SELECT DISTINCT type FROM %s.elitea_tools WHERE type != '' ORDER BY type`, s)
	rows, err := r.pool.Query(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("query toolkit types in %q: %w", s, err)
	}
	defer rows.Close()
	types := []string{}
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, fmt.Errorf("scan toolkit type row in %q: %w", s, err)
		}
		types = append(types, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read toolkit type rows in %q: %w", s, err)
	}
	return types, nil
}

// AvailableTools reads the tools that are attached to one toolkit instance.
//
// Every read fault is returned to the caller (#381). Three separate faults were
// discarded here before:
//
//  1. The query itself failed. A dead pool or a missing tenant schema became
//     `[]Tool{}, nil`.
//  2. A row failed to scan. `continue` dropped that row and kept the rest, so a
//     type change in the table could empty the list with no signal at all.
//  3. The row set failed part way through. `rows.Err()` was never read, so a
//     connection that died mid-read looked like the end of the data.
//
// All three now produce an error. Only a real empty result produces an empty
// list, and the empty list is non-nil so that the response encodes as `[]`.
func (r *pgRepo) AvailableTools(ctx context.Context, projectID, toolkitID string) ([]Tool, error) {
	s, err := tenantschema.Quote(projectID)
	if err != nil {
		return nil, err
	}
	q := fmt.Sprintf(`
		SELECT t.id, t.name, t.type, COALESCE(t.description, '')
		FROM %s.entity_tool_mapping etm
		JOIN %s.elitea_tools t ON t.id = etm.tool_id
		WHERE etm.entity_version_id = $1`, s, s)
	rows, err := r.pool.Query(ctx, q, toolkitID)
	if err != nil {
		return nil, fmt.Errorf("query available tools for toolkit %q in %q: %w", toolkitID, s, err)
	}
	return scanTools(rows, fmt.Sprintf("available tools for toolkit %q in %q", toolkitID, s))
}

// DiscoverTools reads the tools that one toolkit type offers. It returns every
// read fault for the same reason that AvailableTools does (#381).
func (r *pgRepo) DiscoverTools(ctx context.Context, projectID, toolkitType string) ([]Tool, error) {
	s, err := tenantschema.Quote(projectID)
	if err != nil {
		return nil, err
	}
	q := fmt.Sprintf(`SELECT id, name, type, COALESCE(description, '') FROM %s.elitea_tools WHERE type = $1 ORDER BY name`, s)
	rows, err := r.pool.Query(ctx, q, toolkitType)
	if err != nil {
		return nil, fmt.Errorf("query discoverable tools of type %q in %q: %w", toolkitType, s, err)
	}
	return scanTools(rows, fmt.Sprintf("discoverable tools of type %q in %q", toolkitType, s))
}

// scanTools reads a four-column tool row set into a slice. A scan fault and a
// row-set fault both stop the read and give an error. The subject names the
// read in the error text.
func scanTools(rows pgx.Rows, subject string) ([]Tool, error) {
	defer rows.Close()
	tools := []Tool{}
	for rows.Next() {
		var t Tool
		if err := rows.Scan(&t.ID, &t.Name, &t.Type, &t.Description); err != nil {
			return nil, fmt.Errorf("scan row %d of %s: %w", len(tools)+1, subject, err)
		}
		tools = append(tools, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read %s: %w", subject, err)
	}
	return tools, nil
}

func (r *pgRepo) ValidateToolkit(ctx context.Context, projectID, toolkitID string) (bool, error) {
	s, err := tenantschema.Quote(projectID)
	if err != nil {
		return false, err
	}

	var settingsStr *string
	q := fmt.Sprintf(`SELECT settings::text FROM %s.elitea_tools WHERE id = $1`, s)
	err = r.pool.QueryRow(ctx, q, toolkitID).Scan(&settingsStr)
	if err != nil {
		return false, fmt.Errorf("toolkit not found")
	}
	if settingsStr == nil {
		return true, nil
	}

	var settings map[string]any
	// settingsStr is a DB JSON column; Unmarshal into map cannot fail for well-formed rows.
	_ = json.Unmarshal([]byte(*settingsStr), &settings)

	// Check if referenced embedding_model config still exists
	if embModel, ok := settings["embedding_model"]; ok && embModel != nil {
		embName := fmt.Sprintf("%v", embModel)
		if embName != "" {
			var configExists bool
			cq := fmt.Sprintf(`SELECT EXISTS(
				SELECT 1 FROM %s.configuration
				WHERE type = 'embedding_model' AND data->>'name' = $1
			)`, s)
			if err := r.pool.QueryRow(ctx, cq, embName).Scan(&configExists); err != nil {
				return false, fmt.Errorf("check embedding model: %w", err)
			}
			if !configExists {
				return false, fmt.Errorf("embedding model '%s' not found", embName)
			}
		}
	}

	return true, nil
}

func (r *pgRepo) ForkToolkit(ctx context.Context, projectID string, body map[string]any) (Tool, error) {
	s, err := tenantschema.Quote(projectID)
	if err != nil {
		return Tool{}, err
	}
	sourceID := guidText(body["source_id"])
	// author_id is copied from the source row, and it has to be.
	//
	// The column is NOT NULL in the tenant table this stack creates
	// (internal/infra/db/migrations/001_initial.sql), and this INSERT did not
	// name it. Every fork therefore died with
	//
	//	null value in column "author_id" of relation "elitea_tools"
	//	violates not-null constraint (SQLSTATE 23502)
	//
	// which the handler turned into a 500 with a fixed message, so the route
	// had never worked and said nothing about why. Found by the repository
	// lifecycle test in repository_integration_test.go.
	//
	// The SOURCE's author is copied rather than the caller's, because this
	// method is given no principal: Handler.ForkToolkit passes the request
	// body through unchanged, and the body carries no `_author_id` the way
	// CreateToolkit's does. Copying the source author is the value that is
	// certainly correct for the row; attributing a fork to the person who
	// forked it needs the principal to reach this seam, which is a change to
	// the handler's contract rather than to this statement.
	q := fmt.Sprintf(`
		INSERT INTO %s.elitea_tools (name, type, description, owner_id, author_id, settings, env_vars, meta, created_at)
		SELECT left(name, $2) || ' (copy)', type, description, owner_id, author_id, settings, env_vars, %s, now() AT TIME ZONE 'UTC'
		FROM %s.elitea_tools WHERE id = $1
		RETURNING id, name, type, COALESCE(description, '')`, s, discoveryoff.CopiedToolkitMetaSQL, s)
	var t Tool
	// The suffix must fit inside the name limit (issue 1968): left() counts characters, as the
	// limit does.
	err = r.pool.QueryRow(ctx, q, sourceID, entitylimits.MaxNameLength-len(" (copy)")).Scan(&t.ID, &t.Name, &t.Type, &t.Description)
	if err != nil {
		return Tool{}, fmt.Errorf("fork toolkit: %w", err)
	}
	if t.Type == "inventory" {
		// A fork starts with automatic refresh off: nobody confirmed it for the
		// copy, and the copy keeps the original's author.
		if err := r.switchOffInventoryRefresh(ctx, s, t.ID); err != nil {
			return Tool{}, fmt.Errorf("fork toolkit: %w", err)
		}
	}
	return t, nil
}

// switchOffInventoryRefresh writes a copy's settings with automatic refresh
// switched off in every source.
func (r *pgRepo) switchOffInventoryRefresh(ctx context.Context, schema, id string) error {
	var raw string
	if err := r.pool.QueryRow(ctx, fmt.Sprintf(`SELECT settings::text FROM %s.elitea_tools WHERE id = $1`, schema), id).Scan(&raw); err != nil {
		return err
	}
	var settings map[string]any
	if err := json.Unmarshal([]byte(raw), &settings); err != nil || settings == nil {
		return nil
	}
	cleaned, err := json.Marshal(refreshapp.WithoutAutoRefresh(settings))
	if err != nil {
		return err
	}
	_, err = r.pool.Exec(ctx, fmt.Sprintf(`UPDATE %s.elitea_tools SET settings = $2::jsonb WHERE id = $1`, schema), id, string(cleaned))
	return err
}

func (r *pgRepo) ListToolkits(ctx context.Context, projectID string, page, pageSize int) ([]map[string]any, int, error) {
	return r.ListToolkitInstances(ctx, projectID, InstanceListFilter{}, page, pageSize)
}

// mcpToolkitPredicate is the server form of the web `isMcpToolkit` rule
// (apps/elitea-web/src/entities/toolkit/model/selectors.ts): type 'mcp', a
// 'mcp_*' type, or meta.mcp boolean true. Keep the two in step. COALESCE keeps
// a NULL meta (or one without the key) false, so NOT(...) still keeps the row.
// It holds a literal %, so never pass it through fmt.Sprintf as the format.
const mcpToolkitPredicate = `(type = 'mcp' OR type LIKE 'mcp\_%' ESCAPE '\' ` +
	`OR COALESCE(meta->'mcp' = 'true'::jsonb, false))`

// likeLiteral escapes LIKE wildcards so user text matches literally.
var likeLiteral = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// instanceWhere builds the WHERE clause (with its leading space) and its
// arguments for filter. Values only ever travel as parameters. The first
// parameter number is 1; the caller appends LIMIT/OFFSET after len(args).
func instanceWhere(filter InstanceListFilter) (string, []any) {
	var conds []string
	var args []any
	if filter.MCP != nil {
		// The typed listing never shows agent-as-tool links, like the legacy
		// toolkits_listing. Without an mcp filter the raw listing is unchanged.
		conds = append(conds, `type <> 'application'`)
		if *filter.MCP {
			conds = append(conds, mcpToolkitPredicate)
		} else {
			conds = append(conds, `NOT `+mcpToolkitPredicate)
		}
	}
	if filter.Query != "" {
		args = append(args, "%"+likeLiteral.Replace(filter.Query)+"%")
		n := strconv.Itoa(len(args))
		conds = append(conds, `(name ILIKE $`+n+` ESCAPE '\' OR COALESCE(description, '') ILIKE $`+n+` ESCAPE '\')`)
	}
	if len(filter.Types) > 0 {
		args = append(args, filter.Types)
		conds = append(conds, `type = ANY($`+strconv.Itoa(len(args))+`::text[])`)
	}
	if len(conds) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

// instanceOrderBy is the list's ORDER BY and the arguments with its binds
// appended. The caller's pinned toolkits and MCPs come first, whatever their
// age, as on the agents, pipelines and skills lists (#3957): "Pin to top" is a
// promise about the order, not only about the Pinned group. A pin is stored
// under the list it was made in (`toolkit` or `mcp`); both name an
// elitea_tools id, so the unfiltered listing (which no web list asks for: the
// Toolkits and MCPs pages always send `mcp`) honours either.
func instanceOrderBy(schema string, filter InstanceListFilter, args []any) (string, []any) {
	const byAge = `created_at DESC NULLS LAST, id DESC`
	if !filter.ActorID.Valid() {
		return byAge, args
	}
	kinds := []string{string(entityfolders.KindToolkit), string(entityfolders.KindMCP)}
	switch {
	case filter.MCP == nil:
	case *filter.MCP:
		kinds = []string{string(entityfolders.KindMCP)}
	default:
		kinds = []string{string(entityfolders.KindToolkit)}
	}
	args = append(args, kinds, filter.ActorID)
	pinned := repos.PinnedFirstSQL(schema, "id", "$"+strconv.Itoa(len(args)-1), "$"+strconv.Itoa(len(args)))
	return pinned + ` DESC, ` + byAge, args
}

func (r *pgRepo) ListToolkitInstances(ctx context.Context, projectID string, filter InstanceListFilter, page, pageSize int) ([]map[string]any, int, error) {
	s, err := tenantschema.Quote(projectID)
	if err != nil {
		return nil, 0, err
	}
	offset := (page - 1) * pageSize
	where, args := instanceWhere(filter)

	// The COUNT carries the same WHERE as the page, so total is the filtered total.
	var total int
	countQ := `SELECT COUNT(*) FROM ` + s + `.elitea_tools` + where
	if err := r.pool.QueryRow(ctx, countQ, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	// Newest first, like the legacy toolkits_listing default (sort_by=created_at,
	// sort_order=desc): a toolkit someone has just created is on page one, not
	// wherever its name sorts in a project of more than one page. id breaks
	// created_at ties (and orders a NULL created_at, which sorts last), so offset
	// paging neither skips nor repeats a row. The count above does not order, so
	// the pin binds follow it only here.
	orderBy, args := instanceOrderBy(s, filter, args)
	limitN := strconv.Itoa(len(args) + 1)
	offsetN := strconv.Itoa(len(args) + 2)
	q := `
		SELECT id, type, name, COALESCE(description,''),
		       COALESCE(settings::text,'{}'), COALESCE(meta::text,'{}'),
		       created_at, author_id
		FROM ` + s + `.elitea_tools` + where + `
		ORDER BY ` + orderBy + ` LIMIT $` + limitN + ` OFFSET $` + offsetN
	args = append(args, pageSize, offset)
	rows, err := r.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	var items []map[string]any
	for rows.Next() {
		var id, typ, name, desc string
		var settingsRaw, metaRaw []byte
		var createdAt any
		var authorID *objectids.UserID // typed: a uuid read into any is sent as 16 numbers
		if err := rows.Scan(&id, &typ, &name, &desc, &settingsRaw, &metaRaw, &createdAt, &authorID); err != nil {
			continue
		}
		var settings, meta any
		// DB columns are valid JSON; Unmarshal into any cannot fail for well-formed rows.
		_ = json.Unmarshal(settingsRaw, &settings)
		_ = json.Unmarshal(metaRaw, &meta)
		items = append(items, map[string]any{
			"id":                         id,
			"type":                       typ,
			"name":                       name,
			"description":                desc,
			"settings":                   storedSettings{settings},
			"meta":                       meta,
			"discovery_off":              discoveryOffOf(typ, meta),
			"discovery_weak_description": chatdiscovery.WeakDescription(name, desc),
			"created_at":                 createdAt,
			"author_id":                  authorID,
		})
	}
	return items, total, nil
}

// dropRetiredToolkitSettings removes the retired `pgvector_configuration`
// key from a save body's settings (application/configurations/retired.go).
// The key is accepted and discarded rather than refused, so an older client
// that still sends it, usually as null, keeps saving.
func dropRetiredToolkitSettings(body map[string]any) {
	if settings, ok := body["settings"].(map[string]any); ok {
		body["settings"] = configurationapp.WithoutRetiredToolkitSettings(settings)
	}
}

// redactSettings returns a deep copy of settings with credential-like values
// removed. Toolkit configuration is not a secret transport; execution code
// reads the stored JSON directly and must never depend on this API response.
// The retired `pgvector_configuration` key, which a toolkit saved before its
// retirement may still hold, is never served either.
func redactSettings(value any) any {
	switch v := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, nested := range v {
			if key == configurationapp.RetiredPgvectorToolkitSetting {
				continue
			}
			// A `{{secret.NAME}}` reference POINTS at a secret; it is not one. Dropping it
			// hid a saved Authorization header and a saved Client Secret from the edit
			// form, which then re-saved the toolkit without them (#2116, #2126).
			// The discovered tool schemas hold tool and argument NAMES (`token`, `password`), never values.
			if key == mcpToolSchemasSetting {
				out[key] = nested
				continue
			}
			if isSensitiveSettingKey(key) && !isSecretReferenceValue(nested) {
				continue
			}
			out[key] = redactSettings(nested)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, nested := range v {
			out[i] = redactSettings(nested)
		}
		return out
	default:
		return value
	}
}

// mcpToolSchemasSetting is the settings key the web "Load Tools" stores each discovered MCP tool's input schema under.
const mcpToolSchemasSetting = "available_mcp_tool_schemas"

// secretReferencePattern matches one `{{secret.NAME}}` reference.
var secretReferencePattern = regexp.MustCompile(`\{\{secret\.[A-Za-z0-9_]+\}\}`)

// authSchemeResidue is what may stand around a reference in a served header
// value: an HTTP auth scheme word and spaces, so `Bearer {{secret.token}}` reads
// back as typed. Any other residue could be a literal credential.
var authSchemeResidue = regexp.MustCompile(`(?i)^\s*(bearer|basic|token|bot|apikey)?\s*$`)

// isSecretReferenceValue reports whether a settings value holds only secret
// references (plus at most an auth scheme word), the one form that is safe to
// serve under a credential-like key.
func isSecretReferenceValue(value any) bool {
	text, ok := value.(string)
	if !ok || !secretReferencePattern.MatchString(text) {
		return false
	}
	return authSchemeResidue.MatchString(secretReferencePattern.ReplaceAllString(text, ""))
}

// isSensitiveSettingKey delegates to the word-based classifier in
// secret_settings_key.go. It used to match by SUBSTRING, which removed
// `max_tokens` and `toolkit_configuration_max_tokens` from every toolkit read
// (#705). Read that file before changing this rule.
func isSensitiveSettingKey(key string) bool {
	return IsSecretSettingKey(key)
}

// tenantOwnerID converts a tenant project id into the GUID written to the
// tenant tables' owner_id column. The p_<32 hex> schema name is the project id,
// so a schema we can address is by definition a project id we can store.
func tenantOwnerID(projectID string) (objectids.ProjectID, error) {
	ownerID, ok := objectids.Param[objectids.ProjectID](projectID)
	if !ok {
		return objectids.ProjectID{}, fmt.Errorf("create toolkit: %q is not a project id", projectID)
	}
	return ownerID, nil
}

// createToolkitInsertSQL builds the elitea_tools INSERT for one tenant schema.
//
// owner_id is the OWNING PROJECT id, not the creating user. author_id is the
// creating user. The two are different columns because they are different
// things, and copying author_id into owner_id would write a user id into a
// project-id column. Evidence, in order of weight:
//
//   - The legacy runtime's tenant tables that DO have owner_id store the
//     project id there: every row of p_1.applications in the legacy database
//     has owner_id = 1, and legacy elitea_core queries filter with
//     `Skill.owner_id == project_id` and construct rows with
//     `{'owner_id': project_id}` (utils/skill_utils.py:1066,1114;
//     utils/application_utils.py:273).
//   - Publishing writes `{'owner_id': public_project_id, 'shared_owner_id':
//     src['project_id']}` (utils/publish_utils.py:1010-1011) — both halves of
//     the owner_id/shared_owner_id pair are project ids.
//   - elitea_tools' own sibling column shared_owner_id is unambiguously a
//     project id (utils/fork.py:143-146 uses it as parent_project_id), and
//     owner_id is the same name without the "shared" qualifier.
//   - ForkToolkit already carries owner_id across a same-schema copy
//     (handler.go, `SELECT ... owner_id ... FROM %s.elitea_tools`), which is
//     only coherent if the value is a property of the project, not of the
//     user who happens to be forking.
//
// The tenant table declares owner_id NOT NULL with no default
// (internal/infra/db/migrations/001_initial.sql), so the INSERT always binds it.
//
// %s, not %q: `schema` arrives ALREADY quoted from tenantschema.Quote — %q
// here would wrap the quotes in quotes and name no such schema.
func createToolkitInsertSQL(schema string) string {
	return fmt.Sprintf(`
		INSERT INTO %s.elitea_tools (name, type, description, settings, meta, owner_id, author_id, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, now() AT TIME ZONE 'UTC')
		RETURNING id, type, name, COALESCE(description,''),
		          COALESCE(settings::text,'{}'), COALESCE(meta::text,'{}'),
		       created_at, author_id`, schema)
}

func (r *pgRepo) CreateToolkit(ctx context.Context, projectID string, body map[string]any) (map[string]any, error) {
	return r.createToolkit(ctx, r.pool, projectID, body)
}

func (r *pgRepo) CreateToolkitTx(
	ctx context.Context,
	tx pgx.Tx,
	projectID string,
	body map[string]any,
) (map[string]any, error) {
	return r.createToolkit(ctx, tx, projectID, body)
}

func (r *pgRepo) createToolkit(
	ctx context.Context,
	queryer toolkitQueryer,
	projectID string,
	body map[string]any,
) (map[string]any, error) {
	s, err := tenantschema.Quote(projectID)
	if err != nil {
		return nil, err
	}
	name, _ := body["name"].(string)
	typ, _ := body["type"].(string)
	desc, _ := body["description"].(string)
	authorText, _ := body["_author_id"].(string)
	author, known := objectids.Param[objectids.UserID](authorText)
	if !known {
		return nil, errors.New("create toolkit: the author is not a user id")
	}

	settingsJSON, _ := json.Marshal(body["settings"])
	if settingsJSON == nil || string(settingsJSON) == "null" {
		settingsJSON = []byte("{}")
	}
	// Only the switch turns an MCP toolkit on, so a copied meta cannot.
	if meta, ok := body["meta"].(map[string]any); ok && !discoveryoff.Off(meta) {
		meta = maps.Clone(meta)
		discoveryoff.Drop(meta)
		body["meta"] = meta
	}
	metaJSON, _ := json.Marshal(body["meta"])
	if metaJSON == nil || string(metaJSON) == "null" {
		metaJSON = []byte("{}")
	}
	// owner_id is the OWNING PROJECT, not the creating user — see
	// createToolkitInsertSQL for the evidence. author_id already carries the
	// principal; the project is exactly the tenant schema we are writing into.
	ownerID, err := tenantOwnerID(projectID)
	if err != nil {
		return nil, err
	}

	q := createToolkitInsertSQL(s)
	var id, retType, retName, retDesc string
	var settingsRaw, metaRaw []byte
	var createdAt any
	var authorID *objectids.UserID // typed: a uuid read into any is sent as 16 numbers
	row := queryer.QueryRow(ctx, q, name, typ, desc, string(settingsJSON), string(metaJSON), ownerID, author)
	err = row.Scan(
		&id, &retType, &retName, &retDesc, &settingsRaw, &metaRaw,
		&createdAt, &authorID)
	if err != nil {
		return nil, fmt.Errorf("create toolkit: %w", err)
	}
	var settings, meta any
	// DB columns are valid JSON; Unmarshal into any cannot fail for well-formed rows.
	_ = json.Unmarshal(settingsRaw, &settings)
	_ = json.Unmarshal(metaRaw, &meta)
	return map[string]any{
		"id":                         id,
		"type":                       retType,
		"name":                       retName,
		"description":                retDesc,
		"settings":                   storedSettings{settings},
		"meta":                       meta,
		"discovery_off":              discoveryOffOf(typ, meta),
		"discovery_weak_description": chatdiscovery.WeakDescription(retName, retDesc),
		"created_at":                 createdAt,
		"author_id":                  authorID,
	}, nil
}

func (r *pgRepo) GetToolkit(ctx context.Context, projectID, toolkitID string) (map[string]any, error) {
	s, err := tenantschema.Quote(projectID)
	if err != nil {
		return nil, err
	}
	q := fmt.Sprintf(`
		SELECT t.id, t.type, t.name, COALESCE(t.description,''),
		       COALESCE(t.settings::text,'{}'), COALESCE(t.meta::text,'{}'),
		       t.created_at, t.author_id,
		       COALESCE(u.id, '00000000-0000-0000-0000-000000000000'::uuid), COALESCE(u.email, ''), COALESCE(u.name, '')
		FROM %s.elitea_tools t
		LEFT JOIN public.auth_core__user u ON u.id = t.author_id
		WHERE t.id = $1`, s)
	var id, typ, name, desc string
	var settingsRaw, metaRaw []byte
	var createdAt any
	var authorID *objectids.UserID // typed: a uuid read into any is sent as 16 numbers
	var uID objectids.UserID
	var uEmail, uName string
	if err := r.pool.QueryRow(ctx, q, toolkitID).Scan(
		&id, &typ, &name, &desc, &settingsRaw, &metaRaw,
		&createdAt, &authorID,
		&uID, &uEmail, &uName); err != nil {
		return nil, fmt.Errorf("get toolkit: %w", err)
	}
	var settings, meta any
	// DB columns are valid JSON; Unmarshal into any cannot fail for well-formed rows.
	_ = json.Unmarshal(settingsRaw, &settings)
	_ = json.Unmarshal(metaRaw, &meta)

	author := map[string]any{"id": uID.String(), "email": uEmail, "name": uName}

	// toolkit_name is the identifier the RUNTIME addresses this toolkit's tools
	// by, and the runtime is the only authority on it — so it comes from the
	// one shared rule (internal/toolkitnaming) that index admission, the
	// tool-run path, the built-in name deriver, the Python worker's SDK adapter
	// and the web client all apply.
	//
	// This route used to keep alphanumerics ONLY. The rule everywhere else
	// keeps `_`, `.` and `-` and then folds `.` into `_`, so for any toolkit
	// whose name carried one of those three this route reported a name no
	// runtime path uses: a toolkit called "autotest github toolkit.v1" was
	// reported as `autotestgithubtoolkitv1` and addressed as
	// `autotestgithubtoolkit_v1`. The type is passed as well because a row with
	// an empty name is addressed by its type, which the previous copy rendered
	// as an empty string.
	sanitizedName := toolkitnaming.RuntimeName(name, typ)

	result := map[string]any{
		"id":                         id,
		"type":                       typ,
		"name":                       name,
		"toolkit_name":               sanitizedName,
		"description":                desc,
		"settings":                   storedSettings{settings},
		"meta":                       meta,
		"discovery_off":              discoveryOffOf(typ, meta),
		"discovery_weak_description": chatdiscovery.WeakDescription(name, desc),
		"created_at":                 createdAt,
		"author_id":                  authorID,
		"author":                     author,
		"agent_type":                 nil,
		"online":                     nil,
	}
	return result, nil
}

func (r *pgRepo) UpdateToolkit(ctx context.Context, projectID, toolkitID string, body map[string]any) (map[string]any, error) {
	return r.updateToolkit(ctx, r.pool, projectID, toolkitID, body)
}

func (r *pgRepo) UpdateToolkitTx(
	ctx context.Context,
	tx pgx.Tx,
	projectID string,
	toolkitID string,
	body map[string]any,
) (map[string]any, error) {
	return r.updateToolkit(ctx, tx, projectID, toolkitID, body)
}

func (r *pgRepo) updateToolkit(
	ctx context.Context,
	queryer toolkitQueryer,
	projectID string,
	toolkitID string,
	body map[string]any,
) (map[string]any, error) {
	s, err := tenantschema.Quote(projectID)
	if err != nil {
		return nil, err
	}
	// Build partial update from provided fields.
	var setClauses []string
	var args []any
	argIdx := 1
	if v, ok := body["name"]; ok {
		setClauses = append(setClauses, fmt.Sprintf("name = $%d", argIdx))
		args = append(args, v)
		argIdx++
	}
	if v, ok := body["type"]; ok {
		setClauses = append(setClauses, fmt.Sprintf("type = $%d", argIdx))
		args = append(args, v)
		argIdx++
	}
	if v, ok := body["description"]; ok {
		setClauses = append(setClauses, fmt.Sprintf("description = $%d", argIdx))
		args = append(args, v)
		argIdx++
	}
	if v, ok := body["settings"]; ok {
		b, _ := json.Marshal(v)
		setClauses = append(setClauses, fmt.Sprintf("settings = $%d", argIdx))
		args = append(args, string(b))
		argIdx++
	}
	if v, ok := body["meta"]; ok {
		b, _ := json.Marshal(v)
		// A general save never writes Auto-discovery: the stored value stays
		// whatever the client sent (ADR-0080); its own route writes it.
		setClauses = append(setClauses, fmt.Sprintf(
			"meta = CASE WHEN jsonb_typeof($%[1]d::jsonb) = 'object' THEN ($%[1]d::jsonb - '%[2]s') || "+
				"CASE WHEN meta ? '%[2]s' THEN jsonb_build_object('%[2]s', meta -> '%[2]s') ELSE '{}'::jsonb END "+
				"ELSE $%[1]d::jsonb END",
			argIdx, discoveryoff.MetaKey))
		args = append(args, string(b))
		argIdx++
	}
	if len(setClauses) == 0 {
		return r.GetToolkit(ctx, projectID, toolkitID)
	}
	args = append(args, toolkitID)
	q := fmt.Sprintf(`
		UPDATE %s.elitea_tools SET %s WHERE id = $%d
		RETURNING id, type, name, COALESCE(description,''),
		          COALESCE(settings::text,'{}'), COALESCE(meta::text,'{}'),
		          created_at, author_id`,
		s, strings.Join(setClauses, ", "), argIdx)
	var id, typ, name, desc string
	var settingsRaw, metaRaw []byte
	var createdAt any
	var authorID *objectids.UserID // typed: a uuid read into any is sent as 16 numbers
	if err := queryer.QueryRow(ctx, q, args...).Scan(
		&id, &typ, &name, &desc, &settingsRaw, &metaRaw,
		&createdAt, &authorID); err != nil {
		return nil, fmt.Errorf("update toolkit: %w", err)
	}
	var settings, meta any
	// DB columns are valid JSON; Unmarshal into any cannot fail for well-formed rows.
	_ = json.Unmarshal(settingsRaw, &settings)
	_ = json.Unmarshal(metaRaw, &meta)
	return map[string]any{
		"id":                         id,
		"type":                       typ,
		"name":                       name,
		"description":                desc,
		"settings":                   storedSettings{settings},
		"meta":                       meta,
		"discovery_off":              discoveryOffOf(typ, meta),
		"discovery_weak_description": chatdiscovery.WeakDescription(name, desc),
		"created_at":                 createdAt,
		"author_id":                  authorID,
	}, nil
}

// DeleteToolkit is the delete without a cleanup journal (no engine-side
// deletion is recorded). The toolkit's registry indexes are still tombstoned
// with the row (toolkit_data.go), so the path is the row-first one with a nil
// journal.
func (r *pgRepo) DeleteToolkit(ctx context.Context, projectID, toolkitID string) error {
	return r.DeleteToolkitRowFirst(ctx, projectID, toolkitID, nil)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	// Response is already committed; encoding errors cannot be surfaced to the client.
	_ = json.NewEncoder(w).Encode(v)
}

func WithDiscovery(source discovery.UseCase) Option { return func(h *Handler) { h.discovery = source } }
func (h *Handler) DiscoveryAvailable() bool         { return h != nil && h.discovery != nil }

// refuseOverlongText answers 400 when the body's name or description is over
// the shared limits (issue 1968). The refusal names the field and the limit.
func refuseOverlongText(w http.ResponseWriter, body map[string]any) bool {
	if err := entitylimits.CheckBody(body); err != nil {
		apierr.Write(w, err)
		return true
	}
	return false
}

// discoveryOffOf reads the Auto-discovery setting of a toolkit from its meta,
// for the read shapes (ADR-0080). An MCP toolkit that nobody switched on is off.
func discoveryOffOf(toolkitType string, meta any) bool {
	object, _ := meta.(map[string]any)
	return discoveryoff.ToolkitOff(toolkitType, object)
}
