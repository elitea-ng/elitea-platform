package eliteacore

// The delegations of a team import, after the team is committed.
//
// The grants are written through the delegation grant use case the editor's
// "Review delegation" dialog uses, so the checks are the same ones: the
// approver's access to each toolkit and credential, the second-approver rule
// and the governed profile. This file is the ONLY place the import approves
// anything, and it does so only when the request's own
// `setup.approve_delegations` is true and the person holds the right to edit
// the agents. Nothing the archive carries is read here.

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	appgrants "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/delegationgrants"
	dg "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/delegationgrant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolkittargets"
)

// settleTimeout bounds the settling of the grants after the commit.
const settleTimeout = 30 * time.Second

// The states and reasons the result uses.
const (
	delegationApproved          = "approved"
	delegationRequested         = "approval_requested"
	delegationPending           = "pending"
	reasonNotAsked              = "not_asked"
	reasonSecondApprover        = "second_approver_required"
	reasonTargetList            = "target_list_required"
	reasonNothingToApprove      = "nothing_to_approve"
	reasonNotRecorded           = "not_recorded"
	reasonItemsWithheld         = "items_withheld"
	hintEditorOfCaller          = "editor_of_caller"
	hintAnotherPerson           = "another_person"
	setupCredentialBound        = "bound"
	setupCredentialMissing      = "missing"
	setupCredentialNotNeeded    = "not_needed"
	setupToolkitNeedsConnection = "needs_connection"
)

func delegationRow(caller, callee objectids.ApplicationID, grant *appgrants.View, state, reason, hint string) map[string]any {
	row := map[string]any{"caller_application_id": caller, "callee_application_id": callee, "state": state}
	if grant != nil {
		row["grant_id"] = grant.Grant.ID
	}
	if reason != "" {
		row["reason"] = reason
	}
	if hint != "" {
		row["approver_hint"] = hint
	}
	return row
}

// settleDelegations proposes the grant of each delegation of the team and,
// when the person asked and may, approves it (or, under the governed profile,
// leaves the request for another person). It never fails the import: the team
// is committed, and a grant it could not record stays for the review.
func (h *Handler) settleDelegations(ctx context.Context, project objectids.ProjectID, actor objectids.UserID, doc setupDoc, outcome importOutcome, approve bool) []map[string]any {
	rows := []map[string]any{}
	if h.importDelegations == nil {
		return rows
	}
	governed, secondApprover := h.importDelegations.ApprovalMode(ctx, project)
	for _, edge := range doc.setupEdges() {
		caller, callerOK := outcome.agents[edge.caller]
		callee, calleeOK := outcome.agents[edge.callee]
		if !callerOK || !calleeOK {
			continue
		}
		if governed && edgeNeedsTargetList(edge) {
			rows = append(rows, delegationRow(caller.appID, callee.appID, nil, delegationPending, reasonTargetList, hintEditorOfCaller))
			continue
		}
		kind := dg.EdgeAgentTool
		if agentTypeOf(doc.agents[edge.caller]) == "pipeline" {
			kind = dg.EdgePipelineChild
		}
		view, err := h.importDelegations.Propose(ctx, appgrants.ProposeRequest{
			ProjectID: project, CallerID: caller.appID, CalleeID: callee.appID, CalleeVersionID: callee.versionID,
			EdgeKind: kind, Origin: dg.OriginAttach, Actor: actor,
		})
		if errors.Is(err, dg.ErrActiveEdgeExists) {
			view, err = h.activeGrantOfEdge(ctx, project, caller.appID, callee.appID)
		}
		switch {
		case errors.Is(err, dg.ErrInvalid):
			continue // the callee holds nothing a grant could list
		case err != nil:
			slog.WarnContext(ctx, "team import: a delegation grant was not recorded", "caller", caller.appID, "callee", callee.appID, "error", err)
			rows = append(rows, delegationRow(caller.appID, callee.appID, nil, delegationPending, reasonNotRecorded, hintEditorOfCaller))
			continue
		}
		rows = append(rows, h.settleGrant(ctx, project, actor, caller.appID, callee.appID, view, approve, governed, secondApprover))
	}
	return rows
}

