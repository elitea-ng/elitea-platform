package adminaccess

// The console action table (ADR-0059 decision 6, R4.9, issue 2623).
//
// An item's level says whether the caller can change the page at all. Some
// controls on a page are narrower than their item: Delete on Projects needs
// projects.projects.project.delete, while Projects is at write for a holder of
// project.create alone. The console used to read those narrower names from a
// permission list the admin SPA handler injected into the page. That list is
// gone: the capability document carries, beside the items, the actions the
// caller holds, by stable ids that name no permission. The console disables
// (never hides) a control whose action is absent.
//
// Each action names the permissions its routes' gates accept, the narrow name
// beside the legacy name it narrows, as the item table does. Like the items,
// an action is presentation: every route keeps its own gate.

import "slices"

// ConsoleAction is one action of the console.
type ConsoleAction struct {
	// ID is stable: the console keys its controls on it.
	ID string
	// Permissions are the names that open it, each a row of the permission
	// table.
	Permissions []string
}

func consoleAction(id string, permissions ...string) ConsoleAction {
	return ConsoleAction{ID: id, Permissions: permissions}
}

// The elevation list and the Access reads: GET /console/access/roles and
// GET /console/access/elevations accept access.roles.view or one of the two
// broader names it narrows. GET /console/access/elevations?awaiting_review=true
// (the caller's own review queue) also accepts access.breakglass.review
// (issue 3191); that is the break_glass_review action, not access_read.
var accessReadPermissions = []string{AccessRolesView, AdminAuthUsers, ModesUsers}

// consoleActions is the table, sorted by id.
var consoleActions = []ConsoleAction{
	consoleAction("access_read", accessReadPermissions...),
	consoleAction("access_review_export", append(slices.Clone(accessReadPermissions), EntitlementsExport)...),
	consoleAction("audit_trail_view", ModelsAdminAuditTrailView),
	consoleAction("break_glass_approve", AccessBreakglassApprove),
	consoleAction("break_glass_manage", AccessBreakglassManage),
	consoleAction("break_glass_request", AccessBreakglassRequest),
	consoleAction("break_glass_review", AccessBreakglassReview),
	// The runtime mode of credential governance (ADR-0039 A2.7): confirm and
	// decline, and propose and cancel. No console item carries either name, so
	// the Agent registry item cannot say this.
	consoleAction("credential_governance_mode_approve", CredentialGovernanceModeApprove),
	consoleAction("credential_governance_mode_manage", CredentialGovernanceModeManage),
	consoleAction("descriptor_activate", ProviderHubDescriptorActivate),
	consoleAction("entitlements_export", EntitlementsExport),
	// A guardrail row of Model limits and rules; the legacy name is its alternative.
	consoleAction("guardrails_manage", LLMGuardrailsManage),
	consoleAction("legal_hold_manage", LegalHoldManage),
	// Throttle user from a security signal drawer (ADR-0058 E5.14c): the
	// throttle route needs llm.policy.manage beside the review action.
	consoleAction("llm_policy_manage", LLMPolicyManage),
	consoleAction("mcp_catalogue_manage", MCPCatalogueManage),
	consoleAction("microsoft_apps_manage", ConfigurationMicrosoftApps),
	consoleAction("native_clients_manage", ConfigurationNativeClients),
	consoleAction("operations_manage", PlatformOperationsManage),
	consoleAction("project_create", ProjectsProjectCreate),
	consoleAction("project_delete", ProjectsProjectDelete),
	consoleAction("projects_edit", ProjectsProjectsEdit),
	consoleAction("retention_manage", RetentionManage),
	consoleAction("role_create", ConfigurationRolesRolesCreate),
	consoleAction("role_delete", ConfigurationRolesRolesDelete),
	consoleAction("role_permissions_edit", ConfigurationRolesPermissionsEdit),
	consoleAction("role_permissions_view", ConfigurationRolesPermissionsView),
	consoleAction("role_rename", ConfigurationRolesRolesEdit),
	// A security signal drawer's central evidence read of a non-member
	// (ADR-0058 E5.4b): the administration resolve route's gate.
	consoleAction("runs_evidence_read", RunsEvidenceRead),
	// Suspend agent from a security signal drawer (ADR-0058 E5.5b), with
	// security_signals_review; the Kill switch item carries the same name.
	consoleAction("safety_suspend", SafetySuspend),
	consoleAction("schedules_edit", ConfigurationSchedulingSchedulesEdit),
	consoleAction("secrets_create", ConfigurationSecretsSecretCreate),
	consoleAction("secrets_delete", ConfigurationSecretsSecretDelete),
	consoleAction("secrets_edit", ConfigurationSecretsSecretEdit),
	// The reveal route reads a value with configuration.secrets.secret.view.
	consoleAction("secrets_reveal", ConfigurationSecretsSecretView),
	// The Export tab of Security signals (ADR-0058 E5.10): the sink read,
	// test and re-drive routes; no console item carries it.
	consoleAction("security_export_manage", SecurityExportManage),
	// The Rules tab of Security signals (ADR-0058 E5.13c): a rule's edit and
	// reset; the Security signals item is read-level, so it cannot say this.
	consoleAction("security_signals_manage", SecuritySignalsManage),
	// Open user from a security signal drawer (ADR-0058 E5.5b): no built-in
	// role holds it and no console item carries it.
	consoleAction("security_signals_reidentify", SecuritySignalsReidentify),
	// A security signal's triage state and responses (ADR-0058 E5.5b); the
	// Security signals item is read-level, so it cannot say this.
	consoleAction("security_signals_review", SecuritySignalsReview),
	consoleAction("toolkit_type_manage", ToolkitCatalogueTypeManage),
	consoleAction("users_manage", AdminAuthUsers),
}

// ConsoleActions returns the action table, sorted by id.
func ConsoleActions() []ConsoleAction {
	actions := make([]ConsoleAction, len(consoleActions))
	for i, action := range consoleActions {
		action.Permissions = slices.Clone(action.Permissions)
		actions[i] = action
	}
	return actions
}

// ConsoleActionsHeld answers the ids of the actions the administration set
// held opens, sorted. A name the permission table does not know opens
// nothing.
func ConsoleActionsHeld(held Set) []string {
	ids := []string{}
	for _, action := range consoleActions {
		for _, name := range action.Permissions {
			if _, known := Lookup(name); known && held[name] {
				ids = append(ids, action.ID)
				break
			}
		}
	}
	return ids
}

// elevationRouteActions are the console actions whose controls call the
// elevation routes (request, approve, review, the reverts list): routes a
// sealed session cannot use, except the end of its own elevation.
var elevationRouteActions = []string{
	"break_glass_approve", "break_glass_manage", "break_glass_request", "break_glass_review",
}

// ConsoleActionsHeldBy is ConsoleActionsHeld for a caller whose credential is
// known: a sealed session is not told it holds an action that only calls an
// elevation route, so the console does not call a route that would refuse it.
// It adds nothing for any caller and removes only those four ids.
func ConsoleActionsHeldBy(held Set, sealed bool) []string {
	ids := ConsoleActionsHeld(held)
	if sealed {
		ids = slices.DeleteFunc(ids, func(id string) bool { return slices.Contains(elevationRouteActions, id) })
	}
	return ids
}
