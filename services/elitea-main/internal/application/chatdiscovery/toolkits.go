package chatdiscovery

import (
	"context"
	"log/slog"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/connectorapproval"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitcatalogue"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/discoveryoff"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/guardrails"
)

// ToolkitSources are what decides whether a chat may find a toolkit, beside
// the toolkit's own row. Each one is the source that the rest of Main reads for
// an attached toolkit. A nil optional source sets no limit.
type ToolkitSources struct {
	// Worker says which types the deployed worker builds. Required.
	Worker interface {
		SupportsToolkitType(toolkitType, importKey string) (bool, string)
	}
	// Guardrails is the installation's list of blocked types and tools.
	Guardrails interface {
		GuardrailPolicy(ctx context.Context) (guardrails.Policy, error)
	}
	// Types is the administrator's choice of types for a project.
	Types interface {
		ProjectFilter(ctx context.Context, projectID objectids.ProjectID) (toolkitcatalogue.Filter, error)
	}
	// Connectors is the connector catalogue.
	Connectors connectorapproval.ProjectViewer
	// Suspensions is the kill switch.
	Suspensions interface {
		Active(ctx context.Context) ([]safety.Suspension, error)
	}
	// GovernedNow is true while new runs start under the governed credential
	// profile (ADR-0039).
	GovernedNow func(ctx context.Context) bool
	// Runs says whether a running execution is governed.
	Runs interface {
		GovernedExecution(ctx context.Context, executionID string) (bool, error)
	}
}

// ToolkitRules is the one place that says which toolkits a chat may find. The
// list, the search, the description and the probe behind "nothing to find" read
// it through one repository query. A nil *ToolkitRules finds none.
type ToolkitRules struct{ sources ToolkitSources }

// NewToolkitRules builds the rules; without a worker they find no toolkit.
func NewToolkitRules(sources ToolkitSources) *ToolkitRules {
	if sources.Worker == nil {
		return nil
	}
	return &ToolkitRules{sources: sources}
}

// ToolkitRule is the rule for one project at one moment. The zero value finds
// no toolkit.
type ToolkitRule struct {
	active     bool
	sources    ToolkitSources
	policy     guardrails.Policy
	types      *toolkitcatalogue.Filter
	connectors connectorapproval.View
	suspended  []safety.Suspension
	projectID  objectids.ProjectID
}

// ForProject reads the rule. A source that cannot be read answers a rule that
// finds no toolkit, and a log line: a chat goes on without toolkits, and no
// fault offers one that is blocked. A governed run finds none, as it has no Web
// search module.
func (r *ToolkitRules) ForProject(ctx context.Context, projectID objectids.ProjectID) ToolkitRule {
	if r == nil || r.governed(ctx) {
		return ToolkitRule{}
	}
	rule := ToolkitRule{active: true, sources: r.sources, projectID: projectID}
	var err error
	if r.sources.Guardrails != nil {
		if rule.policy, err = r.sources.Guardrails.GuardrailPolicy(ctx); err != nil {
			return unreadableRule(ctx, projectID, "guardrails", err)
		}
	}
	if r.sources.Types != nil {
		filter, err := r.sources.Types.ProjectFilter(ctx, projectID)
		if err != nil {
			return unreadableRule(ctx, projectID, "toolkit types", err)
		}
		rule.types = &filter
	}
	if r.sources.Connectors != nil {
		if rule.connectors, err = r.sources.Connectors.ForProject(ctx, projectID, false); err != nil {
			return unreadableRule(ctx, projectID, "connector catalogue", err)
		}
	}
	if r.sources.Suspensions != nil {
		if rule.suspended, err = r.sources.Suspensions.Active(ctx); err != nil {
			return unreadableRule(ctx, projectID, "suspensions", err)
		}
	}
	return rule
}

func unreadableRule(ctx context.Context, projectID objectids.ProjectID, source string, err error) ToolkitRule {
	slog.WarnContext(ctx, "Auto-discovery finds no toolkit: a rule could not be read",
		slog.String("source", source), slog.String("project_id", projectID.String()), slog.Any("error", err))
	return ToolkitRule{}
}

// governed asks the run behind a worker's call, and for a turn that starts, or
// a call that names no run, the profile of new runs. An unreadable run counts
// as governed.
func (r *ToolkitRules) governed(ctx context.Context) bool {
	if run := auth.RunExecutionFromContext(ctx); run != "" && r.sources.Runs != nil {
		governed, err := r.sources.Runs.GovernedExecution(ctx, run)
		if err != nil {
			slog.WarnContext(ctx, "Auto-discovery finds no toolkit: the run's profile could not be read", slog.Any("error", err))
		}
		return governed || err != nil
	}
	return r.sources.GovernedNow != nil && r.sources.GovernedNow(ctx)
}

// Active is false when no toolkit at all can be found.
func (r ToolkitRule) Active() bool { return r.active }

// Finds says whether a chat may find a toolkit with this type, meta and stored
// settings. serverURL is the address in the settings of a custom MCP toolkit: in
// a deployment that approves connectors, one whose address comes from a
// configuration is not found.
func (r ToolkitRule) Finds(toolkitType string, meta map[string]any, serverURL string) bool {
	if !r.active || !chatdiscovery.FindableToolkitType(toolkitType) || discoveryoff.ToolkitOff(toolkitType, meta) ||
		r.policy.ToolkitBlocked(toolkitType) || r.types != nil && !r.types.Allows(toolkitType) {
		return false
	}
	// The worker builds a pre-built MCP server as it builds "mcp".
	built := toolkitType
	if discoveryoff.IsMCPToolkit(toolkitType, nil) {
		built = "mcp"
	}
	if supported, _ := r.sources.Worker.SupportsToolkitType(built, built); !supported {
		return false
	}
	if !r.connectors.Decide(toolkitType, map[string]any{"url": serverURL}).Allowed {
		return false
	}
	return safety.CheckSnapshot(r.suspended, safety.Subject{ProjectID: r.projectID, ToolkitType: toolkitType}) == nil
}

// BlockedTools are the blocked tools of the type.
func (r ToolkitRule) BlockedTools(toolkitType string) []string {
	return r.policy.Runtime().BlockedTools[guardrails.CanonicalKey(toolkitType)]
}

// Offered is the saved selection without the blocked tools.
func (r ToolkitRule) Offered(toolkitType string, selected []string) []string {
	kept := make([]string, 0, len(selected))
	for _, tool := range selected {
		if !r.policy.ToolBlocked(toolkitType, tool) {
			kept = append(kept, tool)
		}
	}
	return kept
}
