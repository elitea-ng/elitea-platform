package adminaccess

// # One admission function for the administration gates (ADR-0064 decision 5,
// "Admission and the step runner"; story F.1)
//
// The gates of ADR-0059 are router middleware: the token rule, the elevation
// restriction, the reason, the recent sign-in of a critical action and the
// route's permission each find the action-table entry of the request and
// decide before the route's handler runs. A caller that does not come through
// the router (the admin step runner of the MCP endpoint) would skip all of
// them. So the decisions live here, and both paths call them:
//
//   - Admit runs every gate, in one order, for a caller that holds the
//     principal and the parsed request (the step runner);
//   - the router middleware of internal/api (token_critical_actions.go,
//     elevation_restrictions.go, critical_action_reauth.go and
//     middleware/reason.go) are wrappers: each reads what it needs from the
//     *http.Request, calls the gate function below that is its own
//     (TokenGate, ElevationGate, ReasonGate, RecentSignInGate), and writes
//     the answer the same way as before. The route's permission gate stays
//     the router's own check, behind them.
//
// A gate added later goes in Admit's list below and in the wrapper of the
// router, beside the function it calls, so a path cannot gain one without
// the other: admission_test.go runs every gate through Admit alone, and the
// separation matrix and the gate suites of internal/api run the wrappers.
//
// # The order
//
//  1. the administration set: the action is one of the table, the caller's
//     administration set was read, and an `mcp` session holds the scope that
//     opens the area (ADR-0064 decision 4, "Scopes");
//  2. the token rule: a personal access token (R1.2b) or an `mcp` session
//     (F.2) on a critical or `token: never` entry;
//  3. the elevation rule: an elevated browser session (R2.8a), and any person
//     under an active elevation when the credential is an `mcp` session or a
//     run token;
//  4. the reason of a dangerous or critical action (R3.8a);
//  5. the recent sign-in of a browser session on a critical action (R4.1);
//  6. the route's permission: the entry's permission, or a legacy name it
//     narrows, is in the administration set;
//  7. the classifier, where the entry is split by one: the handler's own
//     function, run on the request's classifier input; an outcome that
//     cannot be decided is refused (the closed failure).
//
// The classifier input names the entry before the gates run, so every gate
// decides on the exact entry; a request that gives none leaves the route's
// entries together, the gates decide on all of them as the middleware does,
// and the request is refused at the last step.

