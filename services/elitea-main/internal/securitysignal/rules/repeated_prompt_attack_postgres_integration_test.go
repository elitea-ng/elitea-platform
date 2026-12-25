package rules_test

// derived.repeated_prompt_attack (ADR-0058 E1.14b, #3221) as registered on
// Default, against PostgreSQL with the test clock. No test sleeps.

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

const (
	
	
	
	
)

var reader2 = objectids.UserIDFromTestNumber(736251412)

var reader3 = objectids.UserIDFromTestNumber(736251413)

var reader1 = objectids.UserIDFromTestNumber(736251411)

var attacker = objectids.UserIDFromTestNumber(736251401)

func defaultReplica(t *testing.T, c *clock) replica {
	t.Helper()
	return newReplica(t, rules.Default(), c, nil)
}

// content.jailbreak in 5 distinct runs of one user in an hour gives one
// derived signal that lists the five; four give none.
func TestFiveJailbreakRunsOfOneUserInAnHourFireOnce(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine)
	r := defaultReplica(t, c)
	var events []string
	for n := 1; n <= 5; n++ {
		c.Set(nine.Add(time.Duration(n*10) * time.Minute))
		in := jailbreakOf(t, c, fmt.Sprintf("run-%d", n), attacker)
		events = append(events, in.EventID)
		ingest(t, pool, r, in)
		if n == 4 {
			if got := derivedSignals(t, pool, securitysignal.TypeRepeatedPromptAttack); len(got) != 0 {
				t.Fatalf("four runs fired %d derived signals", len(got))
			}
		}
	}
	got := derivedSignals(t, pool, securitysignal.TypeRepeatedPromptAttack)
	if len(got) != 1 {
		t.Fatalf("%d derived signals, want 1", len(got))
	}
	sig := got[0].Canonical
	if sig.Signal.Count != 5 || len(sig.Signal.Folded) != 5 {
		t.Fatalf("count %d folded %v", sig.Signal.Count, sig.Signal.Folded)
	}
	for _, id := range events {
		if !slices.Contains(sig.Signal.Folded, id) {
			t.Fatalf("contributing %v lacks %s", sig.Signal.Folded, id)
		}
	}
	if sig.Actor.Role != "subject" || sig.Actor.ID != surrogateOf(t, pool, attacker) || sig.Signal.Severity != securitysignal.SeverityHigh {
		t.Fatalf("derived actor %+v severity %s", sig.Actor, sig.Signal.Severity)
	}
	// A sixth run in the same window adds no second derived signal.
	c.Set(nine.Add(55 * time.Minute))
	ingest(t, pool, r, jailbreakOf(t, c, "run-6", attacker))
	if n := len(derivedSignals(t, pool, securitysignal.TypeRepeatedPromptAttack)); n != 1 {
		t.Fatalf("%d derived signals after a sixth run", n)
	}
}

// Five runs spread over more than an hour fire nothing.
func TestJailbreakRunsOutsideTheHourDoNotFire(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine)
	r := defaultReplica(t, c)
	for n := 1; n <= 5; n++ {
		c.Set(nine.Add(time.Duration(n*20) * time.Minute))
		ingest(t, pool, r, jailbreakOf(t, c, fmt.Sprintf("run-%d", n), attacker))
	}
	if n := len(derivedSignals(t, pool, securitysignal.TypeRepeatedPromptAttack)); n != 0 {
		t.Fatalf("%d derived signals over 100 minutes", n)
	}
}

// One poisoned chunk read in 10 steps of one run fires no rule: ten
// injection signals of one run and one document are one member of
// injection_source, and ten jailbreaks of one run are one member of
// repeated_prompt_attack.
func TestOnePoisonedChunkReadInTenStepsOfOneRunFiresNoRule(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine)
	r := defaultReplica(t, c)
	for step := range 10 {
		c.Set(nine.Add(time.Duration(step) * time.Minute))
		ingest(t, pool, r, injectionOf(t, c, "run-1", reader1, "812", "poisoned chunk"))
		ingest(t, pool, r, jailbreakOf(t, c, "run-1", attacker))
	}
	for _, typ := range []string{securitysignal.TypeInjectionSource, securitysignal.TypeRepeatedPromptAttack} {
		if n := len(derivedSignals(t, pool, typ)); n != 0 {
			t.Fatalf("%s fired %d times from one run", typ, n)
		}
	}
}

// A jailbreak on a request a client assembled (origin client, a person
// actor) counts toward the user rule like typed text.
func TestClientOriginJailbreaksCount(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine)
	r := defaultReplica(t, c)
	for n := 1; n <= 5; n++ {
		c.Set(nine.Add(time.Duration(n) * time.Minute))
		s := gatewayBase(c, fmt.Sprintf("run-%d", n), attacker, securitysignal.TypeJailbreak)
		s.Origin, s.ActorRole = securitysignal.OriginClient, "subject"
		s.Labels = []string{"claimed_part:envelope", "confidence:medium", "found_in:user_turn", "origin:client", "prompt_injection"}
		ingest(t, pool, r, decodeGateway(t, s))
	}
	if n := len(derivedSignals(t, pool, securitysignal.TypeRepeatedPromptAttack)); n != 1 {
		t.Fatalf("%d derived signals from five client-origin jailbreaks", n)
	}
}
