package securitysignal

// The three standing-access types of ADR-0059 decision 8 ("Signals
// (ADR-0058)", "Severity by one attribute"), story R1.6, issue #2510. They
// are derived from the security audit event admin.access.changed only
// (admin_access_signals.go), never from grant.changed, which the operator
// command also writes for the same change.
//
// Severity is keyed by the attribute rating. Its values are default, raised
// and break_glass; ADR-0059 R2.4 (#2518) adds terminal for its own type.
// platform.llm_route_changed has no raised fact, so its closed set is
// {default, break_glass}. The OCSF class of each type is ADR-0058's (#2627).
//
// None of the three coalesces (NoCoalesce): each signal is one access change
// with its own audit event and severity, and the default dedup key (type,
// project, actor, ...) would fold two different changes by one administrator,
// or a break_glass change under a medium one, into one window. ADR-0059 R2.4
// (#2518) reuses the flag where it fits; its admin_local_signin keeps its
// one-day per-person window by design.

// The type names.
const (
	TypeAdminRoleChanged       = "access.admin_role_changed"
	TypeAdminMembershipGranted = "access.admin_membership_granted"
	TypeLLMRouteChanged        = "platform.llm_route_changed"
)

// RatingAttribute is the severity attribute of the administration types.
const RatingAttribute = "rating"

// The values of rating.
const (
	// RatingDefault: none of the facts below.
	RatingDefault = "default"
	// RatingRaised: a fact the type's row names (an administrator role, a
	// locked role, ...).
	RatingRaised = "raised"
	// RatingBreakGlass: the change was made under an elevation.
	RatingBreakGlass = "break_glass"
)

// adminAccessTypesV1 is registered through builtinSets (taxonomy 1.1.0).
var adminAccessTypesV1 = []Type{
	{
		Name:         TypeAdminRoleChanged,
		Title:        "Administrative role or its permission set changed",
		Dispositions: []Disposition{observed},
		NoCoalesce:   true,
		Attribute:    &Attribute{Name: RatingAttribute, Values: []string{RatingDefault, RatingRaised, RatingBreakGlass}},
		Severity: []SeverityRow{
			{Disposition: observed, Value: RatingDefault, Severity: SeverityMedium},
			{Disposition: observed, Value: RatingRaised, Severity: SeverityHigh},
			{Disposition: observed, Value: RatingBreakGlass, Severity: SeverityCritical},
		},
	},
	{
		Name:         TypeAdminMembershipGranted,
		Title:        "Project membership written through a central permission by an actor who is not a member",
		Dispositions: []Disposition{observed},
		NoCoalesce:   true,
		Attribute:    &Attribute{Name: RatingAttribute, Values: []string{RatingDefault, RatingRaised, RatingBreakGlass}},
		Severity: []SeverityRow{
			{Disposition: observed, Value: RatingDefault, Severity: SeverityMedium},
			{Disposition: observed, Value: RatingRaised, Severity: SeverityHigh},
			{Disposition: observed, Value: RatingBreakGlass, Severity: SeverityCritical},
		},
	},
	{
		Name:         TypeLLMRouteChanged,
		Title:        "Endpoint, credential or keyless identity of a global provider changed",
		Dispositions: []Disposition{observed},
		NoCoalesce:   true,
		Attribute:    &Attribute{Name: RatingAttribute, Values: []string{RatingDefault, RatingBreakGlass}},
		Severity: []SeverityRow{
			{Disposition: observed, Value: RatingDefault, Severity: SeverityHigh},
			{Disposition: observed, Value: RatingBreakGlass, Severity: SeverityCritical},
		},
	},
}
