package budgets

// The default budget of a project that has no budget row of its own, read from
// the one table of cases that the gateway's tests read too
// (testdata/governance/default_budget_cases.json). This API reports the limit
// the gateway enforces, so the two suites must give the same answers; a change
// to the table starts both (scripts/ci/tier-paths.json).

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

type sharedDefaultBudgetCase struct {
	Name    string `json:"name"`
	Project string `json:"project"`
	Rows    []struct {
		Type    string          `json:"type"`
		Enabled bool            `json:"enabled"`
		Data    json.RawMessage `json:"data"`
	} `json:"rows"`
	Want struct {
		OK           bool    `json:"ok"`
		LimitUSD     float64 `json:"limit_usd"`
		LimitNano    int64   `json:"limit_nano"`
		SoftAlertPct int     `json:"soft_alert_pct"`
		NATSFailMode string  `json:"nats_fail_mode"`
	} `json:"want"`
}

func TestDefaultBudgetFollowsTheSharedCases(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", "..", "testdata", "governance", "default_budget_cases.json"))
	if err != nil {
		t.Fatalf("read the table of cases: %v", err)
	}
	var table struct {
		Cases []sharedDefaultBudgetCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &table); err != nil {
		t.Fatalf("decode the table of cases: %v", err)
	}
	if len(table.Cases) < 50 {
		t.Fatalf("the table holds %d cases; it was trimmed", len(table.Cases))
	}
	for _, c := range table.Cases {
		t.Run(c.Name, func(t *testing.T) {
			// What platformBudgetRules reads: the enabled budget rules, in order.
			var rules []map[string]any
			for _, r := range c.Rows {
				if r.Enabled && r.Type == "budget" {
					rules = append(rules, decodeBudgetRule(r.Data))
				}
			}
			project, err := objectids.ParseProjectID(c.Project)
			if err != nil {
				t.Fatalf("project %q: %v", c.Project, err)
			}
			got, ok := selectPlatformDefault(rules, project)
			if ok != c.Want.OK {
				t.Fatalf("a limit applies = %v, want %v (%+v)", ok, c.Want.OK, got)
			}
			if !ok {
				return
			}
			limit, err := strconv.ParseFloat(got.limit, 64)
			if err != nil {
				t.Fatalf("limit %q: %v", got.limit, err)
			}
			if limit != c.Want.LimitUSD || int64(math.Round(limit*nanoPerUSD)) != c.Want.LimitNano ||
				got.softAlertPct != c.Want.SoftAlertPct || got.failMode != c.Want.NATSFailMode {
				t.Fatalf("limit %v, alert %d, fail mode %q; want %+v", limit, got.softAlertPct, got.failMode, c.Want)
			}
		})
	}
}
