package guidswitch

import (
	"fmt"
	"sort"
	"strings"
)

// The identity kinds of epic #4672 (ADR-0068: every object has a GUID), story
// #4674. They are global: a person, a role or a token has no project.
const (
	KindUser        = "user"
	KindRole        = "role"
	KindProjectRole = "project_role"
	KindScope       = "scope"
	KindGroup       = "group"
	KindToken       = "token"
	// The other objects of the same story.
	KindSCIMClient          = "scim_client"
	KindSCIMGroupBinding    = "scim_group_binding"
	KindAttestation         = "attestation"
	KindIdentityProvider    = "identity_provider"
	KindNativeAuthorization = "native_authorization"
	KindLegalHold           = "legal_hold"
	KindRoleGrant           = "role_grant"
)

// The releases, the governance objects and the Marketplace, story #4682. A
// delegation grant is in its project schema; every other kind is global.
const (
	KindRelease           = "release"
	KindVersionRevision   = "version_revision"
	KindReleaseGate       = "release_gate"
	KindChangeRequest     = "change_request"
	KindChangeApproval    = "change_request_approval"
	KindAgentProposal     = "agent_proposal"
	KindWorkforceProposal = "workforce_proposal"
	KindAutomaticAction   = "automatic_action"
	KindMonitoringConsent = "monitoring_consent"
	KindListing           = "listing"
	KindListingFeedback   = "listing_feedback"
	KindAgentHeartbeat    = "agent_heartbeat"
	KindDelegationGrant   = "delegation_grant"
)

// The kinds of story #4683: storage, MCP servers, notifications, signals.
const (
	KindConnectorRequest  = "connector_request"
	KindModerationState   = "moderation_state"
	KindNotification      = "notification"
	KindProjectQuota      = "project_quota"
	KindSchedule          = "schedule"
	KindStatistic         = "statistic"
	KindMCPPrebuiltServer = "mcp_prebuilt_server"
	KindMCPServer         = "mcp_server"
	KindMCPTool           = "mcp_tool"
	KindSuspension        = "suspension"
	KindRetentionPolicy   = "retention_policy"
	KindSignalDigest      = "security_signal_digest"
	KindSignalRoute       = "security_signal_route"
	KindSignalResponse    = "security_signal_response"
	KindSignalReview      = "security_signal_review"
	KindSignalWindow      = "security_signal_window"
	KindBucket            = "bucket"
	KindStoredObject      = "stored_object"
)

// notificationsTable holds the rows of the bell.
const notificationsTable = "centry.notifications"

// KindSpec says what the engine needs to know about one kind of object. The
// table kindTable is the only place that lists kinds: the plan, the map, the
// conversion, the check and the stable GUIDs all read it.
type KindSpec struct {
	Name string
	// Global: the number of an object is unique without a project (a project, a
	// user, a role). Its rows are in the map with a project number that is the
	// object's own number for a project (SelfScoped) and 0 for every other
	// global kind. A kind that is not global has numbers that are unique only in
	// one project, and the map keeps that project.
	Global bool
	// SelfScoped: the project number in the map is the number of the object
	// itself (only a project).
	SelfScoped bool
	// Table is the primary table. For a shared table it is "schema.table"; for a
	// table of the project schemas it is the table name.
	Table  string
	Shared bool
	// ProjectColumn is the column of a shared table that holds the project of the
	// row, for a kind that is not global (an agent team).
	ProjectColumn string
	// InMap: the rows go to the map (elitea_switch.guid_map), and so to the CSV
	// file and to elitea_audit.guid_number_map. A kind that is not in the map
	// has no old number to keep: nothing outside the database quoted it.
	InMap bool
	// Parent is the kind whose primary key the table shares (the payload tables
	// of a message item have the id of the item). The rows of such a table are not
	// in the map. Their id is found through the map rows of the parent, which is
	// the same as a join on the parent: the column that holds it is converted as
	// an id of the parent kind.
	Parent string
	// KeepSeq: the old number stays in the internal column seq of the primary
	// table, for order and for the lookup of old links. The engine fills seq from
	// the old id before the id changes, and makes it an identity that goes on
	// after the largest number.
	KeepSeq bool
	// Stable: the GUID of the object must not change between two attempts of the
	// upgrade (stable.go).
	Stable bool
	// Optional: the table may be missing from the database (the map step then
	// skips the kind).
	Optional bool
	// GUIDColumn is the column of the primary table that holds the GUID of the
	// object before the switch. It is "uuid" unless the table has another use of
	// that name (a personal access token keeps a text column uuid for its signed
	// form and has the GUID in guid).
	GUIDColumn string
	// Waiting names the story that still has to do the kind. A waiting kind is not
	// mapped and not accepted by a line that moves.
	Waiting string
}

