package agentexecution

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"log/slog"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/connectorapproval"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/guardrails"
)

// The Web search module (`web_search` in a conversation's or a version's
// `meta.internal_tools`) is not a worker module. At run start Main turns the
// flag into one toolkit of the worker's `web` type, in the frozen tools, with
// the tools web_search and web_fetch and the platform's provider settings, so
// the worker builds it exactly as it builds a toolkit a person attached, and
// an older worker needs nothing new. The flag itself never reaches the worker:
// a name it does not know would end as a notice on every turn.
const (
	webSearchModuleName = "web_search"
	// The toolkit's name is the one the module has: it names the entry on the
	// turn's notice when the module is left out.
	webSearchToolkitName = "web_search"
	// When the platform or the project does not allow the `web` toolkit type
	// the left-out entry has this name instead, so the notice can say why: the
	// worker knows one left-out reason only, and a new one would end every
	// snapshot on an older worker.
	webSearchToolkitNameNotAllowed = "web_search_not_allowed"
	webToolkitType                 = configurationapp.WebToolkitType
)

type webSearchModuleOffKey struct{}

// CurrentWebToolkitTypeGate says whether the platform and a project allow the
// `web` toolkit type (the rule the toolkit list applies to a toolkit of it).
type CurrentWebToolkitTypeGate interface {
	WebToolkitTypeAllowed(ctx context.Context, projectID objectids.ProjectID) (bool, error)
}

// WithWebToolkitTypeGate makes the Web search module follow the toolkit-type
// policy: a platform or project that does not allow the `web` type has no
// module, and a run that has it saved leaves it out with a notice.
func (service *CurrentApplicationToolSnapshotService) WithWebToolkitTypeGate(
	gate CurrentWebToolkitTypeGate,
) *CurrentApplicationToolSnapshotService {
	service.webTypes = gate
	return service
}

// WithoutWebSearchModule marks a freeze whose result a desktop reads: its
// local loop reaches a cloud toolkit only through the toolkits SAVED in the
// version, under the local-work policy, so a toolkit made up at run start
// would be offered and then refused. The flag is still removed from the
// frozen version.
func WithoutWebSearchModule(ctx context.Context) context.Context {
	return context.WithValue(ctx, webSearchModuleOffKey{}, true)
}

func webSearchModuleOff(ctx context.Context) bool {
	off, _ := ctx.Value(webSearchModuleOffKey{}).(bool)
	return off
}

// webSearchModuleSelected reports whether the conversation or the version
// selects the module, and removes the name from the version's own list so it
// never reaches the worker as a module.
func webSearchModuleSelected(version map[string]any, extra json.RawMessage) bool {
	selected := false
	var conversation []string
	if len(extra) > 0 && json.Unmarshal(extra, &conversation) == nil {
		for _, name := range conversation {
			selected = selected || name == webSearchModuleName
		}
	}
	meta, ok := version["meta"].(map[string]any)
	if !ok {
		return selected
	}
	configured, ok := meta["internal_tools"].([]any)
	if !ok {
		return selected
	}
	retained := make([]any, 0, len(configured))
	for _, value := range configured {
		if name, _ := value.(string); name == webSearchModuleName {
			selected = true
			continue
		}
		retained = append(retained, value)
	}
	meta["internal_tools"] = retained
	return selected
}

// webSearchToolkitID is the module's toolkit id: fixed for a project, derived
// from it, never a stored row. The worker needs a GUID here (an entry without
// one is read as a platform builder and refused), and nothing reads a row by
// it; a run bound to a toolkit list (a governed principal) does not hold it,
// which is why those runs are left without the module.
func webSearchToolkitID(project objectids.ProjectID) objectids.ToolkitID {
	sum := sha256.Sum256([]byte("elitea.web-search-module\x00" + project.String()))
	var id [16]byte
	copy(id[:], sum[:16])
	id[6] = id[6]&0x0f | 0x50
	id[8] = id[8]&0x3f | 0x80
	return objectids.ToolkitID(id)
}

func hasToolOfType(tools []any, types ...string) bool {
	for _, raw := range tools {
		tool, _ := raw.(map[string]any)
		kind, _ := tool["type"].(string)
		for _, candidate := range types {
			if kind == candidate {
				return true
			}
		}
	}
	return false
}