import (
	"context"
	"net/http"
	"slices"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// ClassifierInput is the outcome of the classifier a route's entries are split
// by, computed by the SAME function the handler uses. Build one with the
// constructors below; the zero value says no classifier ran.
type ClassifierInput struct {
	Classifier Classifier
	Outcome    string
}

// RetentionInput classifies a retention write (RetentionAction).
func RetentionInput(old, new RetentionBounds) ClassifierInput {
	return ClassifierInput{ClassifyRetention, RetentionAction(old, new)}
}

// GlobalProviderInput classifies a global provider update
// (GlobalProviderUpdateAction).
func GlobalProviderInput(changed []string) ClassifierInput {
	return ClassifierInput{ClassifyGlobalProvider, GlobalProviderUpdateAction(changed)}
}

// IdentityProviderInput classifies an identity provider save
// (IdentityProviderSaveAction).
func IdentityProviderInput(trustChanges []string, enabledAfter bool) ClassifierInput {
	return ClassifierInput{ClassifyIdentityProvider, IdentityProviderSaveAction(trustChanges, enabledAfter)}
}

// GovernanceRowInput classifies a gateway governance row write
// (GovernanceRowAction).
func GovernanceRowInput(rowType string) ClassifierInput {
	return ClassifierInput{ClassifyGovernanceRow, GovernanceRowAction(rowType)}
}

// MaintenanceInput classifies a save of the Maintenance section
// (MaintenanceAction).
func MaintenanceInput(enabledBefore, enabledAfter bool) ClassifierInput {
	return ClassifierInput{ClassifyMaintenance, MaintenanceAction(enabledBefore, enabledAfter)}
}

// SuspensionInput classifies an execution suspension (SuspensionAction).
func SuspensionInput(scope string) ClassifierInput {
	return ClassifierInput{ClassifySuspensionScope, SuspensionAction(scope)}
}

// UserSuspendInput classifies a user suspend or unsuspend (UserSuspendAction).
func UserSuspendInput(suspended bool) ClassifierInput {
	return ClassifierInput{ClassifyUserSuspend, UserSuspendAction(suspended)}
}

// AdmissionRequest is what Admit decides on.
type AdmissionRequest struct {
	// Method and Pattern are the HTTP method and the route pattern of the
	// action's entry. Action is the entry's name: "" on a route with one
	// action, the selector value on a multiplexed route, or the full name.
	Method, Pattern, Action string
	// Entries are the entries the caller already selected from the request
	// (the middleware's candidates). Empty: Admit looks them up from the
	// three fields above and Classify.
	Entries []Action
	// Principal is the caller, with its credential kind and, for an `mcp`
	// session, its scopes.
	Principal auth.User
	// Resolution is the principal's administration-mode resolution, nil when
	// it could not be read (the request is refused).
	Resolution *auth.PermissionResolution
	// Classify is the classifier outcome, for a route whose entries are
	// split by one.
	Classify ClassifierInput
	// Reason is the parsed reason of the request.
	Reason ReasonInput
	// SignedInRecently answers whether the person behind a browser session
	// signed in within the limit; nil is "not recent".
	SignedInRecently func() bool
	// ElevationActive answers whether the person holds an active elevation in
	// any session (build it from ActiveElevation). Admit calls it for an `mcp`
	// session and a run token, and refuses when it is nil, answers true or
	// fails: the unset value is not the permissive one.
	ElevationActive func(ctx context.Context) (bool, error)
	// ApprovalConsumed is the single exception point of the `mcp` rule: the
	// step applies a plan whose approval was consumed in this call (ADR-0064
	// decision 5, "Confirmation"). Only the step runner sets it, from the
	// approval the apply consumed in its lease transaction.
	ApprovalConsumed bool
	// Plan: the step is only being planned, so the read scope of its area is
	// enough for a write entry, a critical entry may be planned, and so may a console only
	// entry of the identity setup (ConsoleOnlyPlannable; any other may not), and a missing reason is not yet
	// refused. Without it the step is an apply.
	Plan bool
	// Notes receives what an admitted request must carry on (may be nil).
	Notes *AdmissionNotes
}

// AdmissionNotes is what Admit leaves for the caller of an admitted request.
type AdmissionNotes struct {
	// Entries are the entries the request was admitted as: one, unless the
	// caller selected several.
	Entries []Action
	// ElevationFlag: an elevated browser session did a flagged action; the
	// audit row is marked for the review.
	ElevationFlag bool
	// Arm is the critical entry an elevated session did, whose announcement
	// the caller arms (ArmCriticalChange).
	Arm *Action
}

// The order of the gates, for the tests and the docs.
const (
	GateAdministrationSet = "administration_set"
	GateToken             = "token"
	GateElevation         = "elevation"
	GateReason            = "reason"
	GateRecentSignIn      = "recent_sign_in"
	GatePermission        = "permission"
	GateClassifier        = "classifier"
)

// AdmissionOrder lists the gates in the order Admit runs them.
func AdmissionOrder() []string {
	return []string{GateAdministrationSet, GateToken, GateElevation, GatePermission, GateReason, GateRecentSignIn, GateClassifier}
}

// The codes of the refusals only Admit raises. The others are the codes the
// gates answer in the router.
const (
	// CodeAdmissionUndecidable: the entry cannot be told.
	CodeAdmissionUndecidable = string(faults.AdminAdmissionUndecidable)
	// CodeRoutePermissionNotHeld: the route's permission is not in the set.
	CodeRoutePermissionNotHeld = string(faults.AdminPermissionNotHeld)
	// CodeScopeMissing: the `mcp` session lacks the scope of the area.
	CodeScopeMissing = string(faults.AdminScopeMissing)
)

// Admit runs the gates of the administration surface on req, in order, and
// answers the first refusal, nil when the request is admitted. See the
// package comment for the order.
func Admit(ctx context.Context, req AdmissionRequest) *Refusal {
	entries, refusal := req.entries()
	if refusal != nil {
		return refusal
	}
	decided := entries
	if req.Plan {
		decided = PlannedAs(entries)
	}
	if refusal := req.administrationSet(decided); refusal != nil {
		return refusal
	}
	if refusal := req.tokenRule(ctx, entries); refusal != nil {
		return refusal
	}
	if refusal := req.elevationRule(ctx, entries); refusal != nil {
		return refusal
	}
	// The route permission comes before the reason and the recent sign-in: a
	// caller who may not do the action at all is refused for that, and is not
	// told what the action wants (a missing permission never surfaces as
	// reason_required). The ADR listed it after the reason; the sunset
	// removal, which made the reason mandatory, moved it ahead.
	if refusal := req.permission(decided); refusal != nil {
		return refusal
	}
	if mutating(entries[0].Method) && !req.Plan {
		verdict := ReasonGate(entries, req.Reason)
		if verdict.Refusal != nil {
			return verdict.Refusal
		}
	}
	if req.Principal.Credential().IsBrowserSession() {
		recent := req.SignedInRecently != nil && req.SignedInRecently()
		if refusal := RecentSignInGate(entries, req.Principal.Credential().IsSealed(), recent); refusal != nil {
			return refusal
		}
	}
	if len(entries) > 1 {
		// The classifier, or the selector, did not name one entry: the closed
		// failure.
		return &Refusal{
			Code: CodeAdmissionUndecidable,
			Message: "the administration gates could not tell which action this request is, " +
				"so it was refused",
		}
	}
	if req.Notes != nil {
		req.Notes.Entries = slices.Clone(entries)
	}
	return nil
}

// entries answers the entries the request may be: the caller's own, the one
// the three names pick, or, when they pick none, every entry of the route
// whose selector matches, narrowed by the classifier input.
func (req AdmissionRequest) entries() ([]Action, *Refusal) {
	if len(req.Entries) > 0 {
		return req.Entries, nil
	}
	table := ActionTable()
	if entry, ok := table.Lookup(req.Method, req.Pattern, req.Action); ok {
		return []Action{entry}, nil
	}
	var group []Action
	for _, entry := range table.Route(req.Method, req.Pattern) {
		if req.Action == "" || entry.Selector.Value == req.Action {
			group = append(group, entry)
		}
	}
	if len(group) == 0 {
		return nil, &Refusal{
			Code:    CodeAdmissionUndecidable,
			Message: "this request is not an action of the administration surface, so it was refused",
		}
	}
	if group[0].Classifier != "" && req.Classify.Classifier == group[0].Classifier {
		name := ActionName(group[0].Selector.Value, req.Classify.Outcome)
		if entry, ok := table.Lookup(req.Method, req.Pattern, name); ok {
			return []Action{entry}, nil
		}
	}
	return group, nil
}

// administrationSet is the first gate: the caller's set was read, and an
// `mcp` session holds the scope that opens the area of every entry.
func (req AdmissionRequest) administrationSet(entries []Action) *Refusal {
	if req.Resolution == nil {
		return &Refusal{
			Code:    CodeRoutePermissionNotHeld,
			Message: "the permissions of the caller could not be read, so the action was refused",
		}
	}
	if req.Principal.CredentialKind != auth.CredentialKindMCP {
		return nil
	}
	access := ScopeWrite
	if !mutating(entries[0].Method) || req.Plan {
		access = ScopeRead
	}
	for _, entry := range entries {
		if entry.Permission == "" {
			// An entry with no permission (the hand-written reads of the
			// step runner: who am I, the capability document) admits any
			// session that holds a scope of the access the step needs: any
			// scope for a read, an area write scope for an apply.
			if AgentScopeAny(req.Principal.CredentialScopes, access) {
				continue
			}
			return &Refusal{Code: CodeScopeMissing, Message: "this client was not granted the scope this action needs"}
		}
		if !AgentScopeOpens(req.Principal.CredentialScopes, entry.Permission, access) {
			message := "this client was not granted the scope this action needs"
			if row, ok := registry.Lookup(entry.Permission); ok && row.Token {
				message += ": " + AgentScopeName(row.Area, access)
			}
			return &Refusal{Code: CodeScopeMissing, Message: message}
		}
	}
	return nil
}

// tokenRule is the second gate.
func (req AdmissionRequest) tokenRule(ctx context.Context, entries []Action) *Refusal {
	switch req.Principal.CredentialKind {
	case auth.CredentialKindMCP:
		if req.Plan {
			return MCPPlanGate(entries)
		}
		return MCPGate(entries, req.ApprovalConsumed)
	case auth.CredentialKindRun:
		if req.Principal.AssistantGrantID == "" {
			return nil
		}
		return AssistantGate(entries, req.Plan)
	case auth.CredentialKindToken:
		if !AnyTokenMayRefuse(entries) {
			return nil
		}
		caller := TokenCaller{Access: req.Resolution.TokenAdminAccess}
		// An undecided route is refused at the last step; a handler that
		// applies the rule itself does not exist for a caller that is not
		// the router.
		return TokenGate(entries, caller).Refusal
	}
	return nil
}

// elevationRule is the third gate.
func (req AdmissionRequest) elevationRule(ctx context.Context, entries []Action) *Refusal {
	credential := req.Principal.Credential()
	switch credential.Kind {
	case auth.CredentialKindMCP, auth.CredentialKindRun:
		active := req.ElevationActive != nil
		if active {
			var err error
			if active, err = req.ElevationActive(ctx); err != nil {
				active = true
			}
		} else {
			active = true
		}
		if active {
			return elevationRefusal("a person under an active elevation cannot use the administration tools: " +
				"end the elevation first")
		}
		return nil
	}
	if credential.ElevationSessionRef() <= 0 || !AnyElevationRestricted(entries) {
		return nil
	}
	caller := ElevationCallerOf(credential, *req.Resolution)
	if !caller.Elevated {
		return nil
	}
	verdict := ElevationGate(entries, caller)
	if verdict.Refusal != nil {
		return verdict.Refusal
	}
	if req.Notes != nil {
		req.Notes.ElevationFlag = verdict.Flag
		req.Notes.Arm = verdict.Arm
	}
	return nil
}

// permission is the sixth gate: the entry's permission, or a legacy name it
// narrows, is in the administration set. Entries that need different
// permissions (the outcomes of a classifier the request did not name) are
// admitted when any of them is held; the last step refuses the request.
func (req AdmissionRequest) permission(entries []Action) *Refusal {
	if HoldsEntryPermission(req.Resolution.Permissions, entries) {
		return nil
	}
	return &Refusal{
		Code:    CodeRoutePermissionNotHeld,
		Message: "the caller does not hold the permission this action needs",
	}
}

// HoldsEntryPermission reports whether permissions hold the route permission
// of at least one of entries (the entries a request may be). An entry with no
// permission admits anyone. The trust actions also admit the global
// administrator's own permission, which their handler accepts beside the
// trust permission (ADR-0059 #2558).
func HoldsEntryPermission(permissions []string, entries []Action) bool {
	for _, entry := range entries {
		if entry.Permission == "" || standingAdmits(permissions, entry.Permission) {
			return true
		}
		if entry.Permission == IdentitySSOTrustManage && slices.Contains(permissions, AdminAuthUsersSuperAdmin) {
			return true
		}
	}
	return false
}

func mutating(method string) bool {
	return method != http.MethodGet && method != http.MethodHead
}
