package securitysignal

// Detection-weakening changes and floor types (ADR-0058 decisions 2 and 8,
// story E0.15a, issue 2561).
//
// A detection-weakening change is a change after which the platform detects,
// records, exports or notifies less than before. Each one raises
// platform.control_disabled with its change kind as the label `change`, in
// the transaction of the change and next to its config.changed security
// audit event: the writer marks the event (securityaudit.MarkControlDisabled)
// and the audit observer raises the signal (control_disabled_signals.go).
//
// The catalog below is every change kind of the decision 8 table. A kind
// whose surface exists is raised where that surface writes; a kind whose
// surface a later story builds names that story in WiredBy, and
// scripts/ci/check-weakening-kinds.mjs fails when a kind has neither a raise
// site nor a WiredBy, so no kind is left unwired without saying so.
//
// Floor types are a property of the type in code (IsFloorType), never of
// configuration: their severity cannot go below the registry default
// (signalconfig.ValidatePlatformOverrides and ingest), a disabled category
// never drops them (ingest), every platform sink filter admits them
// (auditexport.Filter.Admits), and the default notification route cannot be
// deleted or narrowed below them (ValidateFloorRoute).

import (
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"
	"sync"
)

// The change kinds of platform.control_disabled (ADR-0058 decision 8 table).
const (
	// ChangeGuardrailRowDisabled: an enabled guardrail row was disabled,
	// deleted, or changed into another kind of governance entry.
	ChangeGuardrailRowDisabled = "guardrail_row_disabled"
	// ChangeFailModeOpen: the effective fail mode of a guardrail row went
	// from closed to open.
	ChangeFailModeOpen = "fail_mode_open"
	// ChangeStoreDisabled: the signal store was switched off.
	ChangeStoreDisabled = "store_disabled"
	// ChangeCategoryDisabled: a signal category was switched off.
	ChangeCategoryDisabled = "category_disabled"
	// ChangeSeverityLowered: the effective severity of a type's row went
	// down (a platform override, or a project override lowered or removed).
	ChangeSeverityLowered = "severity_lowered"
	// ChangeRuleDisabled, ChangeRuleThresholdRaised and
	// ChangeRuleConfidenceRaised: a rule was disabled, or it now needs more
	// or surer signals.
	ChangeRuleDisabled         = "rule_disabled"
	ChangeRuleThresholdRaised  = "rule_threshold_raised"
	ChangeRuleConfidenceRaised = "rule_confidence_raised"
	// ChangeRouteRemoved and ChangeRouteNarrowed: a notification route was
	// deleted, emptied or narrowed.
	ChangeRouteRemoved  = "route_removed"
	ChangeRouteNarrowed = "route_narrowed"
	// ChangeSinkDisabled, ChangeSinkFilterNarrowed and ChangeSinkSignalsOff:
	// a sink was disabled, its filter narrowed, or its signal switch turned
	// off.
	ChangeSinkDisabled       = "sink_disabled"
	ChangeSinkFilterNarrowed = "sink_filter_narrowed"
	ChangeSinkSignalsOff     = "sink_signals_off"
	// ChangeRetentionShortened: the maximum of the security_signal class, or
	// of gateway_request_log (the reconcile window reads it), was shortened.
	ChangeRetentionShortened = "retention_shortened"
	// ChangeReconcileWindowShortened: the gateway signal stream's max_age is
	// shorter than DefaultGatewaySignalMaxAge (reconcile_window.go).
	ChangeReconcileWindowShortened = "reconcile_window_shortened"
	// ChangeCoalescingWidened: the coalescing window grew.
	ChangeCoalescingWidened = "coalescing_widened"
	// ChangeHMACKeyRotated: the deployment HMAC key changed.
	ChangeHMACKeyRotated = "hmac_key_rotated"
	// ChangeHelmValueChanged: a chart value of ADR-0058 changed between two
	// boots.
	ChangeHelmValueChanged = "helm_value_changed"
	// ChangeBreakGlassApprovalOff: break-glass approval switched off
	// (ADR-0059 R2.4); the one critical kind.
	ChangeBreakGlassApprovalOff = "break_glass_approval_off"
	// ChangeChainReanchored: an operator re-anchored an export chain after
	// a break (ADR-0058 section 6, E4.15a): the export stops marking the
	// events after the acknowledged position, which accepts a break in the
	// tamper evidence.
	ChangeChainReanchored = "chain_reanchored"
	// ChangeMarkdownImagesWidened: the clients' image host list was switched
	// to open, or a host was added to it in allowlist mode (ADR-0058 E3.13,
	// issue 2658). The list is the control the ADR names against an image
	// address carrying data out of an answer (section 3), and the story adds
	// its weakening to this class.
	ChangeMarkdownImagesWidened = "markdown_images_widened"
	// ChangeProjectSinksDisabled: the platform setting that allows project
	// export sinks was switched off (ADR-0058 section 6, E4.13a): every
	// project sink stops receiving until it is switched on again.
	ChangeProjectSinksDisabled = "project_sinks_disabled"
	// ChangeAgenticAdminWidened: an access-widening change of ADR-0064
	// (ADR-0058 Amendment 2, decision 8): an agentic administration setting
	// turned on, a client added to allowed_clients, or a rate limit raised;
	// at high when writes_enabled or critical_in_client is turned on. With
	// it platform.control_disabled covers detection-weakening or
	// access-widening changes.
	ChangeAgenticAdminWidened = "agentic_admin_widened"
	// ChangeDelegationSecondApproverOff: the platform setting that requires a
	// second approver for a delegation grant outside the governed profile was
	// turned off (ADR-0039 Amendment 2, A2.9; issue 4134).
	ChangeDelegationSecondApproverOff = "delegation_second_approver_off"
	// ChangeSecretHostsRequirementOff: the platform setting that makes a
	// project secret need a list of allowed hosts was turned off (issue 4105).
	ChangeSecretHostsRequirementOff = "secret_hosts_requirement_off"
	// ChangeCredentialGovernanceWeakened: the credential governance mode was
	// lowered (Enforce to Audit only or Off, Audit only to Off), by a console
	// change or by a boot change (ADR-0039 Amendment 2, A2.6; issue 4133).
	ChangeCredentialGovernanceWeakened = "credential_governance_weakened"
)