// freezeWebSearchModule appends the module's toolkit to the frozen tools when
// the conversation or the version selects it:
//
//   - a `web` or `tavily` toolkit already in the run wins (both serve a tool
//     named web_search), so there is one set of search tools;
//   - a blocked `web` toolkit type, or both tools blocked, leaves it out;
//   - a governed run or a desktop's freeze has none (see above);
//   - with no usable search provider the entry is marked left out, and the
//     turn's notice names it; the turn is never refused for it.
func (service *CurrentApplicationToolSnapshotService) freezeWebSearchModule(
	ctx context.Context,
	request CurrentApplicationVersionFreezeRequest,
	version map[string]any,
	frozenTools []any,
	policy guardrails.Policy,
	connectors connectorapproval.View,
) ([]any, error) {
	if !webSearchModuleSelected(version, request.InternalTools) || webSearchModuleOff(ctx) ||
		hasToolOfType(frozenTools, webToolkitType, "tavily") || policy.ToolkitBlocked(webToolkitType) {
		return frozenTools, nil
	}
	governed, err := service.governedRun(ctx, request)
	if err != nil {
		return nil, unsupportedStartBecause("run governance resolution", err)
	}
	if governed {
		return frozenTools, nil
	}
	if service.webTypes != nil {
		allowed, typeErr := service.webTypes.WebToolkitTypeAllowed(ctx, request.ProjectID)
		if typeErr != nil {
			if contextErr := ctx.Err(); contextErr != nil {
				return nil, contextErr
			}
			// An unreadable policy leaves the module out, as an unreadable
			// provider setting does: the turn still runs.
			allowed = false
			slog.WarnContext(ctx, "web search module: the toolkit type policy could not be read; the module was left out",
				"event", "agent_toolkit_skipped", "toolkit_type", webToolkitType, "project_id", request.ProjectID, "err", typeErr)
		}
		if !allowed {
			return append(frozenTools, map[string]any{
				"id": webSearchToolkitID(request.ProjectID).String(), "type": webToolkitType,
				"toolkit_name": webSearchToolkitNameNotAllowed, "name": webSearchToolkitNameNotAllowed,
				"settings": map[string]any{}, FrozenToolkitUnavailableReasonKey: FrozenToolkitCredentialUnavailable,
			}), nil
		}
	}
	selected := make([]any, 0, len(configurationapp.WebSearchModuleTools))
	for _, name := range configurationapp.WebSearchModuleTools {
		if !policy.ToolBlocked(webToolkitType, name) {
			selected = append(selected, name)
		}
	}
	if len(selected) == 0 {
		return frozenTools, nil
	}
	id := webSearchToolkitID(request.ProjectID)
	leftOut := map[string]any{
		"id": id.String(), "type": webToolkitType, "toolkit_name": webSearchToolkitName, "name": webSearchToolkitName,
		"settings": map[string]any{}, FrozenToolkitUnavailableReasonKey: FrozenToolkitCredentialUnavailable,
	}
	frozen, err := service.settings.Resolve(ctx, configurationapp.CurrentToolkitSettingsRequest{
		ToolkitType: webToolkitType, Settings: map[string]any{"selected_tools": selected},
		ProjectID: request.ProjectID, UserID: request.ActorUserID,
		Mode: configurationapp.CurrentToolkitSettingsReferenceMode,
	})
	if err != nil {
		if contextErr := ctx.Err(); contextErr != nil {
			return nil, contextErr
		}
		slog.WarnContext(ctx, "web search module: the provider settings could not be resolved; the module was left out",
			"event", "agent_toolkit_skipped", "toolkit_type", webToolkitType, "project_id", request.ProjectID, "err", err)
		return append(frozenTools, leftOut), nil
	}
	if !connectors.Decide(webToolkitType, frozen).Allowed {
		return frozenTools, nil
	}
	provider := moduleSearchProvider(frozen)
	if provider == "" {
		slog.InfoContext(ctx, "web search module: no usable search provider; the module was left out",
			"event", "agent_toolkit_skipped", "toolkit_type", webToolkitType, "project_id", request.ProjectID)
		return append(frozenTools, leftOut), nil
	}
	if current, _ := frozen["platform_default_search_provider"].(string); current != provider {
		frozen["default_search_provider"] = provider
	}
	return append(frozenTools, map[string]any{
		"id": id.String(), "type": webToolkitType, "toolkit_name": webSearchToolkitName, "name": webSearchToolkitName,
		"settings": frozen,
	}), nil
}

// moduleSearchProvider is the provider the frozen settings search with, "" when
// none of the providers Main froze can serve a search.
func moduleSearchProvider(frozen map[string]any) string {
	providers, _ := frozen["providers"].(map[string]any)
	platformDefault, _ := frozen["platform_default_search_provider"].(string)
	return configurationapp.ModuleSearchProvider(platformDefault, func(id string) bool {
		data, ok := providers[id].(map[string]any)
		return ok && configurationapp.WebSearchProviderUsable(id, data)
	})
}
