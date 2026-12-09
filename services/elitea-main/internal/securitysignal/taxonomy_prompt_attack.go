package securitysignal

// The derived types of the two prompt-attack rules of ADR-0058 decision 5
// (story E1.14b, issue 3221), written by package rules on the rule counters
// of E1.14a (#2355); taxonomy 1.7.0. A derived signal is never coalesced (it
// is a summary of its members).

// TypeJailbreak and TypePromptInjection are the raw types the rules count:
// the gateway's prompt-attack verdicts (E1.6b, issue 2647).
const (
	TypeJailbreak       = "content.jailbreak"
	TypePromptInjection = "content.prompt_injection"
)

// TypeRepeatedPromptAttack: content.jailbreak of one user in 5 distinct runs
// in 1 hour.
const TypeRepeatedPromptAttack = "derived.repeated_prompt_attack"

// TypeInjectionSource: content.prompt_injection from one source, or with one
// keyed content digest, in 3 distinct runs in 24 hours. It never names a
// user as subject.
const TypeInjectionSource = "derived.injection_source"

// TypeInjectionAuthor: content.prompt_injection whose provenance.author is
// one person, read by 3 distinct other people in 24 hours (ADR-0058
// decision 5; E1.18b, issue 2652). It names the author in
// provenance.author, never as the subject, and notifies only.
const TypeInjectionAuthor = "derived.injection_author"

// TypeLocalInjection: content.prompt_injection with origin client_attested
// (an injection in a local tool result of a desktop turn its registered key
// signed) in 5 distinct desktop turns of one person in 1 hour (ADR-0058
// decision 5; E9.11b, issue 2703). It names the person as affected, never
// as the subject, and notifies only.
const TypeLocalInjection = "derived.local_injection"

// localInjectionTypesV1 is registered through builtinSets (taxonomy 1.18.0).
var localInjectionTypesV1 = []Type{
	{
		Name:         TypeLocalInjection,
		Title:        "Injections in one person's desktop turns",
		Dispositions: []Disposition{observed},
		NoCoalesce:   true,
		Severity:     uniform(SeverityMedium, observed),
	},
}

// injectionAuthorTypesV1 is registered through builtinSets (taxonomy 1.9.0).
var injectionAuthorTypesV1 = []Type{
	{
		Name:         TypeInjectionAuthor,
		Title:        "One author's content injected into other people's runs",
		Dispositions: []Disposition{observed},
		NoCoalesce:   true,
		Severity:     uniform(SeverityHigh, observed),
	},
}

// promptAttackRuleTypesV1 is registered through builtinSets (taxonomy 1.7.0).
var promptAttackRuleTypesV1 = []Type{
	{
		Name:         TypeRepeatedPromptAttack,
		Title:        "One user's prompt attacks in several runs",
		Dispositions: []Disposition{observed},
		NoCoalesce:   true,
		Severity:     uniform(SeverityHigh, observed),
	},
	{
		Name:         TypeInjectionSource,
		Title:        "One source or one content injected into several runs",
		Dispositions: []Disposition{observed},
		NoCoalesce:   true,
		Severity:     uniform(SeverityHigh, observed),
	},
}
