package rules_test

// device.csp_violation is in no rule count (ADR-0058 decision 12, story
// E9.9a): a browser's content security policy report arrives on a route
// anyone can post to. Two guards keep it out, and each is proved alone:
//
//   - the registry flag (securitysignal.Type.Uncounted): rules.New refuses a
//     rule that names the type, and the evaluator counts none of its
//     signals, whatever their origin or actor;
//   - the rule for every rule (E1.14a): a client-origin signal with no
//     person actor is in no count, even for a type a rule names.
//
// The Postgres half feeds 1 000 reports through ingest with the platform's
// own rules and asserts that no counter row and no fire was written.

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

const typeCSP = "device.csp_violation"

func cspEntry(i int, origin, actorType string) securitysignal.Entry {
	e := securitysignal.Entry{
		EventID: uuid.NewString(),
		Actor:   securitysignal.Actor{Type: actorType, Role: "subject"},
		Signal: securitysignal.Signal{
			Type: typeCSP, Category: "device", Origin: origin,
			Labels: []string{"directive:script-src", fmt.Sprintf("blocked_host:cdn%d.example.com", i)},
		},
	}
	if actorType == "user" {
		e.Actor.ID = "5e0d3c1a-9f2b-4c7e-a1d8-3b6f2e9c0a47"
	}
	return e
}

func TestTheBuiltinRegistryMarksTheCSPTypeUncounted(t *testing.T) {
	typ, ok := securitysignal.Builtin().Lookup(typeCSP)
	if !ok || !typ.Uncounted {
		t.Fatalf("%s is not registered as uncounted: %+v", typeCSP, typ)
	}
}

func TestARuleNamingTheCSPTypeIsRefused(t *testing.T) {
	s := rules.NewSet()
	r := fixture("derived.fixture_csp")
	r.Types = []string{typeCSP}
	if err := s.Register(r); err != nil {
		t.Fatal(err)
	}
	_, err := rules.New(rules.Config{Rules: s, Registry: testRegistry(t, "derived.fixture_csp")})
	if !errors.Is(err, rules.ErrInvalidRule) {
		t.Fatalf("a rule counting %s was accepted: %v", typeCSP, err)
	}
}

// The registry flag alone: 1 000 signals of the type, even from the server
// and naming a person, reach no counter of the platform's rules.
func TestAThousandCSPSignalsMoveNoCounterOfThePlatformRules(t *testing.T) {
	ev, err := rules.New(rules.Config{})
	if err != nil {
		t.Fatal(err)
	}
	tx := &recordingTx{}
	for i := range 1000 {
		for _, e := range []securitysignal.Entry{
			cspEntry(i, securitysignal.OriginClient, "unknown"),
			cspEntry(i, securitysignal.OriginServer, "user"),
		} {
			_ = ev.ObserveSignal(context.Background(), tx, e, nil)
		}
	}
	if err := ev.LockGroups(context.Background(), tx, []securitysignal.Entry{cspEntry(0, securitysignal.OriginServer, "user")}); err != nil {
		t.Fatal(err)
	}
	if len(tx.statements) != 0 {
		t.Fatalf("CSP signals reached the counters: %d statements", len(tx.statements))
	}
}

// The origin rule alone: in a registry where the type is NOT flagged, a
// rule that counts it still sees no client-origin signal without a person.
func TestTheOriginRuleAloneKeepsAnUnauthenticatedClientSignalOut(t *testing.T) {
	reg := securitysignal.NewRegistry()
	for _, typ := range securitysignal.Builtin().Types() {
		typ.Uncounted = false
		if err := reg.Register(typ); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.Register(securitysignal.Type{
		Name: "derived.fixture_csp", Title: "fixture", Dispositions: []securitysignal.Disposition{securitysignal.DispositionObserved},
		Severity: []securitysignal.SeverityRow{{Disposition: securitysignal.DispositionObserved, Severity: securitysignal.SeverityHigh}},
	}); err != nil {
		t.Fatal(err)
	}
	s := rules.NewSet()
	r := rules.Rule{
		ID: "derived.fixture_csp", Title: "fixture", Types: []string{typeCSP},
		GroupBy: rules.GroupByDeployment,
		Groups: func(securitysignal.Entry) []rules.Group {
			return []rules.Group{{Key: rules.Deployment(), Signals: true}}
		},
		Member: rules.MemberRun, Threshold: 3, Window: time.Hour, MinConfidence: securitysignal.ConfidenceLow,
	}
	if err := s.Register(r); err != nil {
		t.Fatal(err)
	}
	ev, err := rules.New(rules.Config{Rules: s, Registry: reg})
	if err != nil {
		t.Fatal(err)
	}
	tx := &recordingTx{}
	for i := range 1000 {
		_ = ev.ObserveSignal(context.Background(), tx, cspEntry(i, securitysignal.OriginClient, "unknown"), nil)
	}
	if len(tx.statements) != 0 {
		t.Fatalf("an unauthenticated client signal reached the counters: %d statements", len(tx.statements))
	}
}

// 1 000 reports through ingest, with the platform's rules as its counter
// hook: no counter row, no fire, no derived signal.
func TestAThousandCSPReportsThroughIngestMoveNoRuleCounter(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(nine.Add(5 * time.Minute))
	ev, err := rules.New(rules.Config{Now: c.Now})
	if err != nil {
		t.Fatal(err)
	}
	ing := securitysignal.NewIngester(securitysignal.IngesterConfig{Keys: signaltest.Keys(), Now: c.Now, Counters: ev})
	r := replica{ing: ing, ev: ev}
	for i := range 1000 {
		ingest(t, pool, r, securitysignal.Input{
			EventID: uuid.NewString(), Time: c.Now(), Type: typeCSP, Disposition: securitysignal.DispositionBlocked,
			Origin: securitysignal.OriginClient, Actor: securitysignal.InputActor{Type: "unknown", Role: "subject"},
			ClientKey: fmt.Sprintf("203.0.113.%d", i%250+1),
			Labels:    []string{"directive:script-src", fmt.Sprintf("blocked_host:cdn%d.example.com", i%7)},
		})
	}
	var counters, fires int
	if err := pool.QueryRow(context.Background(),
		`SELECT (SELECT count(*) FROM elitea_runtime.security_signal_counters),
		        (SELECT count(*) FROM elitea_runtime.security_signal_rule_fires)`).Scan(&counters, &fires); err != nil {
		t.Fatal(err)
	}
	if counters != 0 || fires != 0 {
		t.Fatalf("1 000 CSP reports wrote %d counter rows and %d fires, want none", counters, fires)
	}
	var derivedRows int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM elitea_runtime.security_signals WHERE signal_type LIKE 'derived.%'`).Scan(&derivedRows); err != nil {
		t.Fatal(err)
	}
	if derivedRows != 0 {
		t.Fatalf("%d derived signals after CSP reports, want none", derivedRows)
	}
}