// guidColumnOf is the column that holds the GUID of an object of the kind.
func guidColumnOf(kind string) string {
	if k, ok := lookupKind(kind); ok && k.GUIDColumn != "" {
		return k.GUIDColumn
	}
	return "uuid"
}

// kindTable lists the kinds in the order of the map step. The first nine are
// the kinds of the first switch; they behave as before.
var kindTable = []KindSpec{
	{Name: KindProject, Global: true, SelfScoped: true, Table: sharedProjectTable, Shared: true, InMap: true, Stable: true},
	{Name: KindTeam, Table: sharedTeamTable, Shared: true, ProjectColumn: "project_id", InMap: true, Stable: true, Optional: true},
	{Name: KindChat, Table: "chat_conversations", InMap: true},
	{Name: KindAgent, Table: "applications", InMap: true},
	{Name: KindAgentVersion, Table: "application_versions", InMap: true},
	{Name: KindToolkit, Table: "elitea_tools", InMap: true},
	{Name: KindSkill, Table: "skills", InMap: true},
	{Name: KindSkillVersion, Table: "skill_versions", InMap: true},
	// A configuration is a kind so that a pin of it can be rewritten to its uuid
	// (decision 6). Its own id stays a number; no line of the list moves it.
	{Name: KindConfiguration, Table: "configuration", InMap: true},

	// The identity kinds are global: a user has no project. Story #4674. The tables
	// of users and roles have no created_at, so "the first user" is read from seq.
	{Name: KindUser, Global: true, Table: "public.auth_core__user", Shared: true, InMap: true, KeepSeq: true, Stable: true, Optional: true},
	{Name: KindRole, Global: true, Table: "public.auth_core__role", Shared: true, InMap: true, KeepSeq: true, Optional: true},
	{Name: KindProjectRole, Global: true, Table: "public.auth_core__project_role", Shared: true, InMap: true, Optional: true},
	{Name: KindScope, Global: true, Table: "public.auth_core__scope", Shared: true, InMap: true, Optional: true},
	// The groups of projects (centry.project_group) are the live ones; the group
	// tables of the old authorization schema are dead and have no line in the list.
	{Name: KindGroup, Global: true, Table: "centry.project_group", Shared: true, InMap: true, Optional: true},
	// An old personal token is found by its number, which stays in lookup_no (the
	// number in elitea_pat_<digits>_<secret>) and in seq. Its GUID is in the column
	// guid: the text column uuid belongs to the signed form of a token.
	{Name: KindToken, Global: true, Table: "public.auth_core__token", Shared: true, InMap: true, KeepSeq: true, GUIDColumn: "guid", Optional: true},
	{Name: KindSCIMClient, Global: true, Table: "elitea_auth.scim_clients", Shared: true, InMap: true, Optional: true},
	{Name: KindSCIMGroupBinding, Global: true, Table: "elitea_auth.scim_group_bindings", Shared: true, InMap: true, Optional: true},
	{Name: KindAttestation, Global: true, Table: "elitea_lifecycle.attestations", Shared: true, InMap: true, Optional: true},
	{Name: KindIdentityProvider, Global: true, Table: "elitea_auth.identity_providers", Shared: true, InMap: true, Optional: true},
	{Name: KindNativeAuthorization, Global: true, Table: "elitea_auth.native_authorizations", Shared: true, InMap: true, Optional: true},
	{Name: KindLegalHold, Global: true, Table: "elitea_runtime.legal_holds", Shared: true, InMap: true, Optional: true},
	{Name: KindRoleGrant, Global: true, Table: "elitea_auth.admin_role_grants", Shared: true, InMap: true, KeepSeq: true, Optional: true},

	// Story #4682. The code reads these tables in the order of their numbers (the
	// latest release, the current gate, the newest listing), so the numbers stay
	// in seq.
	{Name: KindRelease, Global: true, Table: releasesTable, Shared: true, InMap: true, KeepSeq: true, Optional: true},
	{Name: KindVersionRevision, Global: true, Table: "elitea_lifecycle.version_revisions", Shared: true, InMap: true, KeepSeq: true, Optional: true},
	{Name: KindReleaseGate, Global: true, Table: "elitea_lifecycle.release_gates", Shared: true, InMap: true, KeepSeq: true, Optional: true},
	{Name: KindChangeRequest, Global: true, Table: "elitea_lifecycle.change_requests", Shared: true, InMap: true, KeepSeq: true, Optional: true},
	{Name: KindChangeApproval, Global: true, Table: "elitea_lifecycle.change_request_approvals", Shared: true, InMap: true, KeepSeq: true, Optional: true},
	{Name: KindAgentProposal, Global: true, Table: "elitea_lifecycle.agent_proposals", Shared: true, InMap: true, KeepSeq: true, Optional: true},
	{Name: KindWorkforceProposal, Global: true, Table: "elitea_lifecycle.agent_workforce_proposals", Shared: true, InMap: true, KeepSeq: true, Optional: true},
	{Name: KindAutomaticAction, Global: true, Table: "elitea_lifecycle.agent_automatic_actions", Shared: true, InMap: true, KeepSeq: true, Optional: true},
	{Name: KindMonitoringConsent, Global: true, Table: "elitea_lifecycle.monitoring_consents", Shared: true, InMap: true, KeepSeq: true, Optional: true},
	{Name: KindListing, Global: true, Table: listingsTable, Shared: true, InMap: true, KeepSeq: true, Optional: true},
	{Name: KindListingFeedback, Global: true, Table: "elitea_marketplace.listing_feedback", Shared: true, InMap: true, KeepSeq: true, Optional: true},
	{Name: KindAgentHeartbeat, Global: true, Table: "elitea_runtime.agent_heartbeats", Shared: true, InMap: true, KeepSeq: true, Optional: true},
	{Name: KindDelegationGrant, Table: "delegation_grants", InMap: true, KeepSeq: true, Optional: true},

	// Story #4683. The numbers stay in seq where the code reads an order: the newest
	// review of a signal, the oldest active suspension, the bell. A security signal
	// and a run step are rows of a sealed journal: they keep their row number, and
	// outside a signal is its event_id and a step is its step_id.
	{Name: KindConnectorRequest, Global: true, Table: "centry.connector_requests", Shared: true, InMap: true, KeepSeq: true, Optional: true},
	{Name: KindModerationState, Global: true, Table: "centry.moderation_state", Shared: true, InMap: true, Optional: true},
	{Name: KindNotification, Global: true, Table: notificationsTable, Shared: true, InMap: true, KeepSeq: true, Optional: true},
	{Name: KindProjectQuota, Global: true, Table: "centry.project_quota", Shared: true, InMap: true, Optional: true},
	{Name: KindSchedule, Global: true, Table: "centry.schedule", Shared: true, InMap: true, Optional: true},
	{Name: KindStatistic, Global: true, Table: "centry.statistic", Shared: true, InMap: true, Optional: true},
	{Name: KindMCPPrebuiltServer, Global: true, Table: "elitea_mcp.prebuilt_servers", Shared: true, InMap: true, Optional: true},
	{Name: KindMCPServer, Global: true, Table: "elitea_mcp.registered_servers", Shared: true, InMap: true, KeepSeq: true, Optional: true},
	{Name: KindMCPTool, Global: true, Table: "elitea_mcp.registered_tools", Shared: true, InMap: true, KeepSeq: true, Optional: true},
	{Name: KindSuspension, Global: true, Table: "elitea_runtime.execution_suspensions", Shared: true, InMap: true, KeepSeq: true, Optional: true},
	{Name: KindRetentionPolicy, Global: true, Table: "elitea_runtime.retention_policy", Shared: true, InMap: true, Optional: true},
	{Name: KindSignalDigest, Global: true, Table: "elitea_runtime.security_signal_notification_digests", Shared: true, InMap: true, Optional: true},
	{Name: KindSignalRoute, Global: true, Table: "elitea_runtime.security_signal_notification_routes", Shared: true, InMap: true, Optional: true},
	{Name: KindSignalResponse, Global: true, Table: "elitea_runtime.security_signal_responses", Shared: true, InMap: true, KeepSeq: true, Optional: true},
	{Name: KindSignalReview, Global: true, Table: "elitea_runtime.security_signal_reviews", Shared: true, InMap: true, KeepSeq: true, Optional: true},
	{Name: KindSignalWindow, Global: true, Table: "elitea_runtime.security_signal_windows", Shared: true, InMap: true, Optional: true},
	{Name: KindBucket, Global: true, Table: "elitea_storage.buckets", Shared: true, InMap: true, KeepSeq: true, Optional: true},
	{Name: KindStoredObject, Global: true, Table: "elitea_storage.objects", Shared: true, InMap: true, Optional: true},
}

