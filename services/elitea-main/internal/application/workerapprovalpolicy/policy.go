// Package workerapprovalpolicy assembles the approval policy an agent
// execution command carries (ADR-0041 decision 5, #1498), and checks the
// pipeline hitl rule when a pipeline run starts.
//
// The worker decides at every tool call whether the call needs a human
// approval: when the platform's sensitive action tools name the tool, or
// when the tool's category is one the policy names for the run's tier. Main
// supplies what the worker cannot know: the administrator's tier by category
// matrix (platform configuration section `approval_policy`) and the root
// agent's risk tier (its elitea_lifecycle.agent_registry row). Nested callees
// use the root agent's tier.
package workerapprovalpolicy

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workerdelegation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/approvalpolicy"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolcategory"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// SettingsReader reads the platform `approval_policy` section (in
// production a platformconfig.CachedSection the admin save drops).
type SettingsReader interface {
	Get(ctx context.Context) (platformconfig.ApprovalPolicySettings, error)
}

// TierReader reads the risk tier of one agent's registry row. No row (or no
// registry table) is the empty tier, read as low: the tier of a new agent.
type TierReader interface {
	AgentRiskTier(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID) (string, error)
}

// EscalationReader answers whether a run of a person runs under an
// approval escalation: a require_approval security signal response
// (ADR-0058 decision 5, E5.14b #2676) active when the run was admitted.
// The production reader is response.Escalations.
type EscalationReader interface {
	// AnyEscalated answers whether any person's escalation covered the
	// run's admission: the cheap check, read before the run's person.
	AnyEscalated(ctx context.Context, executionID string) (bool, error)
	ApprovalEscalated(ctx context.Context, userID objectids.UserID, executionID string) (bool, error)
}

// PrincipalReader answers who a command's run acts for
// (workerdelegation.PrincipalReader's RunPrincipal).
type PrincipalReader interface {
	RunPrincipal(ctx context.Context, command *runtimev1.WorkerCommandV1) (workerdelegation.Principal, error)
}

// EscalatedCategories are the categories an approval escalation adds to
// the tier's: every sensitive category, not read.
var EscalatedCategories = []toolcategory.Category{
	toolcategory.Write, toolcategory.Delete, toolcategory.ExternalSend, toolcategory.Payment, toolcategory.CodeExecution,
}

// Resolver computes an agent execution command's approval policy. It is
// the commandbus producers' ApprovalPolicyResolver.
type Resolver struct {
	settings    SettingsReader
	inputs      workerdelegation.InputReader
	tiers       TierReader
	escalations EscalationReader
	principals  PrincipalReader
}

// NewResolver builds the resolver.
func NewResolver(settings SettingsReader, inputs workerdelegation.InputReader, tiers TierReader) (*Resolver, error) {
	if settings == nil || inputs == nil || tiers == nil {
		return nil, errors.New("worker approval policy: the settings, input and tier readers are required")
	}
	return &Resolver{settings: settings, inputs: inputs, tiers: tiers}, nil
}

// WithEscalations makes the resolver consult the approval escalations of
// the run's person (E5.14b): the policy of a run admitted while one is
// active is the union of the tier's categories and EscalatedCategories,
// also when no administrator saved the `approval_policy` section. The
// escalation is read at every dispatch, never cached, so a start is never
// missed; it is decided by the run's admission time, so a run in flight
// keeps the policy it was admitted under.
func (r *Resolver) WithEscalations(escalations EscalationReader, principals PrincipalReader) *Resolver {
	r.escalations, r.principals = escalations, principals
	return r
}

// WorkerApprovalPolicy answers the command's policy: the settings of the
// platform's `approval_policy` section for the root agent's tier, or the
// ADR defaults when no administrator saved the section (delete,
// external_send and payment at the high and critical tiers). With an
// approval escalation of the run's person it is the union of that and
// EscalatedCategories. Only an agent execution carries one. An error is a
// source that could not be read; the dispatch is retried, and a setting that
// cannot be read is never read as "no policy".
func (r *Resolver) WorkerApprovalPolicy(ctx context.Context, command *runtimev1.WorkerCommandV1) (*runtimev1.WorkerApprovalPolicyV1, error) {
	if command.GetAgentExecution() == nil {
		return nil, nil
	}
	settings, err := r.settings.Get(ctx)
	if err != nil {
		return nil, fmt.Errorf("worker approval policy: read the platform setting: %w", err)
	}
	escalated, err := r.escalated(ctx, command)
	if err != nil {
		return nil, err
	}
	tier, err := r.rootTier(ctx, command)
	if err != nil {
		return nil, err
	}
	if escalated {
		return EscalatedPolicy(settings, tier), nil
	}
	return Policy(settings, tier), nil
}