// WeakeningKind is one entry of the catalog.
type WeakeningKind struct {
	// Kind is the change kind (the label `change`).
	Kind string
	// Owner is the story that owns the kind's surface.
	Owner string
	// WiredBy names the story that will raise the kind, while its surface
	// does not exist yet; "" once a raise site exists (the CI guard checks
	// which).
	WiredBy string
	// Administration marks a kind of ADR-0059 R2.4, registered through
	// RegisterAdministrationKind.
	Administration bool
}

// weakeningCatalog is the decision 8 table, then the kinds a story of the
// ADR adds to the class.
var weakeningCatalog = []WeakeningKind{
	{Kind: ChangeGuardrailRowDisabled, Owner: "E0.10c (#2636)"},
	{Kind: ChangeFailModeOpen, Owner: "E0.10c (#2636)"},
	// The store switch is a chart value: the start-up digest
	// (boot_digest.go) raises it when the switch goes off between boots.
	{Kind: ChangeStoreDisabled, Owner: "E0.15b (#2641)"},
	{Kind: ChangeCategoryDisabled, Owner: "E0.15a (#2561)"},
	{Kind: ChangeSeverityLowered, Owner: "E0.15a (#2561)"},
	{Kind: ChangeRuleDisabled, Owner: "E5.13a (#2415)"},
	{Kind: ChangeRuleThresholdRaised, Owner: "E5.13a (#2415)"},
	{Kind: ChangeRuleConfidenceRaised, Owner: "E5.13a (#2415)"},
	// Raised by the routes API's writes (notify.RouteManager,
	// notify.RouteWeakening).
	{Kind: ChangeRouteRemoved, Owner: "E5.6d (#2673)"},
	{Kind: ChangeRouteNarrowed, Owner: "E5.6d (#2673)"},
	// Raised by auditexport.RaiseSinkChange (the change table of
	// sinkchange.go), which E4.3a's create, update and delete call.
	{Kind: ChangeSinkDisabled, Owner: "E4.1b (#2660)"},
	{Kind: ChangeSinkFilterNarrowed, Owner: "E4.1b (#2660)"},
	{Kind: ChangeSinkSignalsOff, Owner: "E4.3a (#2390)"},
	{Kind: ChangeRetentionShortened, Owner: "E0.15a (#2561)"},
	{Kind: ChangeReconcileWindowShortened, Owner: "E1.9b (#2649)"},
	{Kind: ChangeCoalescingWidened, Owner: "E0.15a (#2561)"},
	{Kind: ChangeHMACKeyRotated, Owner: "E0.15b (#2641)"},
	{Kind: ChangeHelmValueChanged, Owner: "E0.15b (#2641)"},
	{Kind: ChangeBreakGlassApprovalOff, Owner: "ADR-0059 R2.4 (#2518)", Administration: true},
	// Raised by the re-anchor (auditexport.ReanchorService).
	{Kind: ChangeChainReanchored, Owner: "E4.15a (#2571)"},
	// Not a row of the decision 8 table: story E3.13 adds it (see the
	// constant).
	{Kind: ChangeMarkdownImagesWidened, Owner: "E3.13 (#2658)"},
	// Raised by a save of the security_signals section
	// (signalconfig.ProjectSinkSettingChanges).
	{Kind: ChangeProjectSinksDisabled, Owner: "E4.13a (#2400)"},
	// Raised by the save of the agentic administration section
	// (signalconfig.RecordAgenticAdministrationConfigChangeTx, ADR-0064 F.5,
	// #3809), and by the registration of an `mcp`-kind native client (#3814)
	// through signalconfig.MarkAgenticAdminWidened.
	{Kind: ChangeAgenticAdminWidened, Owner: "ADR-0064 F.4 (#3807)"},
	// Raised by a save of the delegation section that turns the second
	// approver setting off (signalconfig.RecordDelegationSecondApproverChangeTx).
	{Kind: ChangeDelegationSecondApproverOff, Owner: "ADR-0039 A2.9 (#4134)"},
	// Raised when the secret hosts requirement is turned off
	// (signalconfig.RecordSecretHostsRequirementChangeTx).
	{Kind: ChangeSecretHostsRequirementOff, Owner: "secret destination binding (#4105)"},
	// Raised by a lowering of the credential governance mode
	// (repos.CredentialGovernanceChanges).
	{Kind: ChangeCredentialGovernanceWeakened, Owner: "ADR-0039 A2.6 (#4133)"},
}

