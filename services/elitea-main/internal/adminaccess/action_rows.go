package adminaccess

import (
	"net/http"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/consoleaddr"
)

// The route prefixes of the administration surface.
const (
	adminPrefix = consoleaddr.APIPrefix
	corePrefix  = "/api/v2/elitea_core"
)

// ConfigurationValuesPattern is the Configuration value route. Its PUT has one
// action per section, selected by the {plugin} segment.
const ConfigurationValuesPattern = adminPrefix + "/plugin_config_values/console/{plugin}"

// AuthUsersActionPattern is the user action route. Its POST has one action per
// `action` of the body (AuthUsersAction in internal/api/v2/admin/users.go).
const AuthUsersActionPattern = adminPrefix + "/auth_users/{mode}"

// The Access reads with an action entry (actions.go, "A GET or HEAD changes
// nothing"): the sealed credential list (ADR-0059 R2.17) and the access
// posture (R2.14a).
const (
	SealedCredentialsPattern = adminPrefix + "/access/sealed_credentials"
	AccessPosturePattern     = adminPrefix + "/access/posture"
)

// The elevation request routes (ADR-0059 R2.2b): the request, its answers,
// the caller's own request, the approval queue and the history.
const (
	ElevationsPattern        = adminPrefix + "/access/elevations"
	ElevationsMinePattern    = adminPrefix + "/access/elevations/mine"
	ElevationsPendingPattern = adminPrefix + "/access/elevations/pending"
	ElevationApprovePattern  = adminPrefix + "/access/elevations/{elevationID}/approve"
	ElevationDenyPattern     = adminPrefix + "/access/elevations/{elevationID}/deny"
	// The start and the early end (R2.2c).
	ElevationStartPattern = adminPrefix + "/access/elevations/{elevationID}/start"
	ElevationEndPattern   = adminPrefix + "/access/elevations/{elevationID}/end"
)

// The review after use (ADR-0059 R2.9a): the review of one elevation, its
// attestation, and the revert list of the platform administrators.
const (
	ElevationReviewPattern = adminPrefix + "/access/elevations/{elevationID}/review"
	RevertsPattern         = adminPrefix + "/access/reverts"
	RevertHandledPattern   = adminPrefix + "/access/reverts/{itemID}/handled"
	// ElevationAcknowledgePattern acknowledges an elevation nobody
	// independent could review (R2.9c).
	ElevationAcknowledgePattern = adminPrefix + "/access/elevations/{elevationID}/acknowledge"
)

// IdentityProviderSavePattern is the identity provider save, whose handler
// classifies the save and applies the token rule itself (TokenRuleInHandler).
const IdentityProviderSavePattern = adminPrefix + "/identity_providers/console/{key}"

// NativeClientSavePattern is the save of a registered native client, whose
// handler classifies the save (NativeClientSaveAction) and applies the reason,
// token and elevation rules itself.
const NativeClientSavePattern = adminPrefix + "/native_clients/console/{clientID}"

// The page of a plan an agent made (internal/api/v2/adminplans).
const (
	PlanPattern        = adminPrefix + "/plans/{planID}"
	PlanConfirmPattern = PlanPattern + "/confirm"
	PlanApplyPattern   = PlanPattern + "/apply"
	PlanDiscardPattern = PlanPattern + "/discard"
	// The approval of a critical plan from a client (ADR-0064 section 5, issue 3836):
	// the request, which sends the person to sign in again, and the completion.
	PlanApprovalPattern         = PlanPattern + "/approval"
	PlanApprovalCompletePattern = PlanApprovalPattern + "/complete"
	PlanSlotPattern             = PlanPattern + "/slots/{step}"
)

// The console assistant's panel (ADR-0064 section 4, issue 3831). A panel is the
// person's own record; the routes take a browser session only, and what the
// assistant then does is asked of the person's own grant, call by call.
const (
	AssistantPanelsPattern    = adminPrefix + "/assistant/panels"
	AssistantPanelPattern     = AssistantPanelsPattern + "/{panelID}"
	AssistantPanelTurnPattern = AssistantPanelPattern + "/turns"
)

// The routes whose handler classifies the write and applies the token rule
// itself (TokenRuleInHandler, issue 2993): the gateway governance rows
// (GovernanceRowAction), the global provider update
// (GlobalProviderUpdateAction) and the retention writes (RetentionAction).
const (
	GovernanceCreatePattern       = adminPrefix + "/gateway/governance"
	GovernanceRowPattern          = adminPrefix + "/gateway/governance/{id}"
	GlobalProviderUpdatePattern   = adminPrefix + "/gateway/providers/{configID}"
	RetentionPolicyPattern        = adminPrefix + "/retention/policies/{dataClass}"
	RetentionProjectPolicyPattern = adminPrefix + "/retention/policies/{dataClass}/projects/{projectID}"
)

// write is an entry with no danger: no reason, elevation `allow`, token
// `allowed`.
func write(method, pattern, permission string) Action {
	return Action{Method: method, Pattern: pattern, Permission: permission}
}

// read is the entry of a GET the ADR restricts beyond its gate (actions.go,
// "A GET or HEAD changes nothing").
func read(pattern, permission string) Action { return write(http.MethodGet, pattern, permission) }

