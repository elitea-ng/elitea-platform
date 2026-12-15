package rules

// derived.injection_author (ADR-0058 decision 5, rule table; story E1.18b,
// issue 2652): content.prompt_injection whose provenance.author is one
// person, read by 3 distinct other people in 24 hours (each in a run of
// their own).
//
// It makes visible an author who plants instructions in content that other
// people read: an attachment in a shared conversation, a skill they wrote,
// their messages. Ingest set provenance.author from Main's own records
// (author.go), never from a claim, and a client's provenance is never a key
// (ByAuthor refuses it).
//
// Who it names. The group key is the author (ByAuthor): the derived signal
// names the author in provenance.author only; its actor is the rule
// evaluator, and the readers are never a group key, a subject or a target
// (the contributing runs are listed by their signals' event ids). The
// author may have carried an injected document in good faith, so the signal
// is a lead, not a verdict: the rule is NotifyOnly and starts no automatic
// response.
//
// What counts. A member is another person (memberReader): the signal's
// actor is a person whose surrogate is not the author's, and the content is
// not self-supplied. One reader who runs the same content again and again
// counts once: a lead against an author needs several people reached, not
// one person's repeated runs. A person who reads their own flagged
// content is derived.repeated_prompt_attack's case (the gateway types it as
// their jailbreak), never this rule's: their runs count nowhere here.

import (
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// The code defaults of the rule (ADR-0058 decision 5, rule table).
const (
	InjectionAuthorThreshold = 3
	InjectionAuthorWindow    = 24 * time.Hour
)

// InjectionAuthor is the rule as registered on Default.
func InjectionAuthor() Rule {
	return Rule{
		ID:            securitysignal.TypeInjectionAuthor,
		GroupBy:       GroupByAuthor,
		Title:         "One author's content injected into other people's runs",
		Types:         []string{securitysignal.TypePromptInjection},
		Groups:        injectionAuthorGroups,
		Member:        memberReader,
		Threshold:     InjectionAuthorThreshold,
		Window:        InjectionAuthorWindow,
		MinConfidence: securitysignal.ConfidenceMedium,
		NotifyOnly:    true,
	}
}

func injectionAuthorGroups(e securitysignal.Entry) []Group {
	author, ok := ByAuthor(e)
	if !ok || !readByAnotherPerson(e) {
		return nil
	}
	return []Group{{Key: author}}
}

// memberReader counts distinct readers: the actor's surrogate, which
// readByAnotherPerson has checked is a known person other than the author.
// The surrogate is a member key only; the derived signal never names it.
func memberReader(e securitysignal.Entry) (string, bool) {
	if e.Actor.ID == "" {
		return "", false
	}
	return "reader:" + e.Actor.ID, true
}

// readByAnotherPerson reports a signal whose actor is a known person other
// than the content's author. An actor withheld pending erasure, or one that
// is not a person, could be the author: it counts nowhere.
func readByAnotherPerson(e securitysignal.Entry) bool {
	p := e.Signal.Provenance
	if p == nil || p.Author == "" || p.SelfSupplied != nil && *p.SelfSupplied {
		return false
	}
	a := e.Actor
	return person(a.Type) && a.ID != "" && a.ID != p.Author
}

func init() {
	if err := Register(InjectionAuthor()); err != nil {
		panic(err)
	}
}
