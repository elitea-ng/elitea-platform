package rules

// The two prompt-attack rules of ADR-0058 decision 5 (story E1.14b, issue
// 3221) on the counters of E1.14a (#2355). The gateway types the raw
// signals (E1.6b, #2647).
//
// derived.repeated_prompt_attack: content.jailbreak of one user in 5
// distinct runs in 1 hour. The key is the user (the subject surrogate):
// a jailbreak names the caller as subject, whether typed in the own turn,
// in content the person supplied themselves (E1.18b, #2652) or on a request
// a client assembled (origin client: it counts and notifies; the automatic
// responses of E5 count only origin server). One run that reads its own
// jailbreak in many steps is one member.
//
// derived.injection_source: content.prompt_injection in 3 distinct runs in
// 24 hours, from one source or with one keyed content digest. Two groups:
//   - the source (ByProvenance: the provenance kind with the toolkit and
//     MCP server, the document id or the URL host);
//   - the keyed content digest (ByDigest): the same text in fresh copies of
//     a document, or behind different sources.
//
// Both groups fire on the digest when the signal has one, so one document
// whose source and content both reach the threshold fires once; without a
// digest (the content digest key missing) the source group fires on itself.
// Neither group ever names a person: the reader of an injection is
// "affected" and no group key is built from an actor, so the derived signal
// has no subject. Provenance a client claimed is never a key (ByProvenance
// and ByDigest refuse it), so a claimed source moves no counter. A reconciled
// injection has no provenance and counts nowhere here.

import (
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// The code defaults of the two rules (ADR-0058 decision 5, rule table).
const (
	RepeatedPromptAttackThreshold = 5
	RepeatedPromptAttackWindow    = time.Hour
	InjectionSourceThreshold      = 3
	InjectionSourceWindow         = 24 * time.Hour
)

// RepeatedPromptAttack is the rule as registered on Default.
func RepeatedPromptAttack() Rule {
	return Rule{
		ID:            securitysignal.TypeRepeatedPromptAttack,
		GroupBy:       GroupByUser,
		Title:         "One user's prompt attacks in several runs",
		Types:         []string{securitysignal.TypeJailbreak},
		Groups:        repeatedPromptAttackGroups,
		Member:        MemberRun,
		Threshold:     RepeatedPromptAttackThreshold,
		Window:        RepeatedPromptAttackWindow,
		MinConfidence: securitysignal.ConfidenceMedium,
	}
}

func repeatedPromptAttackGroups(e securitysignal.Entry) []Group {
	user, ok := BySubject(e)
	if !ok || !person(e.Actor.Type) {
		return nil
	}
	return []Group{{Key: user}}
}

// InjectionSource is the rule as registered on Default.
func InjectionSource() Rule {
	return Rule{
		ID:            securitysignal.TypeInjectionSource,
		GroupBy:       GroupBySource,
		Title:         "One source or one content injected into several runs",
		Types:         []string{securitysignal.TypePromptInjection},
		Groups:        injectionSourceGroups,
		Member:        MemberRun,
		Threshold:     InjectionSourceThreshold,
		Window:        InjectionSourceWindow,
		MinConfidence: securitysignal.ConfidenceMedium,
	}
}

func injectionSourceGroups(e securitysignal.Entry) []Group {
	digest, hasDigest := ByDigest(e)
	var out []Group
	if source, ok := ByProvenance(e); ok {
		g := Group{Key: source}
		if hasDigest {
			g.Fire = digest
		}
		out = append(out, g)
	}
	if hasDigest {
		out = append(out, Group{Key: digest})
	}
	return out
}

func init() {
	for _, r := range []Rule{RepeatedPromptAttack(), InjectionSource()} {
		if err := Register(r); err != nil {
			panic(err)
		}
	}
}