// escalated reads whether the run's person runs under an approval
// escalation. A run that acts for no person (an autonomous mandate) has
// none. The run's admission is its root execution's. The run's person is
// read only when some escalation covered that admission, so a platform
// with none pays one indexed read per dispatch and never reads the
// principal. A read that fails fails the dispatch (it is retried): an
// escalation is never skipped on an error.
func (r *Resolver) escalated(ctx context.Context, command *runtimev1.WorkerCommandV1) (bool, error) {
	if r.escalations == nil || r.principals == nil {
		return false, nil
	}
	execution := command.GetRootExecutionId()
	if execution == "" {
		execution = command.GetExecutionId()
	}
	covered, err := r.escalations.AnyEscalated(ctx, execution)
	if err != nil {
		return false, fmt.Errorf("worker approval policy: read the approval escalations: %w", err)
	}
	if !covered {
		return false, nil
	}
	principal, err := r.principals.RunPrincipal(ctx, command)
	if err != nil {
		return false, fmt.Errorf("worker approval policy: read the run principal: %w", err)
	}
	if !principal.UserID.Valid() {
		return false, nil
	}
	escalated, err := r.escalations.ApprovalEscalated(ctx, principal.UserID, execution)
	if err != nil {
		return false, fmt.Errorf("worker approval policy: read the approval escalations: %w", err)
	}
	return escalated, nil
}

// EscalatedPolicy is the command field of a run under an approval
// escalation: the tier's categories (the defaults when the section was never
// saved) and EscalatedCategories.
func EscalatedPolicy(settings platformconfig.ApprovalPolicySettings, tier agentlifecycle.Tier) *runtimev1.WorkerApprovalPolicyV1 {
	if !tier.Valid() {
		tier = agentlifecycle.TierLow
	}
	categories := append(slices.Clone(EscalatedCategories), settings.Policy.CategoriesFor(tier)...)
	out := []string{}
	for _, category := range approvalpolicy.Normalize(categories) {
		out = append(out, string(category))
	}
	return &runtimev1.WorkerApprovalPolicyV1{RiskTier: string(tier), ApprovalCategories: out}
}

// Policy is the command field for settings and the root agent's tier. It is
// never nil: settings of a section nobody saved hold the ADR defaults. A saved
// tier whose list is empty stays empty (the administrator chose to ask for
// nothing).
func Policy(settings platformconfig.ApprovalPolicySettings, tier agentlifecycle.Tier) *runtimev1.WorkerApprovalPolicyV1 {
	if !tier.Valid() {
		tier = agentlifecycle.TierLow
	}
	categories := []string{}
	for _, category := range settings.Policy.CategoriesFor(tier) {
		categories = append(categories, string(category))
	}
	return &runtimev1.WorkerApprovalPolicyV1{RiskTier: string(tier), ApprovalCategories: categories}
}

// rootTier reads the risk tier of the run's root agent: the saved agent the
// command's input names, in the command's project. An ad hoc conversation
// names none and is low.
func (r *Resolver) rootTier(ctx context.Context, command *runtimev1.WorkerCommandV1) (agentlifecycle.Tier, error) {
	bundle := command.GetInputBundleRef().GetInputBundleId()
	entryID := command.GetAgentExecution().GetRequestEntryId()
	if bundle == "" || entryID == "" {
		return agentlifecycle.TierLow, nil
	}
	contents, err := r.inputs.InputEntries(ctx, bundle, []string{entryID})
	if err != nil {
		return "", fmt.Errorf("worker approval policy: read the command's input: %w", err)
	}
	applicationID := workerdelegation.ApplicationID(contents[entryID])
	projectID, ok := objectids.Param[objectids.ProjectID](command.GetResourceProjectId())
	if !applicationID.Valid() || !ok {
		return agentlifecycle.TierLow, nil
	}
	return ReadTier(ctx, r.tiers, projectID, applicationID)
}

// ReadTier reads one agent's tier. No row is low. A stored value that is
// not a tier is an error: reading it as low would lift the policy.
func ReadTier(ctx context.Context, tiers TierReader, projectID objectids.ProjectID, applicationID objectids.ApplicationID) (agentlifecycle.Tier, error) {
	stored, err := tiers.AgentRiskTier(ctx, projectID, applicationID)
	if err != nil {
		return "", fmt.Errorf("worker approval policy: read the agent's risk tier: %w", err)
	}
	if stored == "" {
		return agentlifecycle.TierLow, nil
	}
	tier := agentlifecycle.Tier(stored)
	if !tier.Valid() {
		return "", fmt.Errorf("worker approval policy: the agent's risk tier %q is not a tier", stored)
	}
	return tier, nil
}