var weakeningMu sync.RWMutex

// WeakeningKinds is the catalog, in table order, with every administration
// kind registered so far.
func WeakeningKinds() []WeakeningKind {
	weakeningMu.RLock()
	defer weakeningMu.RUnlock()
	return slices.Clone(weakeningCatalog)
}

// IsWeakeningKind reports whether kind is in the catalog.
func IsWeakeningKind(kind string) bool {
	weakeningMu.RLock()
	defer weakeningMu.RUnlock()
	return slices.ContainsFunc(weakeningCatalog, func(k WeakeningKind) bool { return k.Kind == kind })
}

// ErrWeakeningKind refuses a registration.
var ErrWeakeningKind = errors.New("detection-weakening kind refused")

// RegisterAdministrationKind adds a change kind of ADR-0059 R2.4 (an
// administration control switched off) to the catalog, at package
// initialisation of the story that raises it. A kind already in the catalog
// or one that is not a valid label value is refused.
func RegisterAdministrationKind(kind, owner string) error {
	if !attributeNamePattern.MatchString(kind) || owner == "" {
		return fmt.Errorf("%w: %q needs a lower-case name and an owner", ErrWeakeningKind, kind)
	}
	weakeningMu.Lock()
	defer weakeningMu.Unlock()
	if slices.ContainsFunc(weakeningCatalog, func(k WeakeningKind) bool { return k.Kind == kind }) {
		return fmt.Errorf("%w: %q is already in the catalog", ErrWeakeningKind, kind)
	}
	weakeningCatalog = append(weakeningCatalog, WeakeningKind{Kind: kind, Owner: owner, Administration: true})
	return nil
}

