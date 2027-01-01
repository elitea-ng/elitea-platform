package chatdiscovery

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/connectorapproval"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitcatalogue"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/guardrails"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// toolkitWorld is every source of the rule; a nil error means that it answers.
type toolkitWorld struct {
	builds      []string
	policy      guardrails.PolicyInput
	types       toolkitcatalogue.Filter
	connectors  connectorapproval.View
	suspensions []safety.Suspension
	governedNow bool
	governedRun map[string]bool
	failing     string
}

func (w toolkitWorld) fail(source string) error {
	if w.failing == source {
		return errors.New(source + " is not readable")
	}
	return nil
}

func (w toolkitWorld) SupportsToolkitType(toolkitType, _ string) (bool, string) {
	return slices.Contains(w.builds, toolkitType), ""
}

func (w toolkitWorld) GuardrailPolicy(context.Context) (guardrails.Policy, error) {
	return guardrails.NewPolicy(w.policy), w.fail("guardrails")
}

func (w toolkitWorld) ProjectFilter(context.Context, objectids.ProjectID) (toolkitcatalogue.Filter, error) {
	return w.types, w.fail("types")
}

func (w toolkitWorld) ForProject(context.Context, objectids.ProjectID, bool) (connectorapproval.View, error) {
	return w.connectors, w.fail("connectors")
}

func (w toolkitWorld) Active(context.Context) ([]safety.Suspension, error) {
	return w.suspensions, w.fail("suspensions")
}

func (w toolkitWorld) GovernedExecution(_ context.Context, executionID string) (bool, error) {
	return w.governedRun[executionID], w.fail("run")
}

func (w toolkitWorld) rule(ctx context.Context) ToolkitRule {
	return NewToolkitRules(ToolkitSources{
		Worker: w, Guardrails: w, Types: w, Connectors: w, Suspensions: w, Runs: w,
		GovernedNow: func(context.Context) bool { return w.governedNow },
	}).ForProject(ctx, objectids.ProjectIDFromTestNumber(1))
}

// One case for each reason that hides a toolkit, and the plain toolkit that none
// of them hides.
func TestAToolkitIsFoundUnlessOneRuleHidesIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	run := auth.ContextWithRunExecution(ctx, "run-1")
	suspended := func(target safety.Target) []safety.Suspension { return []safety.Suspension{{Target: target}} }
	approvedOnly := func(types ...string) connectorapproval.View {
		view := connectorapproval.View{Mode: platformconfig.CatalogueApprovedOnly, Grants: connectorapproval.Grants{ToolkitTypes: map[string]bool{}}}
		for _, toolkitType := range types {
			view.Grants.ToolkitTypes[toolkitType] = true
		}
		return view
	}
	project := objectids.ProjectIDFromTestNumber(1)
	on, off := map[string]any{"discovery_off": false}, map[string]any{"discovery_off": true}
	for name, tc := range map[string]struct {
		world       toolkitWorld
		ctx         context.Context
		toolkitType string
		meta        map[string]any
		want        bool
	}{
		"a plain toolkit":                   {toolkitType: "jira", want: true},
		"switched on":                       {toolkitType: "jira", meta: on, want: true},
		"switched off":                      {toolkitType: "jira", meta: off},
		"an excluded type":                  {toolkitType: "memory"},
		"an excluded type switched on":      {toolkitType: "web", meta: on},
		"a type the worker does not build":  {toolkitType: "unknown"},
		"a blocked type":                    {world: toolkitWorld{policy: guardrails.PolicyInput{BlockedToolkits: []string{"jira"}}}, toolkitType: "jira"},
		"a type the administrator took out": {world: toolkitWorld{types: toolkitcatalogue.BuildFilter(project, []toolkitcatalogue.Policy{{ToolkitType: "jira", Availability: toolkitcatalogue.AvailabilityDisabled}}, nil)}, toolkitType: "jira"},
		"a connector nobody approved":       {world: toolkitWorld{connectors: approvedOnly("github")}, toolkitType: "jira"},
		"an approved connector":             {world: toolkitWorld{connectors: approvedOnly("jira")}, toolkitType: "jira", want: true},
		"a stopped type":                    {world: toolkitWorld{suspensions: suspended(safety.Target{Scope: safety.ScopeToolkitType, ToolkitType: "jira"})}, toolkitType: "jira"},
		"another stopped type":              {world: toolkitWorld{suspensions: suspended(safety.Target{Scope: safety.ScopeToolkitType, ToolkitType: "github"})}, toolkitType: "jira", want: true},
		"a stopped project":                 {world: toolkitWorld{suspensions: suspended(safety.Target{Scope: safety.ScopeProject, ProjectID: project})}, toolkitType: "jira"},
		"MCP":                               {toolkitType: "mcp"},
		"MCP switched on":                   {toolkitType: "mcp", meta: on, want: true},
		"a pre-built MCP server":            {toolkitType: "mcp_notes"},
		"a pre-built one switched on":       {toolkitType: "mcp_notes", meta: on, want: true},
		"new runs are governed":             {world: toolkitWorld{governedNow: true}, toolkitType: "jira"},
		"the run is governed":               {world: toolkitWorld{governedRun: map[string]bool{"run-1": true}}, ctx: run, toolkitType: "jira"},
		"a run from before the change":      {world: toolkitWorld{governedNow: true}, ctx: run, toolkitType: "jira", want: true},
		"guardrails cannot be read":         {world: toolkitWorld{failing: "guardrails"}, toolkitType: "jira"},
		"types cannot be read":              {world: toolkitWorld{failing: "types"}, toolkitType: "jira"},
		"connectors cannot be read":         {world: toolkitWorld{failing: "connectors"}, toolkitType: "jira"},
		"suspensions cannot be read":        {world: toolkitWorld{failing: "suspensions"}, toolkitType: "jira"},
		"the run cannot be read":            {world: toolkitWorld{failing: "run"}, ctx: run, toolkitType: "jira"},
	} {
		tc.world.builds = []string{"jira", "github", "mcp", "memory", "web"}
		if tc.ctx == nil {
			tc.ctx = ctx
		}
		if got := tc.world.rule(tc.ctx).Finds(tc.toolkitType, tc.meta, ""); got != tc.want {
			t.Errorf("%s: found = %v, want %v", name, got, tc.want)
		}
	}
}

func TestBlockedToolsAreNotOffered(t *testing.T) {
	t.Parallel()
	world := toolkitWorld{policy: guardrails.PolicyInput{BlockedTools: map[string][]string{"github": {"create_branch"}}}}
	if got := world.rule(context.Background()).Offered("github", []string{"get_issue", "create_branch"}); !slices.Equal(got, []string{"get_issue"}) {
		t.Errorf("offered = %v", got)
	}
}

func TestWithoutRulesNoToolkitIsFound(t *testing.T) {
	t.Parallel()
	var none *ToolkitRules
	if none.ForProject(context.Background(), objectids.ProjectIDFromTestNumber(1)).Active() ||
		NewToolkitRules(ToolkitSources{}) != nil || (ToolkitRule{}).Finds("jira", nil, "") {
		t.Error("a toolkit is found with no rules")
	}
}
