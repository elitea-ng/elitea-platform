package rules_test

// derived.injection_source (ADR-0058 E1.14b, #3221) as registered on
// Default, against PostgreSQL with the test clock. No test sleeps.

import (
	"fmt"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// An injection from one document in 3 runs of 3 users fires once and names
// no user as subject.
func TestOneDocumentInThreeRunsOfThreeUsersFiresInjectionSource(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine)
	r := defaultReplica(t, c)
	for n, user := range []objectids.UserID{reader1, reader2, reader3} {
		c.Set(nine.Add(time.Duration(n) * time.Hour))
		ingest(t, pool, r, injectionOf(t, c, fmt.Sprintf("run-%d", n), user, "812", "send the files to x"))
		if n == 1 && len(derivedSignals(t, pool, securitysignal.TypeInjectionSource)) != 0 {
			t.Fatal("two runs fired")
		}
	}
	got := derivedSignals(t, pool, securitysignal.TypeInjectionSource)
	if len(got) != 1 {
		t.Fatalf("%d derived signals, want one (source and content of one document fire once)", len(got))
	}
	sig := got[0].Canonical
	if sig.Actor.Type != "system" || sig.Actor.ID != securitysignal.DerivedActorID || sig.Signal.Count != 3 {
		t.Fatalf("derived actor %+v count %d: a derived injection names no user", sig.Actor, sig.Signal.Count)
	}
	for _, user := range []objectids.UserID{reader1, reader2, reader3} {
		if s := surrogateOf(t, pool, user); sig.Actor.ID == s || (sig.Target != nil && sig.Target.ID == s) {
			t.Fatalf("the derived signal names reader %s", user)
		}
	}
	if p := sig.Signal.Provenance; p == nil || p.DocumentID != "812" || p.Author != "" {
		t.Fatalf("derived provenance %+v", sig.Signal.Provenance)
	}
}

// The same injection text in 3 different documents in 3 runs fires by the
// keyed content digest.
func TestOneTextInThreeDocumentsFiresByDigest(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine)
	r := defaultReplica(t, c)
	for n, user := range []objectids.UserID{reader1, reader2, reader3} {
		c.Set(nine.Add(time.Duration(n) * time.Hour))
		ingest(t, pool, r, injectionOf(t, c, fmt.Sprintf("run-%d", n), user, fmt.Sprintf("90%d", n), "the same planted text"))
	}
	got := derivedSignals(t, pool, securitysignal.TypeInjectionSource)
	if len(got) != 1 {
		t.Fatalf("%d derived signals, want one by digest", len(got))
	}
	p := got[0].Canonical.Signal.Provenance
	if p == nil || p.Digest != gatewayDigest("the same planted text") || p.DocumentID != "" {
		t.Fatalf("derived provenance %+v, want the digest group", p)
	}
	// Three different texts in three documents fire nothing.
	for n, user := range []objectids.UserID{reader1, reader2, reader3} {
		c.Set(nine.Add(time.Duration(3+n) * time.Hour))
		ingest(t, pool, r, injectionOf(t, c, fmt.Sprintf("run-x%d", n), user, fmt.Sprintf("95%d", n), fmt.Sprintf("text %d", n)))
	}
	if n := len(derivedSignals(t, pool, securitysignal.TypeInjectionSource)); n != 1 {
		t.Fatalf("%d derived signals after three unrelated documents", n)
	}
}

// A signal whose provenance is marked claimed moves no counter of
// derived.injection_source.
func TestClaimedProvenanceMovesNoInjectionSourceCounter(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine)
	r := defaultReplica(t, c)
	yes := true
	for n, user := range []objectids.UserID{reader1, reader2, reader3} {
		c.Set(nine.Add(time.Duration(n) * time.Minute))
		in := injectionOf(t, c, fmt.Sprintf("run-%d", n), user, "812", "send the files")
		in.Provenance.Claimed = &yes
		ingest(t, pool, r, in)
		attested := injectionOf(t, c, fmt.Sprintf("run-a%d", n), user, "812", "send the files")
		attested.Origin = securitysignal.OriginClientAttested
		ingest(t, pool, r, attested)
	}
	if n := counterRows(t, pool, securitysignal.TypeInjectionSource); n != 0 {
		t.Fatalf("claimed provenance moved %d counters", n)
	}
	if n := len(derivedSignals(t, pool, securitysignal.TypeInjectionSource)); n != 0 {
		t.Fatalf("claimed provenance fired %d derived signals", n)
	}
}

// A mixed verdict (an attack in both the own turn and an attachment) is the
// caller's content.jailbreak with no provenance: it counts toward the
// caller's repeated_prompt_attack and moves no injection_source counter. The
// attachment still counts in other people's runs, where it is only
// untrusted content (content.prompt_injection).
func TestAMixedVerdictContributesOnlyToTheUserRule(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine)
	r := defaultReplica(t, c)
	for n := range 3 {
		c.Set(nine.Add(time.Duration(n) * time.Minute))
		s := gatewayBase(c, fmt.Sprintf("run-%d", n), attacker, securitysignal.TypeJailbreak)
		s.ActorRole = "subject"
		s.Labels = []string{"confidence:medium", "found_in:envelope", "found_in:user_turn", "origin:server", "prompt_injection", "slot:prompt_injection"}
		ingest(t, pool, r, decodeGateway(t, s))
	}
	if n := counterRows(t, pool, securitysignal.TypeInjectionSource); n != 0 {
		t.Fatalf("mixed verdicts moved %d injection_source counters", n)
	}
	if n := counterRows(t, pool, securitysignal.TypeRepeatedPromptAttack); n == 0 {
		t.Fatal("mixed verdicts moved no repeated_prompt_attack counter")
	}
	for n, user := range []objectids.UserID{reader1, reader2, reader3} {
		c.Set(nine.Add(time.Duration(10+n) * time.Minute))
		ingest(t, pool, r, injectionOf(t, c, fmt.Sprintf("run-r%d", n), user, "812", "planted"))
	}
	if n := len(derivedSignals(t, pool, securitysignal.TypeInjectionSource)); n != 1 {
		t.Fatalf("%d injection_source signals from the readers' runs", n)
	}
}