// IsFloor reports whether name is a registered floor type of the built-in
// registry (ADR-0058 decision 2). The rule itself is IsFloorType.
func IsFloor(name string) bool {
	if _, ok := Builtin().Lookup(name); !ok {
		return false
	}
	return IsFloorType(name)
}

// FloorTypes are the registered floor types of reg, in registry order.
func FloorTypes(reg *Registry) []string {
	var out []string
	for _, t := range reg.Types() {
		if IsFloorType(t.Name) {
			out = append(out, t.Name)
		}
	}
	return out
}

// Route is what ValidateFloorRoute needs of a notification route (the
// routes API of E5.6d, notify.RouteManager, calls it on every write).
type Route struct {
	// Default marks the default route.
	Default bool
	// AllFloorTypes: the route sends every floor-type signal whatever its
	// severity, confidence and category thresholds say.
	AllFloorTypes bool
	// RecipientPermission is the permission whose holders receive the
	// route (security.signals.view for the default route); Recipients are
	// named users. A route with neither has nobody to reach.
	RecipientPermission string
	Recipients          []objectids.UserID
	// Projects narrows the route to these projects; empty is every
	// project and the platform partition, where floor types are written.
	Projects []objectids.ProjectID
	// Categories narrows the route to these signal categories; empty is
	// every category (floor types are of several).
	Categories []string
}

// RouteChange is one write of the route store: Before nil is a create,
// After nil a delete.
type RouteChange struct {
	Before, After *Route
}

// ErrFloorRoute refuses a route change that would stop floor types from
// reaching the default route's recipients.
var ErrFloorRoute = errors.New("the default route for floor-type signals cannot be removed or narrowed")

// ValidateFloorRoute refuses deleting the default route and narrowing it
// below the floor types: dropping AllFloorTypes, leaving it with no
// recipients, limiting it to projects (floor types are written to the
// platform partition) or to categories (floor types are of several), or
// making it a non-default route. Any other change,
// and every change to another route, is accepted. It is a pure function.
func ValidateFloorRoute(change RouteChange) error {
	before := change.Before
	if before == nil || !before.Default {
		return nil
	}
	after := change.After
	switch {
	case after == nil:
		return fmt.Errorf("%w: it cannot be deleted", ErrFloorRoute)
	case !after.Default:
		return fmt.Errorf("%w: it must stay the default route", ErrFloorRoute)
	case !after.AllFloorTypes:
		return fmt.Errorf("%w: it must send every floor-type signal", ErrFloorRoute)
	case after.RecipientPermission == "" && len(after.Recipients) == 0:
		return fmt.Errorf("%w: it must keep its recipients", ErrFloorRoute)
	case before.RecipientPermission != "" && after.RecipientPermission != before.RecipientPermission:
		return fmt.Errorf("%w: its recipients by permission cannot change", ErrFloorRoute)
	case len(after.Projects) > 0:
		return fmt.Errorf("%w: it cannot be limited to projects", ErrFloorRoute)
	case len(after.Categories) > 0:
		return fmt.Errorf("%w: it cannot be limited to categories", ErrFloorRoute)
	}
	return nil
}
