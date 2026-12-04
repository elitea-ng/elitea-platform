package securitysignal

// The derived type of ADR-0059 R1.11 (issue #2578), written by the rule
// derived.admin_membership_spread of package rules on the rule counters of
// ADR-0058 E1.14: one actor writes central memberships
// (access.admin_membership_granted) into more projects than the threshold
// within the window, or gives one account memberships in that many. ADR-0058
// decision 5 lists it in its rule table with the severity high. A derived
// signal is never coalesced (it is a summary of its members).

// TypeAdminMembershipSpread is the derived type of the rule.
const TypeAdminMembershipSpread = "derived.admin_membership_spread"

// membershipSpreadTypesV1 is registered through builtinSets (taxonomy 1.3.0).
var membershipSpreadTypesV1 = []Type{
	{
		Name:         TypeAdminMembershipSpread,
		Title:        "One actor wrote central memberships into many projects",
		Dispositions: []Disposition{observed},
		NoCoalesce:   true,
		Severity:     uniform(SeverityHigh, observed),
	},
}
