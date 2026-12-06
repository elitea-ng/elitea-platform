package securitysignal

// The derived types of the identity and access rules of ADR-0058 decision 5
// (story E2.8, issue #2367), written by package rules on the rule counters
// of E1.14a (#2355); taxonomy 1.10.0. A derived signal is never coalesced
// (it is a summary of its members).

// The raw types the rules count beside the access refusals of
// access_refusal_signals.go.
const (
	TypeAuthnFailed    = "access.authn_failed"
	TypeAuthnThrottled = "access.authn_throttled"
)

// TypeAuthnBurst: 10 access.authn_failed for one account in 5 minutes, or
// access.authn_throttled for one client key (at either level) in 3
// consecutive minutes.
const TypeAuthnBurst = "derived.authn_burst"

// TypeAuthnSpray: access.authn_failed for more distinct accounts in 10
// minutes than a multiple of the deployment's 7 day baseline, with a floor.
const TypeAuthnSpray = "derived.authn_spray"

// TypeAuthzProbe: one principal in 10 minutes reaches 3 distinct foreign
// entities (access.cross_tenant), is refused on 20 distinct routes
// (access.authz_denied), or has 3 role changes refused
// (access.escalation_refused).
const TypeAuthzProbe = "derived.authz_probe"

// identityRuleTypesV1 is registered through builtinSets (taxonomy 1.10.0).
var identityRuleTypesV1 = []Type{
	{
		Name:         TypeAuthnBurst,
		Title:        "Repeated failed sign-ins for one account, or a client throttled minute after minute",
		Dispositions: []Disposition{observed},
		NoCoalesce:   true,
		Severity:     uniform(SeverityHigh, observed),
	},
	{
		Name:         TypeAuthnSpray,
		Title:        "Failed sign-ins for unusually many distinct accounts",
		Dispositions: []Disposition{observed},
		NoCoalesce:   true,
		Severity:     uniform(SeverityHigh, observed),
	},
	{
		Name:         TypeAuthzProbe,
		Title:        "One principal probing other projects, routes or roles",
		Dispositions: []Disposition{observed},
		NoCoalesce:   true,
		Severity:     uniform(SeverityHigh, observed),
	},
}