func post(pattern, permission string) Action  { return write(http.MethodPost, pattern, permission) }
func put(pattern, permission string) Action   { return write(http.MethodPut, pattern, permission) }
func del(pattern, permission string) Action   { return write(http.MethodDelete, pattern, permission) }
func admin(path string) string                { return adminPrefix + path }
func core(path string) string                 { return corePrefix + path }
func (a Action) dangerous() Action            { a.Danger = DangerDangerous; return a }
func (a Action) elevation(e Elevation) Action { a.Elevation = e; return a }
func (a Action) critical(e Elevation) Action  { a.Danger = DangerCritical; a.Elevation = e; return a }
func (a Action) selected(s Selector) Action   { a.Selector = s; a.Name = s.Value; return a }
func (a Action) tokenNever() Action           { a.Token = TokenNever; return a }
func (a Action) consoleOnly() Action          { a.ConsoleOnly = true; return a }
func (a Action) ownRecord() Action            { a.OwnRecord = true; return a }

func (a Action) outcome(c Classifier, outcome string) Action {
	a.Classifier = c
	a.Name = ActionName(a.Selector.Value, outcome)
	return a
}

// section is the PUT of one Configuration section. permission is the
// section's narrow write permission (its `access`, config_section_access.go).
func section(id, permission string) Action {
	return put(ConfigurationValuesPattern, permission).selected(Selector{In: SelectPath, Field: "plugin", Value: id})
}

// userAction is one `action` of POST /console/auth_users/{mode}.
func userAction(action string) Action {
	return post(AuthUsersActionPattern, AdminAuthUsers).selected(Selector{In: SelectBody, Field: "action", Value: action})
}

