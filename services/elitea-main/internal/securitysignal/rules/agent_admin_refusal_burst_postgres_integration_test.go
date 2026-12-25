package rules_test

// derived.agent_admin_refusal_burst (ADR-0064 F.4, issue 3807) as
// registered on Default, against PostgreSQL with the test clock: real
// ingest and real counters. Ten refusals of one person from one client
// within five minutes raise one derived signal; nine, or ten spread over
// clients or people, raise none. No test sleeps.

import (
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

const burstType = securitysignal.TypeAgentAdminRefusalBurst

var (
	
	burstPersonB = objectids.UserIDFromTestNumber(918273702)
)

var burstPersonA = objectids.UserIDFromTestNumber(918273701)

// agentRefusal is one refused administration MCP call of person from client
// at the clock time.
func agentRefusal(c *clock, person objectids.UserID, client string) securitysignal.Input {
	return securitysignal.Input{
		EventID: uuid.NewString(), Time: c.Now(),
		Actor:  securitysignal.InputActor{Type: "user", UserID: person, Role: "subject"},
		Target: &securitysignal.Target{Type: securitysignal.TargetTypeMCPClient, ID: client},
		Type:   securitysignal.TypeAgentAdminRefused, Disposition: securitysignal.DispositionBlocked,
		AttributeValue: "missing_scope",
	}
}

func TestTenRefusalsOfOnePersonAndClientInFiveMinutesRaiseOneBurst(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine)
	r := newReplica(t, rules.Default(), c, nil)
	for n := range 9 {
		c.Set(nine.Add(time.Duration(n) * 20 * time.Second))
		ingest(t, pool, r, agentRefusal(c, burstPersonA, "client-a"))
	}
	if got := len(derivedSignals(t, pool, burstType)); got != 0 {
		t.Fatalf("nine refusals raised %d bursts, want none", got)
	}
	c.Set(nine.Add(3 * time.Minute))
	ingest(t, pool, r, agentRefusal(c, burstPersonA, "client-a"))
	got := derivedSignals(t, pool, burstType)
	if len(got) != 1 {
		t.Fatalf("ten refusals raised %d bursts, want one", len(got))
	}
	sig := got[0].Canonical
	if sig.Signal.Severity != securitysignal.SeverityMedium || sig.Signal.Count != 10 || len(sig.Signal.Folded) != 10 {
		t.Fatalf("severity %s count %d folded %d, want medium over the ten refusals", sig.Signal.Severity, sig.Signal.Count, len(sig.Signal.Folded))
	}
	if sig.Actor.ID != surrogateOf(t, pool, burstPersonA) || sig.Target == nil || sig.Target.Type != securitysignal.TargetTypeMCPClient {
		t.Fatalf("derived actor %+v target %+v, want the person and the client", sig.Actor, sig.Target)
	}
	// One burst per group and window: an eleventh refusal adds none.
	ingest(t, pool, r, agentRefusal(c, burstPersonA, "client-a"))
	if got := len(derivedSignals(t, pool, burstType)); got != 1 {
		t.Fatalf("%d bursts after an eleventh refusal, want one", got)
	}
}

func TestRefusalsSpreadOverClientsOrPeopleRaiseNoBurst(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine)
	r := newReplica(t, rules.Default(), c, nil)
	// Ten refusals of one person from ten different clients.
	for n := range 10 {
		c.Set(nine.Add(time.Duration(n) * 10 * time.Second))
		ingest(t, pool, r, agentRefusal(c, burstPersonA, "spread-"+strconv.Itoa(n)))
	}
	// Ten refusals from one client by ten... two people, five each.
	for n := range 10 {
		c.Set(nine.Add(2*time.Minute + time.Duration(n)*10*time.Second))
		person := burstPersonA
		if n%2 == 1 {
			person = burstPersonB
		}
		ingest(t, pool, r, agentRefusal(c, person, "shared-client"))
	}
	if got := len(derivedSignals(t, pool, burstType)); got != 0 {
		t.Fatalf("refusals spread over clients or people raised %d bursts, want none", got)
	}
}

func TestTenRefusalsOutsideOneWindowRaiseNoBurst(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine)
	r := newReplica(t, rules.Default(), c, nil)
	for n := range 10 {
		c.Set(nine.Add(time.Duration(n) * 2 * time.Minute))
		ingest(t, pool, r, agentRefusal(c, burstPersonA, "slow-client"))
	}
	if got := len(derivedSignals(t, pool, burstType)); got != 0 {
		t.Fatalf("ten refusals over eighteen minutes raised %d bursts, want none", got)
	}
}
