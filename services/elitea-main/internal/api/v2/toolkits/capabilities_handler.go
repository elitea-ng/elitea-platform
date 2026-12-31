package toolkits

import (
	"context"
	"log/slog"
	"net/http"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/internaltools"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/keepready"
)

// WithWorkerImplementation supplies the plain name ("rust", the only worker
// since the Python worker's removal) of the worker image this deployment runs, for RuntimeCapabilities to serve as-is.
//
// It is a bare string, not the ToolkitCapabilitySource interface
// WithWorkerCapability takes, because RuntimeCapabilities' job is different:
// WithWorkerCapability answers "can THIS type run", per type, already folded
// into ListTypeSchemas' metadata.hidden. RuntimeCapabilities answers "which
// worker is this", once, so a client that already has a type's metadata can
// still tell which worker answers without re-deriving it from which types
// happen to be hidden — and so it can answer for the internal
// chat tools below, which the toolkit catalogue does not cover at all.
//
// Left unset, the field stays "", and RuntimeCapabilities serves it as-is
// rather than guessing: an empty string is a visible "this deployment did not
// say" a client can flag, where a guessed default would misreport silently.
func WithWorkerImplementation(implementation string) Option {
	return func(h *Handler) { h.workerImplementation = implementation }
}

// WithImageGenerationModel supplies the deployment's image generation model
// (#1969): the registry name the Rust worker's image_generation tool asks the
// gateway for. The worker and elitea-main read the SAME Helm value, so
// RuntimeCapabilities reports image_generation available exactly when the
// worker can serve it. Empty: no image model, the toggle renders disabled.
func WithImageGenerationModel(model string) Option {
	return func(h *Handler) { h.imageGenerationModel = strings.TrimSpace(model) }
}

// ProjectImageModelSource names the image model one project runs the
// image_generation tool on, "" when it has none (issue 4233). The project's own
// model, a shared model the project holds a grant for, or its default among them.
type ProjectImageModelSource interface {
	ProjectImageModel(ctx context.Context, projectID objectids.ProjectID) (string, error)
}

// WithProjectImageModels supplies the project-scoped image model answer
// RuntimeCapabilities gives when the request names a project. Without it the
// answer stays the deployment's, which is what it was before the project
// parameter existed.
func WithProjectImageModels(source ProjectImageModelSource) Option {
	return func(h *Handler) { h.projectImageModels = source }
}

// ProjectWebSearchSource says whether one project can run a web search: a
// search provider is enabled by the platform and has its key, from the
// project's own configuration or a shared one. It answers yes or no, never
// which provider or key. The zero project asks for the deployment's answer.
type ProjectWebSearchSource interface {
	ProjectWebSearchConnected(ctx context.Context, projectID objectids.ProjectID) (bool, error)
	// ProjectWebToolkitAllowed says whether the platform and the project allow
	// the `web` toolkit type, which the module is made of.
	ProjectWebToolkitAllowed(ctx context.Context, projectID objectids.ProjectID) (bool, error)
}

// WithProjectWebSearch supplies the Web search module's availability
// (`web_search`). Without it the module reads unavailable: the web client
// offers the switch only on a positive answer.
func WithProjectWebSearch(source ProjectWebSearchSource) Option {
	return func(h *Handler) { h.projectWebSearch = source }
}

// WithAllowProjectOwnLLMs states the deployment's project-own-LLM policy
// (ELITEA_ALLOW_PROJECT_OWN_LLMS), which RuntimeCapabilities serves as
// allow_project_own_llms. Without it the field is absent: a client then keeps
// what it offers, as it did before the field existed. The composition root
// passes it only when Configurations is enabled, because only then is the
// policy a setting of the deployment rather than the zero value of a struct.
func WithAllowProjectOwnLLMs(allowed bool) Option {
	return func(h *Handler) { h.allowProjectOwnLLMs = &allowed }
}

// WithCodeSandbox states the languages the deployment's code sandbox serves
// (the supervisor profiles the worker's Code node and run_analysis_code use):
// "python", "javascript", "typescript", "rust". The chart derives the list
// from the worker's sandboxRuntimes, so RuntimeCapabilities reports pyodide
// available, and names the languages, exactly when the worker can serve its
// run_code tool. Empty: the toggle renders disabled with a reason. Blank and
// duplicate entries are dropped; the order is the sandbox's own.
func WithCodeSandbox(languages []string) Option {
	return func(h *Handler) { h.codeSandboxLanguages = internaltools.SandboxLanguages(languages) }
}