// actionRows is the action table. The first danger list of ADR-0059 decision 6
// is encoded here, with the elevation values of decision 5. Every entry with
// no danger has the defaults of write.
//
// Keep it in step with the router: internal/api/administration_surface_test.go
// fails on a write route of the surface with no entry, and on an entry whose
// route the surface does not have.
func actionRows() []Action {
	const (
		sealed = ElevationSealed
		deny   = ElevationDeny
		flag   = ElevationFlag
		allow  = ElevationAllow
	)
	retention := func(a Action) []Action {
		return []Action{
			a.outcome(ClassifyRetention, OutcomeShorten).critical(deny),
			a.outcome(ClassifyRetention, OutcomeLengthen),
		}
	}
	// A governance row write: the route gate admits llm.policy.manage or
	// llm.guardrails.manage (or configuration.governance), and the handler
	// decides by the kind of the row (internal/api/gateway/gates.go).
	//
	// The `other` outcome names llm.policy.manage, the narrowest name that
	// writes any of its kinds. It is an upper bound: the handler narrows it
	// further, and the egress allowlist, the MCP allowlist, the credential
	// policy and the budget alert row still take configuration.governance
	// alone. A reader of this table that decides admission must not treat
	// llm.policy.manage as enough for those kinds; splitting the outcome per
	// kind is a change to ClassifyGovernanceRow.
	governanceRow := func(method, pattern string) []Action {
		return []Action{
			write(method, pattern, LLMGuardrailsManage).outcome(ClassifyGovernanceRow, OutcomeGuardrail).critical(allow),
			write(method, pattern, LLMPolicyManage).outcome(ClassifyGovernanceRow, OutcomeOther),
		}
	}

	rows := []Action{
		// The two Access reads the ADR restricts beyond their gate. The
		// sealed credential list (R2.17) names who holds emergency access:
		// an elevation cannot read it (decision 5) and a token never does.
		// The access posture (R2.14a) is an ordinary read, and its entry
		// says so: a scoped token that holds access.roles.view reads it.
		read(SealedCredentialsPattern, AccessBreakglassManage).elevation(deny).tokenNever(),
		read(AccessPosturePattern, AccessRolesView),

		// The elevation requests (R2.2b). No token calls an elevation
		// route (decision 5, "Tokens"; decision 7, the credentials table),
		// whatever its scopes: every entry says `token: never`, and the
		// routes refuse every credential but a browser session before
		// their gate. The ledger's writes are `deny` under an elevation
		// (R2.8, "the elevation ledger (approve, deny, review)"): the
		// request, too, since more time is a new request from a standing
		// holder. The reads change nothing an elevation could misuse.
		post(ElevationsPattern, AccessBreakglassRequest).elevation(deny).tokenNever(),
		post(ElevationApprovePattern, AccessBreakglassApprove).elevation(deny).tokenNever(),
		post(ElevationDenyPattern, AccessBreakglassApprove).elevation(deny).tokenNever(),
		// The start (R2.2c) is a ledger write and `deny` under an
		// elevation: a session holds one elevation, and more time is a new
		// request. The early end stays `allow`: the holder ends their own
		// elevation FROM the elevated session, and the ledger admits only
		// the holder and a standing approver.
		post(ElevationStartPattern, AccessBreakglassRequest).elevation(deny).tokenNever(),
		post(ElevationEndPattern, AccessBreakglassRequest).tokenNever(),
		read(ElevationsMinePattern, AccessBreakglassRequest).tokenNever(),
		read(ElevationsPendingPattern, AccessBreakglassApprove).tokenNever(),
		// The list half of the route. With awaiting_review=true its gate
		// also accepts access.breakglass.review (issue 3191, the caller's
		// own review queue), but a Selector picks on the body or the path
		// only, never the query, so this one row names the list permission
		// for both: a read changes nothing, and the recorded action of a
		// queue read names access.roles.view even when the review
		// permission admitted it.
		read(ElevationsPattern, AccessRolesView).tokenNever(),
		// The review after use (R2.9a): an attestation and the revert
		// list. The review is the elevation ledger's, so `deny` under an
		// elevation; marking a revert entry handled too, since the revert
		// list is the record of what an elevation did. No token.
		read(ElevationReviewPattern, AccessBreakglassReview).tokenNever(),
		post(ElevationReviewPattern, AccessBreakglassReview).elevation(deny).tokenNever(),
		read(RevertsPattern, AccessBreakglassManage).tokenNever(),
		post(RevertHandledPattern, AccessBreakglassManage).elevation(deny).tokenNever(),
		// The acknowledgement of an elevation nobody independent could
		// review (R2.9c): a standing global administrator only, so `deny`
		// under an elevation (which can supply super_admin), and no token.
		post(ElevationAcknowledgePattern, SuperAdminPermission).elevation(deny).tokenNever(),

		// The page of a plan an agent made (ADR-0064 section 5). The caller sees
		// their own plans only, and each step is asked its own permission by the
		// step runner. The confirmation lets the agent apply a dangerous plan; the
		// apply runs the critical and console only ones, so it needs a recent
		// sign-in. Neither is done under an elevation, and no token reaches any
		// of the four: they take a browser session only.
		read(PlanPattern, "").ownRecord().tokenNever(),
		post(PlanConfirmPattern, "").ownRecord().dangerous().elevation(deny).tokenNever(),
		post(PlanApplyPattern, "").ownRecord().critical(deny),
		post(PlanDiscardPattern, "").ownRecord().tokenNever(),
		// The console assistant's panel: opened, closed and spoken to by its owner.
		post(AssistantPanelsPattern, "").ownRecord().tokenNever(),
		del(AssistantPanelPattern, "").ownRecord().tokenNever(),
		post(AssistantPanelTurnPattern, "").ownRecord().tokenNever(),
		// The approval of a critical plan that a client made (issue 3836). Asking is
		// a decision about a critical change, so it needs a reason as the
		// confirmation does; the person signs in again before the completion
		// records anything. Neither is done under an elevation, and no token
		// reaches either.
		post(PlanApprovalPattern, "").ownRecord().dangerous().elevation(deny).tokenNever(),
		post(PlanApprovalCompletePattern, "").ownRecord().elevation(deny).tokenNever(),
		// The credential slot of a step of such a plan (issue 3824): the value waits
		// and changes nothing, and the gates of the step itself decide who enters
		// it. Not under an elevation, as the confirmation.
		read(PlanSlotPattern, "").ownRecord().tokenNever(),
		put(PlanSlotPattern, "").ownRecord().elevation(deny).tokenNever(),
		del(PlanSlotPattern, "").ownRecord().tokenNever(),

		// People and access: users.
		userAction("delete").dangerous().elevation(flag),
		// Assigns or removes an administrator role. Provisional under an
		// elevation (decision 5), so flagged rather than refused.
		userAction("set_admin_role").critical(flag).consoleOnly(),
		put(admin("/user_suspend/{mode}/{userID}"), AdminAuthUsers).
			outcome(ClassifyUserSuspend, OutcomeSuspend).dangerous().elevation(flag),
		put(admin("/user_suspend/{mode}/{userID}"), AdminAuthUsers).
			outcome(ClassifyUserSuspend, OutcomeUnsuspend).elevation(flag),
		del(admin("/native_devices/console/{deviceID}"), AdminAuthUsers).elevation(flag),
		post(admin("/user_invite/console"), ModesUsers).elevation(flag),
		// The second assignment route: writes auth_core__user_role like
		// set_admin_role.
		post(admin("/modes/console"), ModesUsers).critical(flag).consoleOnly(),
		del(admin("/modes/console"), ModesUsers).critical(flag).consoleOnly(),
		// Bulk membership invites across projects.
		post(admin("/invites_bulk/console"), InvitesBulkProjects).dangerous().elevation(flag),

		// People and access: the role matrix and the roles.
		put(admin("/permissions/{scope}/{mode}"), ConfigurationRolesPermissionsEdit).critical(deny).consoleOnly(),
		// "Apply to Projects": pushes the central matrix onto every shared
		// project.
		post(admin("/permissions/{scope}/{mode}"), ConfigurationRolesPermissionsEdit).critical(deny).consoleOnly(),
		// The early replacement of the legacy names in one custom role
		// (R4.5): a matrix edit.
		post(admin("/access/legacy_permissions/{role}/replace"), ConfigurationRolesPermissionsEdit).critical(deny).
			consoleOnly(),
		// The matrix of every personal or team project at once.
		put(admin("/user_project_permissions/console"), ConfigurationRolesUserProjectPermsEdit).critical(deny).
			consoleOnly(),
		post(admin("/roles/{scope}/{mode}"), ConfigurationRolesRolesCreate).elevation(deny).consoleOnly(),
		put(admin("/roles/{scope}/{mode}"), ConfigurationRolesRolesEdit).consoleOnly(),
		// Deleting a role removes it, an administrator role included, from
		// every holder.
		del(admin("/roles/{scope}/{mode}"), ConfigurationRolesRolesDelete).critical(deny).consoleOnly(),

		// People and access: SCIM. Split by action (R0.4c): minting, rotating
		// and deleting a client are trust actions (identity.sso.trust.manage or
		// super_admin, in the handler); a revoke and the bindings are settings.
		// A binding write also meets the role rule of #2555. A binding to an
		// ADMINISTRATION role is a trust action, refused in the handler without
		// identity.sso.trust.manage by a standing role, and refused to every
		// elevation (R4.4a, issue 2550; api/v2/admin/scim_admin_role_binding.go).
		post(admin("/scim_clients/console"), IdentitySSOTrustManage).critical(sealed).consoleOnly(),
		post(admin("/scim_clients/console/{id}/rotate"), IdentitySSOTrustManage).critical(sealed).consoleOnly(),
		post(admin("/scim_clients/console/{id}/revoke"), IdentitySSOSettingsManage).dangerous(),
		del(admin("/scim_clients/console/{id}"), IdentitySSOTrustManage).dangerous().consoleOnly(),
		post(admin("/scim_group_bindings/console"), IdentitySSOSettingsManage).critical(deny).consoleOnly(),
		put(admin("/scim_group_bindings/console/{id}"), IdentitySSOSettingsManage).critical(deny).consoleOnly(),
		del(admin("/scim_group_bindings/console/{id}"), IdentitySSOSettingsManage).critical(deny).consoleOnly(),

		// Security: identity providers. The PUT is split by the fields it
		// changes (R0.4c): a trust change and turning a provider off need
		// identity.sso.trust.manage or super_admin in the handler (issue 2558),
		// as do the delete and the re-bind; the rest is settings.
		//
		// The trust entries here and above name identity.sso.trust.manage.
		// The route gate also admits the settings name and the legacy name, so
		// that the handler (requireIdentityTrust) writes the refusal; the
		// handler accepts identity.sso.trust.manage or
		// admin.auth.users.super_admin, which only super_admin holds.
		put(IdentityProviderSavePattern, IdentitySSOTrustManage).
			outcome(ClassifyIdentityProvider, OutcomeTrust).critical(sealed).consoleOnly(),
		put(admin("/identity_providers/console/{key}"), IdentitySSOTrustManage).
			outcome(ClassifyIdentityProvider, OutcomeDisable).critical(flag).consoleOnly(),
		put(admin("/identity_providers/console/{key}"), IdentitySSOSettingsManage).
			outcome(ClassifyIdentityProvider, OutcomeSettings).elevation(flag),
		del(admin("/identity_providers/console/{key}"), IdentitySSOTrustManage).critical(sealed).consoleOnly(),
		// Moves linked accounts onto the provider's issuer: the identity
		// mapping.
		post(admin("/identity_providers/console/{key}/rebind"), IdentitySSOTrustManage).critical(sealed).consoleOnly(),

		// Security: retention and legal holds.
		post(admin("/legal_holds"), LegalHoldManage),
		post(admin("/legal_holds/{id}/release"), LegalHoldManage).critical(deny),

		// Projects.
		post("/api/v2/projects/project/{mode}", ProjectsProjectCreate),
		// The administration mode only; the user-facing delete in the default
		// mode is not on the surface.
		del("/api/v2/projects/project/{mode}/{projectID}", ProjectsProjectDelete).critical(allow),
		put(admin("/project_suspend/{mode}/{projectID}"), ProjectsProjectsEdit),
		put(admin("/project_cloud_executor/console/{projectID}"), ProjectsProjectsEdit).elevation(flag),
		// The central member routes (ADR-0059 R0.6a): the gate accepts
		// projects.members.manage beside each legacy name.
		post(admin("/users/console/{projectID}"), ProjectsMembersManage).elevation(flag),
		put(admin("/users/console/{projectID}"), ProjectsMembersManage).elevation(flag),
		del(admin("/users/console/{projectID}"), ProjectsMembersManage).elevation(flag),
		post(admin("/users/{mode}/{projectID}"), ConfigurationUsersUsersCreate).elevation(flag),
		put(admin("/users/{mode}/{projectID}"), ConfigurationUsersUsersEdit).elevation(flag),
		// The `{mode}` pattern with mode `administration` reaches the static
		// central removal route above (R0.6a).
		del(admin("/users/{mode}/{projectID}"), ConfigurationUsersUsersDelete).elevation(flag),
		// A guarded project setting of any project through the central
		// override (ADR-0059 R0.6b): only the allowlisted pairs of
		// central_override.go. Flagged under an elevation (decision 5).
		post("/api/v2/configurations/configurations/{projectID}", ProjectsSettingsManage).elevation(flag),
		post("/api/v2/configurations/configurations/{mode}/{projectID}", ProjectsSettingsManage).elevation(flag),
		put("/api/v2/configurations/configuration/{projectID}/{configID}", ProjectsSettingsManage).elevation(flag),
		put("/api/v2/configurations/configuration/{mode}/{projectID}/{configID}", ProjectsSettingsManage).elevation(flag),
		del("/api/v2/configurations/configuration/{projectID}/{configID}", ProjectsSettingsManage).elevation(flag),
		del("/api/v2/configurations/configuration/{mode}/{projectID}/{configID}", ProjectsSettingsManage).elevation(flag),
		put(admin("/moderation_status/console"), AdminModerationEdit),

		// Models and spend: budgets.
		put(core("/project_budget/console/{projectID}/budget"), ModelsAdminProjectBudgetsEdit),
		del(core("/project_budget/console/{projectID}/budget"), ModelsAdminProjectBudgetsEdit),
		put(core("/user_budget/console/{projectID}/user_budget/{userID}"), ModelsAdminProjectBudgetsEdit),
		del(core("/user_budget/console/{projectID}/user_budget/{userID}"), ModelsAdminProjectBudgetsEdit),

		// Models and spend: the gateway (ADR-0059 R0.3). Each route's gate
		// accepts the narrow name below or configuration.governance.
		// Creating a global provider sets its endpoint, credential and keyless
		// identity, so it is critical like changing them.
		post(admin("/gateway/providers"), LLMCatalogueManage).critical(flag),
		put(GlobalProviderUpdatePattern, LLMCatalogueManage).
			outcome(ClassifyGlobalProvider, OutcomeRoute).critical(flag),
		put(GlobalProviderUpdatePattern, LLMCatalogueManage).
			outcome(ClassifyGlobalProvider, OutcomeSettings),
		del(admin("/gateway/providers/{configID}"), LLMCatalogueManage).dangerous(),
		// check, revalidate and the provider model listing call out with the
		// stored credential, so they take the manage name, not the view.
		post(admin("/gateway/providers/{configID}/check"), LLMCatalogueManage),
		post(admin("/gateway/providers/{configID}/models"), LLMCatalogueManage),
		post(admin("/gateway/providers/{configID}/revalidate"), LLMCatalogueManage),
		// Platform web search provider keys (#4199). The {provider} segment is
		// the configuration type. Setting a key chooses which vendor account
		// every project's search traffic goes to, so it is critical like
		// creating a global provider; withdrawing it is dangerous. The test
		// reads the stored key server-side and changes nothing.
		put(admin("/web-providers/{provider}"), LLMCatalogueManage).critical(flag),
		del(admin("/web-providers/{provider}"), LLMCatalogueManage).dangerous(),
		post(admin("/web-providers/{provider}/test"), LLMCatalogueManage),
		post(admin("/gateway/platform_models"), LLMCatalogueManage),
		put(admin("/gateway/platform_models/{configID}"), LLMCatalogueManage),
		del(admin("/gateway/platform_models/{configID}"), LLMCatalogueManage).dangerous(),
		put(admin("/gateway/default_model"), LLMCatalogueManage),
		del(admin("/gateway/default_model"), LLMCatalogueManage),
		put(admin("/gateway/models"), LLMCatalogueManage),
		del(admin("/gateway/models/{id}"), LLMCatalogueManage),
		put(admin("/gateway/metered-prices"), LLMCatalogueManage),
		put(admin("/gateway/budget-alerts"), LLMAlertsManage),
		// Changes nothing: a read behind the policy view gate.
		post(admin("/gateway/governance/validate-cel"), LLMPolicyView),

		// Agents and governance.
		post(admin("/execution_suspensions"), SafetySuspend).
			outcome(ClassifySuspensionScope, OutcomePlatform).dangerous(),
		post(admin("/execution_suspensions"), SafetySuspend).outcome(ClassifySuspensionScope, OutcomeScoped),
		post(admin("/execution_suspensions/{suspension_id}:resume"), SafetySuspend),
		// The security signal rules (ADR-0058 E5.13a): every action of
		// security.signals.manage is `deny` under an elevation (decision 8
		// rule 7). There is no delete route.
		put(admin("/security_signal_rules/{rule_id}"), SecuritySignalsManage).elevation(deny),
		post(admin("/security_signal_rules/{rule_id}/reset"), SecuritySignalsManage).elevation(deny),
		// The dry run (E5.15, issue 2417) writes nothing, but it is an
		// action of security.signals.manage: `deny`, as every other.
		post(admin("/security_signal_rules/{rule_id}:dry_run"), SecuritySignalsManage).elevation(deny),
		// The notification routes (E5.6d, issue 2673): the writes of
		// security.signals.manage, `deny` under an elevation.
		post(admin("/security_signal_routes"), SecuritySignalsManage).elevation(deny),
		put(admin("/security_signal_routes/{route_id}"), SecuritySignalsManage).elevation(deny),
		del(admin("/security_signal_routes/{route_id}"), SecuritySignalsManage).elevation(deny),
		// The triage (ADR-0058 E5.5a, issue 2407): the actions of
		// security.signals.review are `flag` under an elevation (decision 8
		// rule 7). suspend_agent also needs safety.suspend, checked in the
		// handler.
		put(admin("/security_signals/{signal_id}/review"), SecuritySignalsReview).elevation(flag),
		post(admin("/security_signals/{signal_id}/actions/{action}"), SecuritySignalsReview).elevation(flag),
		// The early end of a security signal response (ADR-0058 E5.14a,
		// issue 2416, and E5.14b, issue 2676): `flag`, as the triage
		// actions. throttle_user is one of the actions above; it also needs
		// a governance write permission, checked in the handler.
		post(admin("/security_signal_responses/{response_id}:end"), SecuritySignalsReview).elevation(flag),
		// Re-identification of a pseudonym (ADR-0058 E7.3, issue 2431):
		// every action of security.signals.reidentify is `deny` under an
		// elevation (decision 8 rule 7). The handler requires a reason code
		// in the body and audits each attempt.
		post(admin("/security_signals/console/reidentify"), SecuritySignalsReidentify).elevation(deny),
		// The central evidence reference read (ADR-0058 E7.1b, issue 2682):
		// a POST that changes nothing but reads stored step content, bound
		// to a signal the caller may view, with a reason code; the handler
		// audits every read and raises access.evidence_read.
		post(admin("/evidence_references/console/resolve"), RunsEvidenceRead),
		post(admin("/connector_inventory/requests"), ConnectorApprove),
		post(admin("/connector_requests/{requestID}/approve"), ConnectorApprove),
		post(admin("/connector_requests/{requestID}/reject"), ConnectorApprove),
		post(admin("/credential_inventory/revoke"), CredentialsInventoryManage).dangerous(),
		post(admin("/permission_trimming/remove"), CredentialsInventoryManage),
		// The scan writes the delegation grants a migration missed (R0.15).
		post(admin("/delegation_review/scan"), AgentsGovernanceManage),
		post(admin("/toolkit_types/console/bulk"), ToolkitCatalogueTypeManage),
		put(admin("/toolkit_types/console/{type}"), ToolkitCatalogueTypeManage),
		put(admin("/toolkit_types/console/{type}/projects/{projectID}"), ToolkitCatalogueTypeManage),
		del(admin("/toolkit_types/console/{type}/projects/{projectID}"), ToolkitCatalogueTypeManage),
		put(admin("/mcp_prebuilt_servers/console/{key}"), MCPCatalogueManage),
		del(admin("/mcp_prebuilt_servers/console/{key}"), MCPCatalogueManage),

		// Agents and governance: agent identities (mounted with the
		// governance flag on).
		// The runtime mode of credential governance: every change is
		// session-only (`token: never`, elevation denied). Raising the mode
		// and turning it off are dangerous; the confirm that lowers it is
		// critical, which the classifier cannot see before the body is read,
		// so the whole confirm entry is critical.
		post(admin("/credential_governance/changes"), CredentialGovernanceModeManage).dangerous().elevation(deny).tokenNever(),
		post(admin("/credential_governance/changes/{id}:cancel"), CredentialGovernanceModeManage).dangerous().elevation(deny).tokenNever(),
		post(admin("/credential_governance/changes/{id}:confirm"), CredentialGovernanceModeApprove).critical(deny).tokenNever(),
		post(admin("/credential_governance/changes/{id}:decline"), CredentialGovernanceModeApprove).dangerous().elevation(deny).tokenNever(),
		post(admin("/agent_identities"), AgentIdentityBindingsManage),
		post(admin("/agent_identities/{id}:approve"), AgentIdentityBindingsApprove),
		post(admin("/agent_identities/{id}:repin"), AgentIdentityBindingsManage),
		post(admin("/agent_identities/{id}:revoke"), AgentIdentityBindingsManage),
		post(admin("/agent_identities/{id}:suspend"), AgentIdentityBindingsManage),
		put(admin("/agent_identities/{id}/toolkits/{toolkitID}"), AgentIdentityBindingsManage),
		del(admin("/agent_identities/{id}/toolkits/{toolkitID}"), AgentIdentityBindingsManage),
		post(admin("/mandates"), AgentIdentityMandatesManage),
		post(admin("/mandates/{id}:approve"), AgentIdentityMandatesApprove),
		post(admin("/mandates/{id}:revoke"), AgentIdentityMandatesManage),
		post(admin("/mandates/{id}:suspend"), AgentIdentityMandatesManage),
		put(admin("/mandate_attachments/pipeline_schedules/{projectID}/{versionID}"), AgentIdentityMandatesManage),
		del(admin("/mandate_attachments/pipeline_schedules/{projectID}/{versionID}"), AgentIdentityMandatesManage),
		put(admin("/mandate_attachments/index_schedules/{projectID}/{toolkitID}/{indexName}"), AgentIdentityMandatesManage),
		del(admin("/mandate_attachments/index_schedules/{projectID}/{toolkitID}/{indexName}"), AgentIdentityMandatesManage),
		post(admin("/credential_references"), AgentIdentityBindingsManage),
		post(admin("/credential_references/{id}:activate"), AgentIdentityBindingsApprove),
		post(admin("/credential_references/{id}:attach"), AgentIdentityBindingsManage),
		post(admin("/credential_references/{id}:detach"), AgentIdentityBindingsManage),
		post(admin("/credential_references/{id}:retire"), AgentIdentityBindingsManage),
		post(admin("/credential_references/{id}:rotate"), AgentIdentityBindingsManage),
		post(admin("/credential_references/{id}:cancel_rotation"), AgentIdentityBindingsManage),
		post(admin("/external_agent_identities"), AgentIdentityExternalManage),
		post(admin("/external_agent_identities/{id}:provision"), AgentIdentityExternalManage),
		post(admin("/external_agent_identities/{id}:activate"), AgentIdentityBindingsApprove),
		post(admin("/external_agent_identities/{id}:suspend"), AgentIdentityExternalManage),
		post(admin("/external_agent_identities/{id}:resume"), AgentIdentityExternalManage),
		post(admin("/external_agent_identities/{id}:retire"), AgentIdentityExternalManage),

		// Platform.
		put(admin("/branding/console"), ConfigurationBranding),
		del(admin("/branding/console"), ConfigurationBranding).dangerous(),
		post(admin("/branding/assets/{kind}"), ConfigurationBranding),
		post(admin("/branding/package/console"), ConfigurationBranding),
		post(admin("/branding/package/console/versions/{digest}/restore"), ConfigurationBranding),
		post(admin("/branding/test_email/console"), ConfigurationBranding),
		put(admin("/email/console"), PlatformEmailManage).elevation(deny),
		post(admin("/email/test/console"), PlatformEmailManage),
		// Answers 405: maintenance is authored in the Maintenance section.
		put(admin("/maintenance/{mode}"), PlatformMaintenanceManage),
		post(admin("/background_jobs/console/pat_expiry_notices:run"), PlatformOperationsManage),
		post(admin("/background_jobs/console/security_signal_notifications:run"), PlatformOperationsManage),
		post(admin("/background_jobs/console/{kind}/{jobID}:cancel"), PlatformOperationsManage),
		put(admin("/platform_routines/console/{id}"), ConfigurationSchedulingSchedulesEdit),
		del(admin("/native_clients/console/{clientID}"), ConfigurationNativeClients),
		// The chain re-anchor (ADR-0058 E4.15a): a detection-weakening
		// change of security.signals.manage, so `deny` under an elevation
		// (decision 8 rule 7).
		post(admin("/audit_export/chain_reanchor"), SecuritySignalsManage).elevation(deny),
		// The administrator export sinks (ADR-0058 E4.3b): every action of
		// security.export.manage is `deny` under an elevation (decision 8
		// rule 7). A sink is a path out of the deployment.
		post(admin("/audit_export/sinks"), SecurityExportManage).elevation(deny),
		put(admin("/audit_export/sinks/{sink_id}"), SecurityExportManage).elevation(deny),
		del(admin("/audit_export/sinks/{sink_id}"), SecurityExportManage).elevation(deny),
		post(admin("/audit_export/sinks/{sink_id}/test"), SecurityExportManage).elevation(deny),
		post(admin("/audit_export/sinks/{sink_id}/backfill"), SecurityExportManage).elevation(deny),
		post(admin("/audit_export/sinks/{sink_id}/dead_letters/redrive"), SecurityExportManage).elevation(deny),
		post(admin("/microsoft_oauth_apps"), ConfigurationMicrosoftApps),
		put(admin("/microsoft_oauth_apps/settings"), ConfigurationMicrosoftApps),
		put(admin("/microsoft_oauth_apps/{id}"), ConfigurationMicrosoftApps),
		post(admin("/microsoft_oauth_apps/{id}/disable"), ConfigurationMicrosoftApps),
		post(admin("/microsoft_oauth_apps/{id}/enable"), ConfigurationMicrosoftApps),
		post(admin("/microsoft_oauth_apps/{id}/test"), ConfigurationMicrosoftApps),
		// Feature or delist a Marketplace listing: the moderation check in
		// the handler (eliteacore holdsModerationPermission), behind the
		// project's agent list gate. The surface reaches it since #2925.
		write(http.MethodPatch, core("/marketplace_listing/prompt_lib/{projectID}/{listingID}"), RuntimeAdminPublishedAgents),
		post(core("/register_descriptor/{projectID}"), ProviderHubDescriptorRegister),
		del(core("/register_descriptor/{projectID}"), ProviderHubDescriptorRegister),
		post(core("/register_descriptor/{projectID}/activate"), ProviderHubDescriptorActivate),
		post(core("/register_descriptor/{projectID}/deactivate"), ProviderHubDescriptorActivate),
		post("/api/v2/secrets/secret/console/{name}", ConfigurationSecretsSecretCreate),
		put("/api/v2/secrets/secret/console/{name}", ConfigurationSecretsSecretEdit),
		del("/api/v2/secrets/secret/console/{name}", ConfigurationSecretsSecretDelete),
	}

	// A save of a native client. Registering, enabling or changing an agent
	// client (kind `mcp`) widens who may administer through an agent: it is
	// dangerous, no token and no elevation does it, and the handler asks for the
	// global administrator's permission besides the route's own (ADR-0064
	// decision 4). Switching one off, and every save of an app, stay as they were.
	nativeClient := put(NativeClientSavePattern, ConfigurationNativeClients)
	rows = append(rows,
		nativeClient.outcome(ClassifyNativeClient, OutcomeWiden).dangerous().elevation(deny).tokenNever(),
		nativeClient.outcome(ClassifyNativeClient, OutcomeOther),
	)

	rows = append(rows, retention(put(RetentionPolicyPattern, RetentionManage))...)
	rows = append(rows, retention(put(RetentionProjectPolicyPattern, RetentionManage))...)
	// Deleting an override falls back to the platform maximum, which can be
	// shorter.
	rows = append(rows, retention(del(RetentionProjectPolicyPattern, RetentionManage))...)
	rows = append(rows, governanceRow(http.MethodPost, GovernanceCreatePattern)...)
	rows = append(rows, governanceRow(http.MethodPut, GovernanceRowPattern)...)
	rows = append(rows, governanceRow(http.MethodDelete, GovernanceRowPattern)...)

	// The Configuration sections. The agent governance sections are saved
	// with agents.governance.manage (R0.15) or on the legacy path.
	maintenance := section("maintenance", PlatformMaintenanceManage)
	// The agentic administration switchboard (ADR-0064 section 9): the global
	// administrator's permission, `deny` under an elevation (rule 7), no token
	// whatever the outcome (seeded_only names are never a token scope).
	agentic := section("agentic_administration", AdminAuthUsersSuperAdmin).elevation(deny).tokenNever()
	coding := section("coding_clients", AdminAuthUsersSuperAdmin).elevation(deny).tokenNever()
	rows = append(rows,
		coding.outcome(ClassifyCodingClients, OutcomeWiden).dangerous(),
		coding.outcome(ClassifyCodingClients, OutcomeNarrow),
		section("agent_lifecycle", AgentsGovernanceManage),
		section("agent_publishing", PlatformConfigManage),
		agentic.outcome(ClassifyAgenticAdministration, OutcomeWidenCritical).critical(deny),
		agentic.outcome(ClassifyAgenticAdministration, OutcomeWiden).dangerous(),
		agentic.outcome(ClassifyAgenticAdministration, OutcomeNarrow),
		section("agent_monitoring", AgentsGovernanceManage),
		section("agents", AgentsGovernanceManage),
		section("ai_disclosure", AgentsGovernanceManage),
		section("analytics", PlatformConfigManage),
		section("approval_policy", AgentsGovernanceManage),
		section("approvals", AgentsGovernanceManage),
		section("auth", IdentitySSOSettingsManage),
		// The break-glass policy (ADR-0059 R2.2a): durations, caps and the
		// approval switch. An elevation never changes its own controls.
		section("break_glass", AccessBreakglassManage).critical(deny),
		section("branding", ConfigurationBranding),
		section("browser", AgentsGovernanceManage),
		section("catalogue", AgentsGovernanceManage),
		section("circuit_breaker", LLMPolicyManage),
		section("client_telemetry", PlatformConfigManage),
		section("cloud_executor", ConfigurationNativeClients),
		// The Code package allowlist (#2969), beside worker_egress.
		section("code_packages", AgentsGovernanceManage),
		section("credential_review", AgentsGovernanceManage),
		section("dedicated_banner", PlatformConfigManage),
		section("default_secrets", PlatformConfigManage),
		section("delegation", AgentsGovernanceManage),
		section("email", PlatformEmailManage).elevation(deny),
		section("entitlement_export", EntitlementsExportManage),
		section("governance", LLMPolicyManage),
		section("guardrails", LLMGuardrailsManage),
		section("llm_proxy", PlatformConfigManage),
		maintenance.outcome(ClassifyMaintenance, OutcomeOn).dangerous().elevation(flag),
		maintenance.outcome(ClassifyMaintenance, OutcomeOther).elevation(flag),
		// The clients' image host list (ADR-0058 E3.13): a platform section
		// with no narrower permission, like client_telemetry.
		section("markdown_images", PlatformConfigManage),
		// The longest share-link lifetime (issue 3749): a platform section
		// with no narrower permission, like markdown_images.
		section("share_links", PlatformConfigManage),
		section("mcp_configuration", PlatformConfigManage),
		section("mcp_servers", MCPCatalogueManage),
		section("microsoft_apps", ConfigurationMicrosoftApps),
		section("native_client_policy", ConfigurationNativeClients),
		section("native_clients", ConfigurationNativeClients),
		section("notifications", AgentsGovernanceManage),
		section("platform_preamble", AgentsGovernanceManage),
		section("proactivity", AgentsGovernanceManage),
		section("remote_agents", AgentsGovernanceManage),
		section("resources", PlatformConfigManage),
		section("run_caps", AgentsGovernanceManage),
		// The security signal severities (ADR-0058 decision 8): every action
		// of security.signals.manage is `deny` under an elevation (rule 7);
		// platform.config.manage guards the section until E5.1 (#2403).
		section("security_signals", PlatformConfigManage).elevation(deny),
		section("service_descriptors", ConfigurationServiceDescriptors),
		section("session_policy", IdentitySSOSettingsManage),
		section("skill_publishing", PlatformConfigManage),
		section("support_assistant", PlatformConfigManage),
		section("voice_features", PlatformConfigManage),
		section("web_search", PlatformConfigManage),
		section("worker_egress", AgentsGovernanceManage),
	)
	return rows
}
