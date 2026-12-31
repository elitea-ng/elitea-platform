package budgets

// The platform default limit: the choice of the rule is the gateway's, so the
// cases below are the gateway's own (internal/policy: Snapshot.DefaultBudget),
// and the figures are the ones PostgreSQL computes for a row of the project's
// own. No database: these run in CI where the integration tests skip.

import (
	"encoding/json"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

var (
	ruleProject = objectids.ProjectIDFromTestNumber(7)
	otherProj   = objectids.ProjectIDFromTestNumber(8)
)

func ruleOf(limit any, extra map[string]any) map[string]any {
	budget := map[string]any{"period": "monthly"}
	if limit != nil {
		budget["limit_usd"] = limit
	}
	data := map[string]any{"budget": budget}
	for key, value := range extra {
		data[key] = value
	}
	return data
}

func TestAGlobalRuleIsTheDefaultOfAProjectWithNoRow(t *testing.T) {
	got, ok := selectPlatformDefault([]map[string]any{ruleOf(250.5, nil)}, ruleProject)
	if !ok || got.limit != "250.5" || got.softAlertPct != 80 {
		t.Fatalf("default = %+v, %v; want 250.5 with the alert at 80", got, ok)
	}
	if _, ok := selectPlatformDefault(nil, ruleProject); ok {
		t.Fatal("no rule must mean no default")
	}
}

func TestARuleForTheProjectBeatsARuleForEveryProject(t *testing.T) {
	scoped := ruleOf(10, map[string]any{"scope": map[string]any{"project_ids": []any{ruleProject.String()}}})
	global := ruleOf(1000, nil)
	for name, rules := range map[string][]map[string]any{
		"global first": {global, scoped},
		"scoped first": {scoped, global},
	} {
		got, ok := selectPlatformDefault(rules, ruleProject)
		if !ok || got.limit != "10" {
			t.Fatalf("%s: default = %+v, %v; want the project's rule, 10", name, got, ok)
		}
		other, ok := selectPlatformDefault(rules, otherProj)
		if !ok || other.limit != "1000" {
			t.Fatalf("%s: other project = %+v, %v; want the global rule", name, other, ok)
		}
	}
}

func TestTheFirstRuleOfTheSameWidthWins(t *testing.T) {
	got, ok := selectPlatformDefault([]map[string]any{ruleOf(5, nil), ruleOf(9, nil)}, ruleProject)
	if !ok || got.limit != "5" {
		t.Fatalf("default = %+v, %v; want the first, 5", got, ok)
	}
}

func TestAnUnlimitedRuleOfAProjectBeatsALimitedGlobalRule(t *testing.T) {
	unlimited := ruleOf(nil, map[string]any{"scope": map[string]any{"project_ids": []any{ruleProject.String()}}})
	if _, ok := selectPlatformDefault([]map[string]any{ruleOf(10, nil), unlimited}, ruleProject); ok {
		t.Fatal("the project's own unlimited rule must lift the global limit, as in the gateway")
	}
	flagged := ruleOf(10, map[string]any{"budget": map[string]any{"limit_usd": 10, "is_unlimited": true}})
	if _, ok := selectPlatformDefault([]map[string]any{flagged}, ruleProject); ok {
		t.Fatal("a rule marked unlimited imposes no limit")
	}
}

func TestRulesTheGatewayDoesNotApplyToAProjectAreNotReported(t *testing.T) {
	for name, data := range map[string]map[string]any{
		"a provider":                    ruleOf(10, map[string]any{"scope": map[string]any{"providers": []any{"openai"}}}),
		"a model":                       ruleOf(10, map[string]any{"scope": map[string]any{"models": []any{"gpt"}}}),
		"an agent":                      ruleOf(10, map[string]any{"scope": map[string]any{"agent_ids": []any{"x"}}}),
		"a person":                      ruleOf(10, map[string]any{"scope": map[string]any{"user_ids": []any{"x"}}}),
		"a team":                        ruleOf(10, map[string]any{"scope": map[string]any{"team_ids": []any{"x"}}}),
		"another project":               ruleOf(10, map[string]any{"scope": map[string]any{"project_ids": []any{otherProj.String()}}}),
		"a bad project id":              ruleOf(10, map[string]any{"scope": map[string]any{"project_ids": []any{"7"}}}),
		"a negative limit":              ruleOf(-1, nil),
		"an unknown period":             ruleOf(10, map[string]any{"budget": map[string]any{"limit_usd": 10, "period": "hourly"}}),
		"an alert over 100":             ruleOf(10, map[string]any{"budget": map[string]any{"limit_usd": 10, "soft_alert_pct": 101}}),
		"a bad fail mode":               ruleOf(10, map[string]any{"budget": map[string]any{"limit_usd": 10, "nats_fail_mode": "maybe"}}),
		"a ceiling of zero":             ruleOf(0, nil),
		"a ceiling under a nano-dollar": ruleOf(1e-12, nil),
	} {
		if got, ok := selectPlatformDefault([]map[string]any{data}, ruleProject); ok {
			t.Errorf("%s: reported %+v, the gateway applies none", name, got)
		}
	}
}

func TestARuleWithAnEmptyListScopeStillSelectsEveryProject(t *testing.T) {
	data := ruleOf(10, map[string]any{"scope": map[string]any{"project_ids": []any{}, "agent_ids": []any{}, "providers": []any{" "}}})
	if got, ok := selectPlatformDefault([]map[string]any{data}, ruleProject); !ok || got.limit != "10" {
		t.Fatalf("default = %+v, %v; want 10", got, ok)
	}
}

// A stored period other than monthly counts as monthly: the gateway counts the
// calendar month and nothing else (ADR-0075, issue 4850).
func TestAStoredNonMonthlyRuleCountsAsMonthly(t *testing.T) {
	for _, period := range []string{"daily", "weekly", "yearly"} {
		data := ruleOf(40, map[string]any{"budget": map[string]any{"limit_usd": 40, "period": period}})
		got, ok := selectPlatformDefault([]map[string]any{data}, ruleProject)
		if !ok || got.limit != "40" {
			t.Fatalf("%s: default = %+v, %v; want 40", period, got, ok)
		}
	}
}

func TestTheRuleReadsTheShapesTheGatewayReads(t *testing.T) {
	flat := map[string]any{"limit_usd": "12.25", "soft_alert_pct": float64(60), "scope": map[string]any{}}
	got, ok := selectPlatformDefault([]map[string]any{flat}, ruleProject)
	if !ok || got.limit != "12.25" || got.softAlertPct != 60 {
		t.Fatalf("flat rule = %+v, %v", got, ok)
	}
}

func numberText(value *json.Number) string {
	if value == nil {
		return "<null>"
	}
	return value.String()
}

func TestTheDefaultCarriesTheFiguresOfARowOfTheProjectsOwn(t *testing.T) {
	for _, tc := range []struct {
		name         string
		spend        string
		limit        string
		softAlertPct int
		remaining    string
		percent      string
		warning      bool
	}{
		{"no spend", "0", "200", 80, "200", "0.00", false},
		{"under the alert", "100", "200", 80, "100", "50.00", false},
		{"at the alert", "160", "200", 80, "40", "80.00", true},
		{"over the limit", "250.5", "200", 80, "0", "125.25", true},
		{"rounded up to the alert", "79.996", "100", 80, "20.004", "80.00", true},
		{"a custom alert", "30", "100", 25, "70", "30.00", true},
		{"cents", "0.1", "0.3", 80, "0.2", "33.33", false},
	} {
		spend := json.Number(tc.spend)
		state := budgetState{Spend: &spend, LimitSource: limitSourceUnlimited, WarningPct: 80}
		applyPlatformDefault(&state, platformDefault{limit: tc.limit, softAlertPct: tc.softAlertPct})
		if state.LimitSource != "governance_default" || numberText(state.EffectiveLimit) != tc.limit ||
			numberText(state.Remaining) != tc.remaining || numberText(state.PercentUsed) != tc.percent ||
			state.WarningActive != tc.warning || state.WarningPct != tc.softAlertPct {
			t.Errorf("%s: %+v (limit %s remaining %s percent %s)", tc.name, state,
				numberText(state.EffectiveLimit), numberText(state.Remaining), numberText(state.PercentUsed))
		}
		// The project authored nothing: its own fields stay as they were.
		if state.MonthlyLimit != nil || state.Enabled {
			t.Errorf("%s: the default must not fill the project's own fields: %+v", tc.name, state)
		}
	}
}
