package rules_test

// Unit tests of derived.local_injection (ADR-0058 E9.11b, #2703): the
// listing, the notify-only flag and the group. No database.

import (
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

func attestedEntry(role string) securitysignal.Entry {
	e := entry(role)
	e.Signal.Origin = securitysignal.OriginClientAttested
	yes := true
	e.Signal.Provenance = &securitysignal.SignalProvenance{Kind: "tool_result", Toolkit: "list_files", Claimed: &yes}
	return e
}

func TestLocalInjectionIsListedNotifyOnlyWithTheADRDefaults(t *testing.T) {
	if !rules.Default().NotifyOnly(securitysignal.TypeLocalInjection) {
		t.Fatal("derived.local_injection may start a response")
	}
	ev, err := rules.New(rules.Config{})
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range ev.Rules() {
		if l.ID != securitysignal.TypeLocalInjection {
			continue
		}
		d := l.Default
		if d.Threshold != 5 || d.Window != time.Hour || d.MinConfidence != securitysignal.ConfidenceMedium || !l.NotifyOnly {
			t.Fatalf("listing %+v", l)
		}
		return
	}
	t.Fatal("the rules listing does not show derived.local_injection")
}

func TestTheAttestedReaderGroupTakesOnlyAnAttestedInjectionThatReachedAPerson(t *testing.T) {
	if _, ok := rules.ByAttestedReader(attestedEntry("affected")); !ok {
		t.Fatal("an attested injection of a person gave no group")
	}
	for name, e := range map[string]securitysignal.Entry{
		"server origin": entry("affected"),
		"subject role":  attestedEntry("subject"),
		"jailbreak": func() securitysignal.Entry {
			e := attestedEntry("affected")
			e.Signal.Type = securitysignal.TypeJailbreak
			return e
		}(),
		"no actor id": func() securitysignal.Entry {
			e := attestedEntry("affected")
			e.Actor.ID = ""
			return e
		}(),
		"not a person": func() securitysignal.Entry {
			e := attestedEntry("affected")
			e.Actor.Type = "agent"
			return e
		}(),
	} {
		if _, ok := rules.ByAttestedReader(e); ok {
			t.Errorf("%s: built an attested reader group", name)
		}
	}
	// An attested signal's provenance is claimed: no source or author group.
	e := attestedEntry("affected")
	for name, by := range map[string]func(securitysignal.Entry) (rules.GroupKey, bool){
		"provenance": rules.ByProvenance, "digest": rules.ByDigest, "author": rules.ByAuthor, "subject": rules.BySubject,
	} {
		if _, ok := by(e); ok {
			t.Errorf("%s built a group key from an attested signal", name)
		}
	}
}
