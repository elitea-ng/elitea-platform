package budgets

// The platform default limit.
//
// A project with no row in gateway.project_budget is not unlimited when an
// operator authored a platform budget: the gateway then applies the narrowest
// enabled `budget` rule of gateway.governance_config that selects the project
// (services/elitea-llm-gateway/internal/policy: Snapshot.DefaultBudget, read by
// governance.CheckBudget when the project has no row). The reads of this package
// report that limit with `limit_source: "governance_default"`, so a person who
// sees a refusal can find where the limit came from.
//
// The selection below is a transcription of the gateway's, because the two must
// answer alike. Both read the rules, so they answer alike up to the gateway's
// refresh of its rules (every 30 seconds by default): for that long after an
// operator changes a rule, the gateway still enforces the earlier one. The
// shared table of cases (testdata/governance/default_budget_cases.json) is read
// by the gateway's tests and by this package's, and a change to it starts both
// suites. What the selection keeps:
//
//   - rows are read in the gateway's order (section, type, name), and among
//     rows that select the project the first with the most constrained scope
//     wins, so a rule for the project beats a rule for every project and an
//     unlimited rule beats a limited one of the same width;
//   - a rule scoped to a provider, a model, an agent, a person or a team does
//     not select a project on its own, and a rule the gateway rejects (an
//     unreadable scope or a value it does not accept) is not read at all;
//   - a rule without a ceiling, an unlimited one and a ceiling that rounds to
//     zero nano-USD impose no limit;
//   - a stored period other than monthly counts as monthly: the gateway counts
//     the calendar month and nothing else;
//   - the limit is the project's own, never a member's: members are bounded
//     together by the project's counter (ADR-0075, issue 4850), so the member
//     reads of this package do not report it.

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// limitSourceGovernanceDefault says the enforced limit is the platform default
// budget, not a limit of the project's own (issue 4903).
const limitSourceGovernanceDefault = "governance_default"

// The same bounds as the gateway's compile step. The shared table of cases
// (testdata/governance/default_budget_cases.json), which the gateway's own
// tests read too, is what keeps the two alike.
const (
	maxScopeIDs         = 100
	defaultSoftAlertPct = 80
	nanoPerUSD          = 1_000_000_000
)

// governanceBudgetRowsSQL reads the rules in the order the gateway reads them
// (policy.selectEnabled: ORDER BY section, type, name), narrowed to the type
// this file reads.
const governanceBudgetRowsSQL = `
SELECT data
FROM gateway.governance_config
WHERE enabled = true AND type = 'budget'
ORDER BY section, type, name`

// platformDefault is the limit the gateway applies to a project that has none.
type platformDefault struct {
	// limit is the ceiling in USD, as a plain decimal.
	limit string
	// softAlertPct is the percentage at which the gateway warns.
	softAlertPct int
	// failMode is the rule's own fail mode, as the gateway applies it; empty
	// leaves the platform baseline.
	failMode string
}

// platformBudgetRules reads the platform's budget rules once, for a request
// that answers for one project or for a page of them.
func (h *Handler) platformBudgetRules(ctx context.Context) ([]map[string]any, error) {
	rows, err := h.pool.Query(ctx, governanceBudgetRowsSQL)
	if err != nil {
		return nil, fmt.Errorf("budgets: read the platform budget rules: %w", err)
	}
	defer rows.Close()
	var rules []map[string]any
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, fmt.Errorf("budgets: scan a platform budget rule: %w", err)
		}
		rules = append(rules, decodeBudgetRule(raw))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("budgets: read the platform budget rules: %w", err)
	}
	return rules, nil
}

// decodeBudgetRule reads a rule's data as the gateway's store does
// (policy.Store.Load): data that is not an object is no data. The gateway then
// reads it as an empty rule, which is a rule for every project with no ceiling,
// and that rule counts like any other (it can stand in front of a later one),
// so it is kept here and not skipped.
func decodeBudgetRule(raw []byte) map[string]any {
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil
	}
	return data
}

