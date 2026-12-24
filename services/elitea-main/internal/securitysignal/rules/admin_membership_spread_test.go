package rules_test

// Unit tests of derived.admin_membership_spread (ADR-0059 R1.11, #2578):
// registered on Default, listed by the rules listing with its defaults,
// tunable, never removed, and its groups. No database.

import (
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

func spreadListing(t *testing.T, o rules.Overrides) rules.Listing {
	t.Helper()
	ev, err := rules.New(rules.Config{Overrides: o})
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range ev.Rules() {
		if l.ID == securitysignal.TypeAdminMembershipSpread {
			return l
		}
	}
	t.Fatalf("the rules listing does not show %s", securitysignal.TypeAdminMembershipSpread)
	return rules.Listing{}
}

func TestMembershipSpreadIsListedWithTheIssueDefaults(t *testing.T) {
	l := spreadListing(t, nil)
	want := rules.Settings{Threshold: 6, Window: 24 * time.Hour, MinConfidence: securitysignal.ConfidenceMedium, Enabled: true}
	if l.Default != want || l.Effective != want {
		t.Fatalf("listing %+v, want default and effective %+v (more than 5 projects in 24 hours)", l, want)
	}
	if len(l.Types) != 1 || l.Types[0] != securitysignal.TypeAdminMembershipGranted || l.Title == "" {
		t.Fatalf("listing %+v, want it to count access.admin_membership_granted", l)
	}
	// Registered once, from init: a second registration is refused.
	if err := rules.Register(rules.MembershipSpread()); err == nil {
		t.Fatal("the rule was registered twice")
	}
}

func TestMembershipSpreadCanBeTunedAndIsKeptWhenDisabled(t *testing.T) {
	ten, week, tooHigh := 10, 7*24*time.Hour, rules.MaxThreshold+1
	high := securitysignal.ConfidenceHigh
	off := false
	l := spreadListing(t, overrides{securitysignal.TypeAdminMembershipSpread: {
		Threshold: &ten, Window: &week, MinConfidence: &high, Enabled: &off,
	}})
	want := rules.Settings{Threshold: 10, Window: week, MinConfidence: high, Enabled: false}
	if l.Effective != want || l.Default.Threshold != 6 {
		t.Fatalf("listing %+v, want effective %+v and the code default kept", l, want)
	}
	// Out of bounds is ignored; the default stays.
	if l := spreadListing(t, overrides{securitysignal.TypeAdminMembershipSpread: {Threshold: &tooHigh}}); l.Effective.Threshold != 6 {
		t.Fatalf("an out-of-bounds threshold applied: %+v", l)
	}
}

func spreadEntry(target *securitysignal.Target) securitysignal.Entry {
	return securitysignal.Entry{
		ProjectID: objectids.ProjectIDFromTestNumber(12),
		Actor:     securitysignal.Actor{Type: "user", ID: "11111111-2222-3333-4444-555555555555", Role: "subject"},
		Target:    target,
		Signal: securitysignal.Signal{
			Type: securitysignal.TypeAdminMembershipGranted, Category: "access", Origin: securitysignal.OriginServer,
		},
	}
}

func TestMembershipSpreadGroupsPerAccountFirstAndFiresOnTheActor(t *testing.T) {
	r := rules.MembershipSpread()
	account := &securitysignal.Target{Type: "user", ID: "66666666-7777-8888-9999-000000000000"}
	gs := r.Groups(spreadEntry(account))
	if len(gs) != 2 || gs[0].Key.Kinds() != "subject+target" || gs[1].Key.Kinds() != "subject" {
		t.Fatalf("groups %+v, want the per-account group then the per-actor group", gs)
	}
	if gs[0].Fire.Kinds() != "subject" || !gs[1].Fire.IsZero() {
		t.Fatalf("groups %+v, want both to fire on the actor", gs)
	}
	if m, ok := r.Member(spreadEntry(account)); !ok || m != objectids.ProjectIDFromTestNumber(12).String() {
		t.Fatalf("member %q %v, want the project", m, ok)
	}
	// No person target (withheld, or another kind): the per-actor group only.
	for _, tg := range []*securitysignal.Target{nil, {Type: "application", ID: "4"}} {
		if gs := r.Groups(spreadEntry(tg)); len(gs) != 1 || gs[0].Key.Kinds() != "subject" {
			t.Fatalf("target %+v: groups %+v, want the per-actor group only", tg, gs)
		}
	}
	// An actor that is not the subject, or withheld, counts nowhere.
	e := spreadEntry(account)
	e.Actor = securitysignal.Actor{Type: "unknown", ID: securitysignal.WithheldActorID, Role: "subject"}
	if gs := r.Groups(e); len(gs) != 0 {
		t.Fatalf("a withheld actor gave groups %+v", gs)
	}
}
