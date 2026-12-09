package rules_test

// Unit tests of derived.injection_author (ADR-0058 E1.18b, #2652): the
// listing, the notify-only flag and the groups. No database.

import (
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

func TestInjectionAuthorIsListedNotifyOnlyWithTheADRDefaults(t *testing.T) {
	five := 5
	ev, err := rules.New(rules.Config{Overrides: overrides{
		securitysignal.TypeInjectionAuthor: {Threshold: &five},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range ev.Rules() {
		if l.ID != securitysignal.TypeInjectionAuthor {
			// derived.local_injection (E9.11b) is the other notify-only rule.
			if l.NotifyOnly && l.ID != securitysignal.TypeLocalInjection {
				t.Errorf("%s is notify-only", l.ID)
			}
			continue
		}
		d := l.Default
		if d.Threshold != 3 || d.Window != 24*time.Hour || d.MinConfidence != securitysignal.ConfidenceMedium {
			t.Fatalf("defaults %+v", d)
		}
		if !l.NotifyOnly || l.Effective.Threshold != 5 {
			t.Fatalf("listing %+v: an override must not clear notify-only", l)
		}
		return
	}
	t.Fatal("the rules listing does not show derived.injection_author")
}

func TestAnUnknownRuleIsNotifyOnly(t *testing.T) {
	if !rules.Default().NotifyOnly("derived.not_a_rule") {
		t.Fatal("a binding could start a response for a rule it cannot see")
	}
}

func authorEntry(actorType, actorID, author string, self *bool) securitysignal.Entry {
	return securitysignal.Entry{
		Actor: securitysignal.Actor{Type: actorType, ID: actorID, Role: "affected"},
		Signal: securitysignal.Signal{Type: securitysignal.TypePromptInjection,
			Provenance: &securitysignal.SignalProvenance{Kind: "attachment", Author: author, SelfSupplied: self}},
	}
}

func TestInjectionAuthorGroupsOnlyOtherPeoplesRuns(t *testing.T) {
	r := rules.InjectionAuthor()
	yes, no := true, false
	claimed := authorEntry("user", "reader", "author", &no)
	claimed.Signal.Provenance.Claimed = &yes
	for name, c := range map[string]struct {
		e    securitysignal.Entry
		want int
	}{
		"another person's run":          {authorEntry("user", "reader", "author", &no), 1},
		"the author's own run":          {authorEntry("user", "author", "author", &yes), 0},
		"a self-supplied flag":          {authorEntry("user", "reader", "author", &yes), 0},
		"no author":                     {authorEntry("user", "reader", "", nil), 0},
		"a withheld actor":              {authorEntry("unknown", securitysignal.WithheldActorID, "author", &no), 0},
		"an actor that is not a person": {authorEntry("system", "scheduler", "author", &no), 0},
		"claimed provenance":            {claimed, 0},
	} {
		if got := len(r.Groups(c.e)); got != c.want {
			t.Errorf("%s: %d groups, want %d", name, got, c.want)
		}
	}
}

// A member is a reader, not a run: one reader's runs are one member, and two
// readers are two.
func TestInjectionAuthorCountsDistinctReaders(t *testing.T) {
	r := rules.InjectionAuthor()
	no := false
	a, okA := r.Member(authorEntry("user", "reader-1", "author", &no))
	again, okAgain := r.Member(authorEntry("user", "reader-1", "author", &no))
	b, okB := r.Member(authorEntry("user", "reader-2", "author", &no))
	if !okA || !okAgain || !okB || a != again || a == b {
		t.Fatalf("members %q %q %q", a, again, b)
	}
	if _, ok := r.Member(authorEntry("user", "", "author", &no)); ok {
		t.Fatal("an actor without a surrogate is a member")
	}
}
