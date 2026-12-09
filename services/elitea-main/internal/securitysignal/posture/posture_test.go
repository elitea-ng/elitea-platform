package posture

import (
	"context"
	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/keys"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

type fixedRules []rules.PostureEntry

func (f fixedRules) Posture() []rules.PostureEntry { return f }

type fixedKeys []keys.Entry

func (f fixedKeys) KeyPosture() []keys.Entry { return f }

// The posture joins the rule evaluator's entry and every key that is not
// present; a present key adds nothing, so a missing one never reads as
// healthy.
func TestReadJoinsTheRuleAndKeyPosture(t *testing.T) {
	got, err := Read(context.Background(), Sources{
		Rules: fixedRules{{Reason: rules.PostureClientKeyedRulesOff, Rules: []string{"authn_burst"}, Message: "client-keyed rules are off"}},
		Keys: fixedKeys{
			{Kind: keys.KindDeploymentHMAC, State: keys.StatePresent},
			{Kind: keys.KindSigning, State: keys.StateMissing},
			{Kind: keys.KindSinkPseudonym, Sink: "siem", State: keys.StateInvalid, Reason: "too short"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var summary []string
	for _, e := range got {
		summary = append(summary, e.Source+"/"+e.Reason+"/"+e.Key)
	}
	want := []string{"rules/client_keyed_rules_off/", "keys/key_missing/signing", "keys/key_invalid/sink_pseudonym:siem"}
	if !slices.Equal(summary, want) {
		t.Fatalf("posture %q, want %q", summary, want)
	}
	if !slices.Equal(got[0].Rules, []string{"authn_burst"}) {
		t.Fatalf("rules entry %+v", got[0])
	}
}

func TestReadWithNoSourceIsEmpty(t *testing.T) {
	if got, err := Read(context.Background(), Sources{}); err != nil || len(got) != 0 {
		t.Fatalf("%v %v", got, err)
	}
}

// The real evaluator without trusted proxies feeds its entry through.
func TestReadConsumesTheEvaluatorPosture(t *testing.T) {
	ev, err := rules.New(rules.Config{})
	if err != nil {
		t.Fatal(err)
	}
	got, err := Read(context.Background(), Sources{Rules: ev})
	if err != nil || len(got) != 1 || got[0].Reason != rules.PostureClientKeyedRulesOff {
		t.Fatalf("posture %+v, %v", got, err)
	}
	ev.SetClientKeysTrusted(true)
	if got, _ := Read(context.Background(), Sources{Rules: ev}); len(got) != 0 {
		t.Fatalf("with trusted client keys: %+v", got)
	}
}

// The store switch turned off is an entry of its own, first, and never
// reads as healthy: with every other source healthy the posture is not
// empty. With the switch on it adds nothing.
func TestReadReportsTheStoreSwitchOff(t *testing.T) {
	healthy := fixedKeys{{Kind: keys.KindDeploymentHMAC, State: keys.StatePresent}}
	got, err := Read(context.Background(), Sources{Keys: healthy, StoreDisabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Source != SourceStore || got[0].Reason != "store_disabled" || got[0].Message == "" {
		t.Fatalf("posture with the store off: %+v, want one store/store_disabled entry", got)
	}
	got, err = Read(context.Background(), Sources{
		Keys: fixedKeys{{Kind: keys.KindSigning, State: keys.StateMissing}}, StoreDisabled: true,
	})
	if err != nil || len(got) != 2 || got[0].Source != SourceStore || got[1].Source != SourceKeys {
		t.Fatalf("store entry first, then the keys: %+v, %v", got, err)
	}
	if got, err := Read(context.Background(), Sources{Keys: healthy}); err != nil || len(got) != 0 {
		t.Fatalf("with the store on: %+v, %v", got, err)
	}
}
