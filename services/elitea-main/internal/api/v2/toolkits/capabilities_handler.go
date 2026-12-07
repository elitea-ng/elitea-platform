package toolkits

import (
	"net/http"
	"strings"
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

// WithCodeSandbox states the languages the deployment's code sandbox serves
// (the supervisor profiles the worker's Code node and run_analysis_code use):
// "python", "javascript", "typescript", "rust". The chart derives the list
// from the worker's sandboxRuntimes, so RuntimeCapabilities reports pyodide
// available, and names the languages, exactly when the worker can serve its
// run_code tool. Empty: the toggle renders disabled with a reason. Blank and
// duplicate entries are dropped; the order is the sandbox's own.
func WithCodeSandbox(languages []string) Option {
	return func(h *Handler) {
		seen := make(map[string]bool, len(languages))
		kept := make([]string, 0, len(languages))
		for _, language := range languages {
			language = strings.ToLower(strings.TrimSpace(language))
			// Only the languages the Code node supports; anything else is a
			// typo that must not turn the toggle on.
			switch language {
			case "python", "javascript", "typescript", "rust":
			default:
				continue
			}
			if seen[language] {
				continue
			}
			seen[language] = true
			kept = append(kept, language)
		}
		h.codeSandboxLanguages = kept
	}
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
	internalTools := make(map[string]bool, len(platformInternalTools))
	for _, tool := range platformInternalTools {
		available := true
		if h.workerImplementation == "rust" {
			available = tool.rustAvailable
			switch tool.name {
			case "image_generation":
				available = h.imageGenerationModel != ""
			case "pyodide":
				available = len(h.codeSandboxLanguages) > 0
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

	writeJSON(w, http.StatusOK, RuntimeCapabilitiesResponse{
		Worker:               h.workerImplementation,
		InternalTools:        internalTools,
		HiddenToolkitTypes:   hidden,
		CodeSandboxLanguages: h.reportedCodeSandboxLanguages(),
	})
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