func (h *Handler) settleGrant(ctx context.Context, project objectids.ProjectID, actor objectids.UserID, caller, callee objectids.ApplicationID,
	view appgrants.View, approve, governed, secondApprover bool) map[string]any {
	switch {
	case view.Grant.State == dg.StateApproved:
		return delegationRow(caller, callee, &view, delegationApproved, "", "")
	case !approve:
		return delegationRow(caller, callee, &view, delegationPending, reasonNotAsked, hintEditorOfCaller)
	case governed || view.Grant.Governed:
		// The grant carries its change request; another person decides it.
		return delegationRow(caller, callee, &view, delegationRequested, "", hintAnotherPerson)
	case secondApprover:
		return delegationRow(caller, callee, &view, delegationPending, reasonSecondApprover, hintAnotherPerson)
	}
	approved, err := h.importDelegations.Approve(ctx, project, caller, view.Grant.ID, actor, nil)
	switch {
	case err == nil && len(approved.Grant.Omitted) > 0:
		// The approver holds only part of what the callee holds: the grant
		// covers that part and the rest is left out. Saying "approved" would
		// claim the whole.
		return delegationRow(caller, callee, &approved, delegationPending, reasonItemsWithheld, hintAnotherPerson)
	case err == nil:
		return delegationRow(caller, callee, &approved, delegationApproved, "", "")
	case errors.Is(err, dg.ErrGoverned):
		return delegationRow(caller, callee, &view, delegationRequested, "", hintAnotherPerson)
	case errors.Is(err, dg.ErrSelfApproval):
		return delegationRow(caller, callee, &view, delegationPending, reasonSecondApprover, hintAnotherPerson)
	case errors.Is(err, dg.ErrNothingToApprove):
		return delegationRow(caller, callee, &view, delegationPending, reasonNothingToApprove, hintEditorOfCaller)
	}
	slog.WarnContext(ctx, "team import: a delegation grant was not approved", "caller", caller, "callee", callee, "error", err)
	return delegationRow(caller, callee, &view, delegationPending, reasonNotRecorded, hintEditorOfCaller)
}

// activeGrantOfEdge reads the grant an edge already has: the sync that runs
// after a save may have written it first.
func (h *Handler) activeGrantOfEdge(ctx context.Context, project objectids.ProjectID, caller, callee objectids.ApplicationID) (appgrants.View, error) {
	views, err := h.importDelegations.List(ctx, project, caller, false)
	if err != nil {
		return appgrants.View{}, err
	}
	for _, view := range views {
		if view.Grant.Edge.CalleeEntityID == callee && (view.Grant.State == dg.StatePending || view.Grant.State == dg.StateApproved) {
			return view, nil
		}
	}
	return appgrants.View{}, dg.ErrNotFound
}

// edgeNeedsTargetList is true when a toolkit of the edge has targets and an
// empty list. A list the parser refuses was refused before the import.
func edgeNeedsTargetList(edge setupEdge) bool {
	for _, use := range edge.uses {
		if !toolkittargets.HasTargets(use.toolkit.kind) {
			continue
		}
		if list, err := setupTargets(use.toolkit); err == nil && len(list) == 0 {
			return true
		}
	}
	return false
}

func agentTypeOf(entry map[string]any) string {
	versions, _ := entry["versions"].([]any)
	if len(versions) == 0 {
		return ""
	}
	version, _ := versions[0].(map[string]any)
	kind, _ := version["agent_type"].(string)
	return kind
}

// teamSetupResult says what the setup step did.
func (h *Handler) teamSetupResult(ctx context.Context, project objectids.ProjectID, actor objectids.UserID, doc setupDoc,
	outcome importOutcome, prepared preparedSetup, approve bool) map[string]any {
	// The team is committed: a client that has gone away must not leave the
	// grants half settled.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settleTimeout)
	defer cancel()
	connection := map[string]bool{}
	for _, row := range outcome.resultToolkits {
		if needs, _ := row[setupToolkitNeedsConnection].(bool); needs {
			id, _ := row["id"].(string)
			connection[id] = true
		}
	}
	toolkitRows := []map[string]any{}
	for _, uuid := range setupToolkitOrder(outcome.toolkits) {
		id := outcome.toolkits[uuid]
		if doc.toolkits[uuid].kind == "application" {
			continue // a sub-agent link holds no credential
		}
		state := setupCredentialNotNeeded
		switch {
		case len(prepared.credentials[uuid]) > 0:
			state = setupCredentialBound
		case len(h.credentialFieldsOf(doc.toolkits[uuid].kind)) > 0 || connection[id.String()]:
			state = setupCredentialMissing
		}
		toolkitRows = append(toolkitRows, map[string]any{"import_uuid": uuid, "toolkit_id": id, "credential_state": state})
	}
	agentRows := []map[string]any{}
	for _, uuid := range doc.agentOrder {
		written, found := outcome.agents[uuid]
		if !found {
			continue
		}
		tier := "low"
		if chosen, ok := prepared.tiers[uuid]; ok {
			tier = string(chosen)
		}
		agentRows = append(agentRows, map[string]any{"import_uuid": uuid, "application_id": written.appID, "risk_tier": tier})
	}
	return map[string]any{
		"delegations": h.settleDelegations(ctx, project, actor, doc, outcome, approve),
		"toolkits":    toolkitRows, "agents": agentRows,
	}
}

func setupToolkitOrder(toolkits map[string]objectids.ToolkitID) []string {
	keys := make([]string, 0, len(toolkits))
	for key := range toolkits {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
