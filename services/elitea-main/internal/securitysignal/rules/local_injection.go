package rules

// derived.local_injection (ADR-0058 decision 5, rule table; story E9.11b,
// issue 2703): content.prompt_injection with origin client_attested in 5
// distinct desktop turns of one person in 1 hour.
//
// A desktop request its registered key signed is attested, not trusted: the
// key proves which binary built the request, and the person still controls
// the local tools, the local MCP servers and the files that binary reads. A
// finding inside a local tool result of such a request is an injection that
// reached the person (actor affected), with the provenance the desktop named
// marked claimed. Three limits keep it from acting against anyone on the
// desktop's word:
//   - it counts here only: a per-person rule that notifies and does nothing
//     else (NotifyOnly, and the derived signal names the person as
//     affected, never as the subject);
//   - its claimed provenance is never a group key, so it moves no
//     derived.injection_source counter (ByProvenance and ByDigest refuse it);
//   - it is no content.jailbreak, so it moves no
//     derived.repeated_prompt_attack counter, and no automatic response
//     counts a client_attested signal.
//
// What counts. A member is a desktop turn (the execution id, MemberRun):
// one turn that reads the same poisoned file in many steps is one member.

import (
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// The code defaults of the rule (ADR-0058 decision 5, rule table).
const (
	LocalInjectionThreshold = 5
	LocalInjectionWindow    = time.Hour
)

// LocalInjection is the rule as registered on Default.
func LocalInjection() Rule {
	return Rule{
		ID:            securitysignal.TypeLocalInjection,
		GroupBy:       GroupByUser,
		Title:         "Injections in one person's desktop turns",
		Types:         []string{securitysignal.TypePromptInjection},
		Groups:        localInjectionGroups,
		Member:        MemberRun,
		Threshold:     LocalInjectionThreshold,
		Window:        LocalInjectionWindow,
		MinConfidence: securitysignal.ConfidenceMedium,
		NotifyOnly:    true,
	}
}

func localInjectionGroups(e securitysignal.Entry) []Group {
	reader, ok := ByAttestedReader(e)
	if !ok {
		return nil
	}
	return []Group{{Key: reader}}
}

func init() {
	if err := Register(LocalInjection()); err != nil {
		panic(err)
	}
}