// lookupKind finds a kind by its name.
func lookupKind(name string) (KindSpec, bool) {
	for _, k := range kindTable {
		if k.Name == name {
			return k, true
		}
	}
	return KindSpec{}, false
}

// activeKinds are the kinds that the engine maps and converts: those that wait
// for no story.
func activeKinds() []KindSpec {
	var out []KindSpec
	for _, k := range kindTable {
		if k.Waiting == "" {
			out = append(out, k)
		}
	}
	return out
}

// kindNamed gives the kind of a name or a clear error.
func kindNamed(name string) (KindSpec, error) {
	k, ok := lookupKind(name)
	if !ok {
		return KindSpec{}, fmt.Errorf("the object is %q: several kinds or none, and Rules.Kind has no rule", name)
	}
	if k.Parent != "" {
		// The ids of a payload table are found in the map rows of its parent.
		return kindNamed(k.Parent)
	}
	if k.Waiting != "" {
		return KindSpec{}, fmt.Errorf("the object %q waits for %s: the engine does not convert it yet", name, k.Waiting)
	}
	return k, nil
}

// mapProjectOf is the project number that the map holds for the object with this
// number: its own number for a project, 0 for another global kind, else the
// project that the caller gives.
func mapProjectOf(k KindSpec, scope, number int64) int64 {
	switch {
	case k.SelfScoped:
		return number
	case k.Global:
		return 0
	}
	return scope
}