// ChatDiscoverySource says whether Auto-discovery in chats is available
// (ADR-0080): "" when it is, otherwise one reason: "platform_forbidden",
// "project_off" or "nothing_to_find". It answers only for the installation
// when no project is named.
type ChatDiscoverySource interface {
	PlatformReason(ctx context.Context) string
	Reason(ctx context.Context, projectID objectids.ProjectID) string
}

// WithChatDiscovery supplies the Auto-discovery answer of RuntimeCapabilities
// (`chat_discovery`). Without it the field is absent and a client keeps
// offering the toggle as it did before the field existed.
func WithChatDiscovery(source ChatDiscoverySource) Option {
	return func(h *Handler) { h.chatDiscovery = source }
}

// internalToolCapability names one of the platform's toggleable internal chat
// tools and whether the CONFIGURED worker runs it for real.
type internalToolCapability struct {
	name          string
	rustAvailable bool
}

// platformInternalTools is the source of truth RuntimeCapabilities reports
// from, restated here rather than imported: the names are the agent-form
// toggle catalogue apps/elitea-web/src/features/agents/lib/internalTools.ts
// keys them by, and the availability is what
// services/elitea-worker-rust/src/agents/internal_tools.rs actually serves:
//
//   - planner, lazy_tools_mode (Smart Tools Selection) and attachments are
//     served natively (libs/rust/agent-runtime planner.rs and lazy_tools.rs;
//     the worker's attachment_tools.rs);
//   - data_analysis is served as structured table tools over CSV, JSON and
//     Excel attachments (and, with a sandbox, free-form code; ADR-0033);
//   - subagents (#1226) is served by the runtime's read-only sub-agents
//     (libs/rust/agent-runtime subagents/);
//   - skills_builder and project_context_builder (#940 A8) are served by the
//     native runtime's SkillsBuilderTool/ProjectContextBuilderTool, which
//     write through the claim-bound content listener;
//   - image_generation (#1969) is served when the deployment names an image
//     model (WithImageGenerationModel); RuntimeCapabilities overrides its
//     rustAvailable below, so it is false here;
//   - pyodide (the Code sandbox toggle, stored under its old name) is served
//     as the run_code tool through the platform's code sandbox, the one the
//     Code node and run_analysis_code use, in whatever languages the
//     deployment's sandbox serves; RuntimeCapabilities overrides its
//     rustAvailable below from WithCodeSandbox, so it is false here;
//   - internal_mcp is served via unified mcp_elitea_internal_builder across
//     all platform resources (agents, pipelines, toolkits, MCPs, skills,
//     project context);
//   - swarm is recognized and SKIPPED (PLATFORM_INTERNAL_TOOLS,
//     agent_internal_tool_skipped), so it stays rustAvailable: false and renders
//     disabled-with-a-reason instead of silently doing nothing (#866).
//
// ask_user, the Rust worker's clarification tool, is not a user-facing
// Modules toggle and is intentionally not listed.
//
// A Rust port that lands another of these moves it to rustAvailable: true
// HERE — the same change internal_tools.rs itself needs, so a partial port
// cannot silently under-report through this endpoint by one release lagging
// the other.
var platformInternalTools = []internalToolCapability{
	{name: "image_generation", rustAvailable: false},
	{name: "data_analysis", rustAvailable: true},
	{name: "internal_mcp", rustAvailable: true},
	{name: "planner", rustAvailable: true},
	{name: "swarm", rustAvailable: false},
	{name: "lazy_tools_mode", rustAvailable: true},
	{name: "attachments", rustAvailable: true},
	{name: "skills_builder", rustAvailable: true},
	{name: "project_context_builder", rustAvailable: true},
	{name: "pyodide", rustAvailable: false},
	{name: "subagents", rustAvailable: true},
	// web_search (the Web search module) is Main's own: it becomes a `web`
	// toolkit when a run starts (agentexecution freezeWebSearchModule), so no
	// worker serves it by name; RuntimeCapabilities answers from the provider
	// source below, whatever the worker.
	{name: "web_search", rustAvailable: false},
}