// budgetRule is one rule the gateway would keep, reduced to what the choice of
// a project's limit reads.
type budgetRule struct {
	projects     []objectids.ProjectID
	unlimited    bool
	limitUSD     float64
	hasLimit     bool
	softAlertPct int
	failMode     string
}

// selectPlatformDefault answers the limit the gateway applies to projectID when
// the project has no row of its own; ok is false when it applies none.
func selectPlatformDefault(rules []map[string]any, projectID objectids.ProjectID) (platformDefault, bool) {
	var (
		best     budgetRule
		bestSpec = -1
	)
	for _, data := range rules {
		rule, readable := readBudgetRule(data)
		if !readable || !rule.selects(projectID) {
			continue
		}
		if spec := rule.specificity(); spec > bestSpec {
			best, bestSpec = rule, spec
		}
	}
	if bestSpec < 0 || best.unlimited || !best.hasLimit {
		return platformDefault{}, false
	}
	// The gateway's LimitNanoUSD, and the `limitNano > 0` of its store.
	if best.limitUSD < 0 || math.IsNaN(best.limitUSD) || math.IsInf(best.limitUSD, 0) {
		return platformDefault{}, false
	}
	nano := best.limitUSD * nanoPerUSD
	if nano > math.MaxInt64 || math.Round(nano) <= 0 {
		return platformDefault{}, false
	}
	return platformDefault{
		limit:        strconv.FormatFloat(best.limitUSD, 'f', -1, 64),
		softAlertPct: best.softAlertPct,
		failMode:     best.failMode,
	}, true
}

func (r budgetRule) specificity() int {
	if len(r.projects) > 0 {
		return 1
	}
	return 0
}

func (r budgetRule) selects(projectID objectids.ProjectID) bool {
	if len(r.projects) == 0 {
		return true
	}
	for _, id := range r.projects {
		if id == projectID {
			return true
		}
	}
	return false
}

// readBudgetRule is the gateway's parseScope and parseBudget for the rules that
// can select a project; readable is false for a rule it rejects or never
// matches to a bare project.
func readBudgetRule(data map[string]any) (rule budgetRule, readable bool) {
	scope := subMap(data, "scope")
	if len(scope) == 0 {
		scope = data
	}
	// A rule for agents, people or teams is not a project's default: the
	// gateway rejects the first two on a budget and cannot evaluate the third.
	for _, key := range []string{"agent_ids", "user_ids", "team_ids"} {
		if value, present := scope[key]; present && value != nil {
			if list, isList := value.([]any); !isList || len(list) > 0 {
				return budgetRule{}, false
			}
		}
	}
	projects, ok := projectScope(scope)
	if !ok {
		return budgetRule{}, false
	}
	// A provider or model scope never matches a request whose provider is not
	// yet resolved, which is the state the budget check runs in.
	if len(nonBlankStrings(scope, "providers")) > 0 || len(nonBlankStrings(scope, "models")) > 0 {
		return budgetRule{}, false
	}

	fields := subMap(data, "budget")
	if len(fields) == 0 {
		fields = data
	}
	rule = budgetRule{projects: projects, unlimited: boolValue(fields, "is_unlimited")}
	if value, present := floatValue(fields, "limit_usd"); present {
		if value < 0 {
			return budgetRule{}, false
		}
		rule.limitUSD, rule.hasLimit = value, true
	}
	switch stringValue(fields, "period") {
	case "", "daily", "weekly", "monthly", "yearly":
	default:
		return budgetRule{}, false
	}
	rule.softAlertPct = defaultSoftAlertPct
	if value, present := floatValue(fields, "soft_alert_pct"); present && int(value) != 0 {
		rule.softAlertPct = int(value)
	}
	if rule.softAlertPct < 1 || rule.softAlertPct > 100 {
		return budgetRule{}, false
	}
	rule.failMode = stringValue(fields, "nats_fail_mode")
	switch rule.failMode {
	case "", "tiered_hybrid", "fail_open", "fail_closed":
	default:
		return budgetRule{}, false
	}
	// A rule with no ceiling is unlimited whatever its flag says.
	if !rule.unlimited && !rule.hasLimit {
		rule.unlimited = true
	}
	return rule, true
}

