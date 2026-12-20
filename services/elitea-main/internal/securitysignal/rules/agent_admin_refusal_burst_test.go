package rules_test

// Unit tests of derived.agent_admin_refusal_burst (ADR-0064 F.4, issue
// 3807): registered on Default with the ADR's defaults, tunable like every
// derived.* rule, never removed. No database.

import (
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

func burstListing(t *testing.T, o rules.Overrides) rules.Listing {
	t.Helper()
	ev, err := rules.New(rules.Config{Overrides: o})
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range ev.Rules() {
		if l.ID == securitysignal.TypeAgentAdminRefusalBurst {
			return l
		}
	}
	t.Fatalf("the rules listing does not show %s", securitysignal.TypeAgentAdminRefusalBurst)
	return rules.Listing{}
}

func TestAgentAdminRefusalBurstIsListedWithTheADRDefaults(t *testing.T) {
	l := burstListing(t, nil)
	want := rules.Settings{Threshold: 10, Window: 5 * time.Minute, MinConfidence: securitysignal.ConfidenceMedium, Enabled: true}
	if l.Default != want || l.Effective != want {
		t.Fatalf("listing %+v, want default and effective %+v (10 within 5 minutes)", l, want)
	}
	if len(l.Types) != 1 || l.Types[0] != securitysignal.TypeAgentAdminRefused || l.Title == "" {
		t.Fatalf("listing %+v, want it to count access.agent_admin_refused", l)
	}
	if err := rules.Register(rules.AgentAdminRefusalBurst()); err == nil {
		t.Fatal("the rule was registered twice")
	}
}

func TestAgentAdminRefusalBurstIsTunableOnTheRulesPage(t *testing.T) {
	five, quarter := 5, 15*time.Minute
	off := false
	l := burstListing(t, overrides{securitysignal.TypeAgentAdminRefusalBurst: {Threshold: &five, Window: &quarter, Enabled: &off}})
	want := rules.Settings{Threshold: 5, Window: quarter, MinConfidence: securitysignal.ConfidenceMedium, Enabled: false}
	if l.Effective != want || l.Default.Threshold != 10 {
		t.Fatalf("listing %+v, want effective %+v and the code default kept", l, want)
	}
}