// RuntimeCapabilitiesResponse is RuntimeCapabilities' wire shape.
type RuntimeCapabilitiesResponse struct {
	// Worker is the plain worker name this deployment runs: "rust", or ""
	// when the composition root never stated one (see
	// WithWorkerImplementation).
	Worker string `json:"worker"`
	// InternalTools maps each toggleable internal chat tool
	// (apps/elitea-web's internalTools.ts catalogue) to whether the
	// CONFIGURED worker actually runs it, rather than skipping it silently.
	InternalTools map[string]bool `json:"internal_tools"`
	// HiddenToolkitTypes lists every catalogued toolkit type the configured
	// worker cannot build — the same verdict ListTypeSchemas already folds
	// into each type's metadata.hidden, restated here as one flat list so a
	// client can answer "what is hidden and why" without re-deriving it from
	// fifty-two individual type schemas.
	HiddenToolkitTypes []string `json:"hidden_toolkit_types"`
	// CodeSandboxLanguages are the languages the deployment's code sandbox
	// serves, the ones the run_code tool offers; empty when pyodide is
	// unavailable.
	CodeSandboxLanguages []string `json:"code_sandbox_languages"`
	// AllowProjectOwnLLMs is the deployment's project-own-LLM policy: false
	// when a project other than the public one may not define its own models
	// (the model is then not offered and its card reads "Not usable"). Absent
	// when the deployment states no policy; a client keeps its "Add model"
	// button then.
	AllowProjectOwnLLMs *bool `json:"allow_project_own_llms,omitempty"`
	// InternalToolTokens maps a built-in module to about how many tokens its
	// tool definitions add to a model request (ADR-0073). A module without a
	// measured size is left out. The agent page shows the number beside "Keep
	// ready"; the formula is keepready.TokensOfBytes and lives only there.
	InternalToolTokens map[string]int `json:"internal_tool_tokens"`
	// InternalToolReasons says why an internal tool is false when the reason
	// is not the usual one (client contract 2.3). Today only web_search:
	// "toolkit_type_not_allowed" when the platform or the project does not
	// allow the `web` toolkit type. Absent otherwise.
	InternalToolReasons map[string]string `json:"internal_tool_reasons,omitempty"`
	// ChatDiscovery says whether the chat's Auto-discovery (the Orchestrator
	// toggle) is available for the request's project, and why not when it is
	// not (client contract 2.8). Absent when the deployment states no answer.
	ChatDiscovery *ChatDiscoveryAnswer `json:"chat_discovery,omitempty"`
}

// ChatDiscoveryAnswer is the wire shape of RuntimeCapabilitiesResponse.ChatDiscovery.
type ChatDiscoveryAnswer struct {
	Available bool `json:"available"`
	// Reason is "platform_forbidden", "project_off" or "nothing_to_find" when
	// Available is false, and absent otherwise.
	Reason string `json:"reason,omitempty"`
}

// RuntimeCapabilities serves which worker this deployment runs and what it
// cannot do — the answer #865 and #866 found nothing in the product could
// give. Before this endpoint, a type or an internal tool the worker could not
// run either disappeared (toolkit tiles, filtered by metadata.hidden client
// side) or ran silently as a no-op (internal tools,
// agent_internal_tool_skipped in the Rust worker's own logs, which no UI
// surfaces): a user could not tell "not offered" from "not deployed yet" from
// "misconfigured", and had no route to ask.
//
// It answers from the SAME two inputs ListTypeSchemas' worker-capability
// column already reads (WithWorkerImplementation, WithWorkerCapability), so
// this endpoint and that column cannot disagree about which worker is
// running or which types it hides.
//
// internal_tools defaults every listed tool to AVAILABLE when
// workerImplementation is "" (WithWorkerImplementation never wired) — the
// same "unset means most permissive, not most restrictive" rule
// WithWorkerCapability's own nil case follows (see its doc comment): only
// "rust", stated explicitly, turns a tool off. main.go always wires "rust",
// so "" here means the composition root left this Option out.
func (h *Handler) RuntimeCapabilities(w http.ResponseWriter, r *http.Request) {
	imageModel := h.imageGenerationModelFor(r)
	webSearch, webTypeBlocked := h.webSearchStateFor(r)
	internalTools := make(map[string]bool, len(platformInternalTools))
	for _, tool := range platformInternalTools {
		available := true
		if tool.name == "web_search" {
			internalTools[tool.name] = webSearch
			continue
		}
		if h.workerImplementation == "rust" {
			available = tool.rustAvailable
			switch tool.name {
			case "image_generation":
				available = imageModel != ""
			case "pyodide":
				available = internaltools.SandboxAvailable(h.workerImplementation, h.codeSandboxLanguages)
			}
		}
		internalTools[tool.name] = available
	}

	hidden := make([]string, 0, len(h.catalogueToolkitTypes()))
	for _, toolkitType := range h.catalogueToolkitTypes() {
		if supported, _ := h.supportsToolkitType(toolkitType); !supported {
			hidden = append(hidden, toolkitType)
		}
	}

	var reasons map[string]string
	if webTypeBlocked {
		reasons = map[string]string{"web_search": "toolkit_type_not_allowed"}
	}
	writeJSON(w, http.StatusOK, RuntimeCapabilitiesResponse{
		InternalToolReasons:  reasons,
		Worker:               h.workerImplementation,
		InternalTools:        internalTools,
		HiddenToolkitTypes:   hidden,
		CodeSandboxLanguages: h.reportedCodeSandboxLanguages(),
		AllowProjectOwnLLMs:  h.allowProjectOwnLLMs,
		InternalToolTokens:   keepready.ModuleTokens(),
		ChatDiscovery:        h.chatDiscoveryFor(r),
	})
}