func projectScope(scope map[string]any) ([]objectids.ProjectID, bool) {
	value, present := scope["project_ids"]
	if !present || value == nil {
		return nil, true
	}
	list, isList := value.([]any)
	if !isList || len(list) > maxScopeIDs {
		return nil, false
	}
	ids := make([]objectids.ProjectID, 0, len(list))
	for _, entry := range list {
		text, isText := entry.(string)
		id, err := objectids.ParseProjectID(text)
		if !isText || err != nil || !id.Valid() {
			return nil, false
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, true
	}
	return ids, true
}

func subMap(data map[string]any, key string) map[string]any {
	if nested, ok := data[key].(map[string]any); ok {
		return nested
	}
	return map[string]any{}
}

func stringValue(data map[string]any, key string) string {
	text, _ := data[key].(string)
	return text
}

func boolValue(data map[string]any, key string) bool {
	flag, _ := data[key].(bool)
	return flag
}

func nonBlankStrings(data map[string]any, key string) []string {
	list, _ := data[key].([]any)
	var out []string
	for _, entry := range list {
		if text, ok := entry.(string); ok && strings.TrimSpace(text) != "" {
			out = append(out, strings.TrimSpace(text))
		}
	}
	return out
}

// floatValue coerces the shapes the gateway accepts for a number: a JSON
// number, or text a form sent.
func floatValue(data map[string]any, key string) (float64, bool) {
	switch number := data[key].(type) {
	case float64:
		return number, true
	case float32:
		return float64(number), true
	case int:
		return float64(number), true
	case int64:
		return float64(number), true
	case json.Number:
		value, err := number.Float64()
		return value, err == nil
	case string:
		value, err := strconv.ParseFloat(strings.TrimSpace(number), 64)
		return value, err == nil
	}
	return 0, false
}

// applyPlatformDefault makes state report the platform default as the project's
// enforced limit. The project's own authored fields (monthly_limit, enabled)
// stay as they are: it has no row, so it authored none. The derived figures
// are computed as PostgreSQL computes them for a row of its own, from the spend
// the state already holds.
func applyPlatformDefault(state *budgetState, limit platformDefault) {
	ceiling, ok := new(big.Rat).SetString(limit.limit)
	if !ok || ceiling.Sign() <= 0 {
		return
	}
	spend := new(big.Rat)
	if state.Spend != nil {
		if parsed, ok := new(big.Rat).SetString(state.Spend.String()); ok {
			spend = parsed
		}
	}
	remaining := new(big.Rat).Sub(ceiling, spend)
	if remaining.Sign() < 0 {
		remaining.SetInt64(0)
	}
	// round(spend / limit * 100, 2): half away from zero, two decimals.
	percentCents := new(big.Rat).Mul(new(big.Rat).Quo(spend, ceiling), big.NewRat(10000, 1))
	cents := roundHalfUp(percentCents)

	effective := json.Number(limit.limit)
	left := json.Number(trimDecimal(remaining))
	used := json.Number(fmt.Sprintf("%d.%02d", cents/100, cents%100))
	state.EffectiveLimit = &effective
	state.LimitSource = limitSourceGovernanceDefault
	state.WarningPct = limit.softAlertPct
	state.Remaining = &left
	state.PercentUsed = &used
	state.WarningActive = cents >= int64(limit.softAlertPct)*100
}

// roundHalfUp rounds a non-negative rational to the nearest integer, halves up.
func roundHalfUp(value *big.Rat) int64 {
	shifted := new(big.Rat).Add(value, big.NewRat(1, 2))
	return new(big.Int).Quo(shifted.Num(), shifted.Denom()).Int64()
}

// trimDecimal writes a non-negative rational as a plain decimal with at most
// nine fractional digits (the gateway counts nano-USD) and no trailing zeros.
func trimDecimal(value *big.Rat) string {
	text := value.FloatString(9)
	if strings.Contains(text, ".") {
		text = strings.TrimRight(text, "0")
		text = strings.TrimSuffix(text, ".")
	}
	return text
}