// isGlobalKind says that the column holds ids of one global kind.
func (c *Column) isGlobalKind() bool {
	if c.Kind == "" {
		return false
	}
	k, ok := lookupKind(c.Kind)
	return ok && k.Global
}

// isSelfScopedObject says that the object named in the list is a project.
func isSelfScopedObject(object string) bool {
	k, ok := lookupKind(object)
	return ok && k.SelfScoped
}

// isSelfScopedKind says that the column holds ids of a project.
func (c *Column) isSelfScopedKind() bool {
	k, ok := lookupKind(c.Kind)
	return c.Kind != "" && ok && k.SelfScoped
}

// otherGlobalKindsSQL lists the active global kinds that are not projects, as SQL
// strings, for the rule of a column that holds several kinds. It is empty while
// no such kind is active.
func otherGlobalKindsSQL() string {
	var names []string
	for _, k := range activeKinds() {
		if k.Global && !k.SelfScoped {
			names = append(names, "'"+strings.ReplaceAll(k.Name, "'", "''")+"'")
		}
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// ownKindOf gives the kind whose primary table this line is, or "". A payload
// table (it has a Parent) is not the table of a kind of its own.
func ownKindOf(e Entry) string {
	for _, k := range activeKinds() {
		if k.Parent != "" || k.Shared != (e.Scope == ScopeShared) {
			continue
		}
		if k.Table == e.Table {
			return k.Name
		}
	}
	return ""
}