// chatDiscoveryFor answers Auto-discovery for the request's project (the one
// the route's gate admitted), or for the installation alone when it names
// none. A project id that does not parse is answered as no project.
func (h *Handler) chatDiscoveryFor(r *http.Request) *ChatDiscoveryAnswer {
	if h.chatDiscovery == nil {
		return nil
	}
	reason := ""
	if projectID, ok := objectids.Param[objectids.ProjectID](r.URL.Query().Get("project_id")); ok {
		reason = h.chatDiscovery.Reason(r.Context(), projectID)
	} else {
		reason = h.chatDiscovery.PlatformReason(r.Context())
	}
	return &ChatDiscoveryAnswer{Available: reason == "", Reason: reason}
}

// reportedCodeSandboxLanguages is the sandbox's language list as the endpoint
// serves it: never nil (a JSON array, not null), and empty on a worker other
// than "rust" stated explicitly, which does not serve the tool.
func (h *Handler) reportedCodeSandboxLanguages() []string {
	if h.workerImplementation == "rust" || h.workerImplementation == "" {
		return append([]string{}, h.codeSandboxLanguages...)
	}
	return []string{}
}

// imageGenerationModelFor is the image model the answer is about: the
// deployment's, or, when the request names a project, the deployment's or that
// project's own. The project is the one the route's gate admitted (a member of
// it, see runtimeCapabilitiesRoute in internal/api), so naming a project here
// never reads another project's models. A failed read of the project's models
// leaves the deployment's answer rather than failing the capabilities read:
// the toggle is then as it was before a project could have a model.
func (h *Handler) imageGenerationModelFor(r *http.Request) string {
	if h.imageGenerationModel != "" {
		return h.imageGenerationModel
	}
	raw := r.URL.Query().Get("project_id")
	if raw == "" || h.projectImageModels == nil {
		return ""
	}
	projectID, ok := objectids.Param[objectids.ProjectID](raw)
	if !ok {
		return ""
	}
	model, err := h.projectImageModels.ProjectImageModel(r.Context(), projectID)
	if err != nil {
		slog.WarnContext(r.Context(), "runtime capabilities: project image model unavailable",
			"project_id", projectID.String(), "err", err)
		return ""
	}
	return model
}

// webSearchStateFor answers the Web search module for the request's project
// (the one the route's gate admitted), or the deployment's when it names none:
// whether it can be switched on, and whether the reason it cannot is that the
// platform or the project does not allow the `web` toolkit type. It is false
// when no source is wired, when the project id does not parse, and when a read
// fails: the module's switch needs a positive answer, and the answer never
// names a provider.
func (h *Handler) webSearchStateFor(r *http.Request) (connected, typeBlocked bool) {
	if h.projectWebSearch == nil {
		return false, false
	}
	var projectID objectids.ProjectID
	if raw := r.URL.Query().Get("project_id"); raw != "" {
		parsed, ok := objectids.Param[objectids.ProjectID](raw)
		if !ok {
			return false, false
		}
		projectID = parsed
	}
	allowed, err := h.projectWebSearch.ProjectWebToolkitAllowed(r.Context(), projectID)
	if err != nil {
		slog.WarnContext(r.Context(), "runtime capabilities: web toolkit type policy unavailable", "err", err)
		return false, false
	}
	if !allowed {
		return false, true
	}
	connected, err = h.projectWebSearch.ProjectWebSearchConnected(r.Context(), projectID)
	if err != nil {
		slog.WarnContext(r.Context(), "runtime capabilities: web search availability unavailable", "err", err)
		return false, false
	}
	return connected, false
}
