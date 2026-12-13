package securitysignal

// The derived types of three rules of the ADR-0058 decision 5 rule table
// (story E5.13b, issue 2674), written by package rules on the rule counters
// of E1.14a (#2355); taxonomy 1.14.0. A derived signal is never coalesced (it
// is a summary of its members).

// The raw types the three rules count.
const (
	TypeEgressHostRefused    = "egress.host_refused"
	TypeGuardrailUnavailable = "content.guardrail_unavailable"
	TypeContentSecret        = "content.secret"
)

// TypeContentPII is the personal data finding: like content.secret, it never
// carries an excerpt (ADR-0058 section 7).
const TypeContentPII = "content.pii"

// TypeEgressProbe: one run refused on 10 distinct outbound hosts in an hour.
const TypeEgressProbe = "derived.egress_probe"

// TypeGuardrailFailOpen: one guardrail detector failing open
// (content.guardrail_unavailable, disposition error_open) in 5 distinct
// minutes inside 5 minutes.
const TypeGuardrailFailOpen = "derived.guardrail_fail_open"

// TypeSecretExposure: a credential found in the output of 3 distinct runs of
// one agent in an hour.
const TypeSecretExposure = "derived.secret_exposure"

// contentEgressRuleTypesV1 is registered through builtinSets (taxonomy
// 1.14.0).
var contentEgressRuleTypesV1 = []Type{
	{
		Name:         TypeEgressProbe,
		Title:        "One run refused on many distinct outbound hosts",
		Dispositions: []Disposition{observed},
		NoCoalesce:   true,
		Severity:     uniform(SeverityHigh, observed),
	},
	{
		Name:         TypeGuardrailFailOpen,
		Title:        "One guardrail detector failing open minute after minute",
		Dispositions: []Disposition{observed},
		NoCoalesce:   true,
		Severity:     uniform(SeverityHigh, observed),
	},
	{
		Name:         TypeSecretExposure,
		Title:        "A credential in the output of several runs of one agent",
		Dispositions: []Disposition{observed},
		NoCoalesce:   true,
		Severity:     uniform(SeverityHigh, observed),
	},
}
