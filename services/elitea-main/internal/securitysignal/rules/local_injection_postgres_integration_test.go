package rules_test

// derived.local_injection (ADR-0058 E9.11b, #2703) as registered on Default,
// against PostgreSQL with the test clock. No test sleeps.

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

// attestedInjectionOf is a content.prompt_injection found in a local tool
// result of a desktop turn its registered key signed, as the gateway
// publishes it: origin client_attested, the person affected, the tool the
// desktop named.
func attestedInjectionOf(t *testing.T, c *clock, run string, user objectids.UserID, toolkit string) securitysignal.Input {
	t.Helper()
	s := gatewayBase(c, run, user, guardrailoutcome.SignalPromptInjection)
	s.Origin = guardrailoutcome.OriginClientAttested
	s.ActorRole = guardrailoutcome.ActorAffected
	s.Labels = []string{"confidence:medium", "found_in:tool_result", "origin:client_attested", "prompt_injection", "slot:prompt_injection"}
	s.Provenance = map[string]string{"kind": "tool_result", "toolkit": toolkit}
	return decodeGateway(t, s)
}

// Attested findings in 5 desktop turns of one person in an hour fire one
// notify-only derived signal that names the person as affected; four fire
// none. They move no repeated_prompt_attack counter.
func TestFiveAttestedTurnsOfOnePersonInAnHourFireLocalInjectionOnce(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine)
	r := defaultReplica(t, c)
	var events []string
	for n := 1; n <= 5; n++ {
		c.Set(nine.Add(time.Duration(n*10) * time.Minute))
		in := attestedInjectionOf(t, c, fmt.Sprintf("turn-%d", n), reader1, "list_files")
		events = append(events, in.EventID)
		ingest(t, pool, r, in)
		if n == 4 {
			if got := derivedSignals(t, pool, securitysignal.TypeLocalInjection); len(got) != 0 {
				t.Fatalf("four turns fired %d derived signals", len(got))
			}
		}
	}
	got := derivedSignals(t, pool, securitysignal.TypeLocalInjection)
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
	if sig.Actor.Role != "affected" || sig.Actor.ID != surrogateOf(t, pool, reader1) {
		t.Fatalf("derived actor %+v: the person must be named as affected", sig.Actor)
	}
	// Notify only: the mark is on the signal and on the rule, so no
	// response binding can start from it.
	if !slices.Contains(sig.Signal.Labels, rules.NotifyOnlyLabel) || !rules.Default().NotifyOnly(securitysignal.TypeLocalInjection) {
		t.Fatalf("labels %v: not marked notify-only", sig.Signal.Labels)
	}
	for _, typ := range []string{securitysignal.TypeRepeatedPromptAttack, securitysignal.TypeInjectionSource, securitysignal.TypeInjectionAuthor} {
		if n := counterRows(t, pool, typ); n != 0 {
			t.Fatalf("attested findings moved %d %s counters", n, typ)
		}
	}
}

// Five attested findings of one person over more than an hour fire nothing.
func TestAttestedTurnsOutsideTheHourDoNotFireLocalInjection(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine)
	r := defaultReplica(t, c)
	for n := 1; n <= 5; n++ {
		c.Set(nine.Add(time.Duration(n*20) * time.Minute))
		ingest(t, pool, r, attestedInjectionOf(t, c, fmt.Sprintf("turn-%d", n), reader1, "list_files"))
	}
	if n := len(derivedSignals(t, pool, securitysignal.TypeLocalInjection)); n != 0 {
		t.Fatalf("%d derived signals over 100 minutes", n)
	}
}

// Ten attested findings that name one MCP server, from three desktops,
// fire no injection_source: the provenance a desktop names is claimed.
func TestAttestedFindingsNamingOneServerFromThreeDesktopsFireNoInjectionSource(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine)
	r := defaultReplica(t, c)
	readers := []objectids.UserID{reader1, reader2, reader3}
	for n := range 10 {
		c.Set(nine.Add(time.Duration(n) * time.Minute))
		ingest(t, pool, r, attestedInjectionOf(t, c, fmt.Sprintf("turn-%d", n), readers[n%3], "mcp_shared_server"))
	}
	if n := counterRows(t, pool, securitysignal.TypeInjectionSource); n != 0 {
		t.Fatalf("attested provenance moved %d injection_source counters", n)
	}
	if n := len(derivedSignals(t, pool, securitysignal.TypeInjectionSource)); n != 0 {
		t.Fatalf("attested provenance fired %d injection_source signals", n)
	}
}
