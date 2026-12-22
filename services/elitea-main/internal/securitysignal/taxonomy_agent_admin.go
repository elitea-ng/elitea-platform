package securitysignal

// The five types of agentic administration (ADR-0064 section 5, "Security
// signals", story F.4, issue 3807), added to ADR-0058 decisions 1 and 2 by
// its Amendment 2: taxonomy 1.22.0. This file only registers them; every
// raise is a later story (the client authorization, the refusals and the
// critical apply of the admin MCP endpoint), so a producer needs no change
// to the registry.
//
// The dispositions are the registry's: ADR-0064 says "allowed" for a step the
// platform let through, which the registry writes observed (the word every
// administration type of ADR-0059 uses), and "blocked" for a refusal.
//
//   - access.agent_admin_client_authorized: a person authorized a new admin
//     MCP client. The severity follows the attribute scope_class: read is
//     medium, write or personal data is high. Never coalesced: each
//     authorization is its own fact with its own severity.
//   - access.agent_admin_refused: one admin MCP call refused. The attribute
//     is the reason (an open set of the producer's reasons); the default is
//     info. Coalesced like any refusal: a burst is the derived rule's.
//   - access.agent_admin_critical_applied: a critical plan applied from a
//     client after a fresh sign-in. high, never coalesced, and a FLOOR type
//     (IsFloorType): its severity cannot go below the default, every platform
//     sink receives it and the default notification route cannot drop it.
//   - access.agent_admin_confirmation_declined: a person declined or
//     cancelled a confirmation. info, coalesced.
//   - derived.agent_admin_refusal_burst: the rule of package rules over
//     access.agent_admin_refused, per person and client: 10 within 5 minutes
//     by default, tunable on the rules page. medium; a derived signal is
//     never coalesced.
//
// A producer names the MCP client of a refusal as the signal's target
// {type "mcp_client", id <client id>}, which the rule groups by with the
// person (rules.ByTarget).

// The type names.
const (
	TypeAgentAdminClientAuthorized     = "access.agent_admin_client_authorized"
	TypeAgentAdminRefused              = "access.agent_admin_refused"
	TypeAgentAdminCriticalApplied      = "access.agent_admin_critical_applied"
	TypeAgentAdminConfirmationDeclined = "access.agent_admin_confirmation_declined"
	TypeAgentAdminRefusalBurst         = "derived.agent_admin_refusal_burst"
	// TargetTypeMCPClient is the target type of an admin MCP client.
	TargetTypeMCPClient = "mcp_client"
)

// access.agent_admin_client_authorized names each scope the client was
// authorized for as a LabelScope label (runtime_safety_signals.go): the OCSF
// privileges of Authorize Session.

// ScopeClassAttribute is the severity attribute of
// access.agent_admin_client_authorized; ReasonAttribute that of
// access.agent_admin_refused.
const (
	ScopeClassAttribute = "scope_class"
	ReasonAttribute     = "reason"
)

// The values of scope_class: the widest class among the scopes the client
// was authorized for.
const (
	ScopeClassRead         = "read"
	ScopeClassWrite        = "write"
	ScopeClassPersonalData = "personal_data"
)

// agentAdminTypesV1 is registered through builtinSets (taxonomy 1.22.0).
var agentAdminTypesV1 = []Type{
	{
		Name:         TypeAgentAdminClientAuthorized,
		Title:        "A person authorized a new administration MCP client",
		Dispositions: []Disposition{observed},
		NoCoalesce:   true,
		Attribute: &Attribute{Name: ScopeClassAttribute,
			Values: []string{ScopeClassRead, ScopeClassWrite, ScopeClassPersonalData}},
		Severity: []SeverityRow{
			{Disposition: observed, Value: ScopeClassRead, Severity: SeverityMedium},
			{Disposition: observed, Value: ScopeClassWrite, Severity: SeverityHigh},
			{Disposition: observed, Value: ScopeClassPersonalData, Severity: SeverityHigh},
		},
	},
	{
		Name:         TypeAgentAdminRefused,
		Title:        "An administration MCP call was refused",
		Dispositions: []Disposition{blocked},
		Attribute:    &Attribute{Name: ReasonAttribute},
		Severity:     uniform(SeverityInfo, blocked),
	},
	{
		Name:         TypeAgentAdminCriticalApplied,
		Title:        "A critical administration plan was applied from a client",
		Dispositions: []Disposition{observed},
		NoCoalesce:   true,
		Severity:     uniform(SeverityHigh, observed),
	},
	{
		Name:         TypeAgentAdminConfirmationDeclined,
		Title:        "A person declined or cancelled an administration confirmation",
		Dispositions: []Disposition{blocked},
		Severity:     uniform(SeverityInfo, blocked),
	},
	{
		Name:         TypeAgentAdminRefusalBurst,
		Title:        "Many refused administration MCP calls from one person and client",
		Dispositions: []Disposition{observed},
		NoCoalesce:   true,
		Severity:     uniform(SeverityMedium, observed),
	},
}
