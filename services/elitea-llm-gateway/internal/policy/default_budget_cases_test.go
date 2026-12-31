package policy

// The default budget of a project that has no budget row of its own, read from
// the one table of cases that elitea-main reads too
// (testdata/governance/default_budget_cases.json). The Budgets API reports the
// limit this gateway enforces, so the two suites must give the same answers; a
// change to the table starts both (scripts/ci/tier-paths.json).

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

type defaultBudgetCase struct {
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
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "testdata", "governance", "default_budget_cases.json"))
	if err != nil {
		t.Fatalf("read the table of cases: %v", err)
	}
	var table struct {
		Cases []defaultBudgetCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &table); err != nil {
		t.Fatalf("decode the table of cases: %v", err)
	}
	if len(table.Cases) < 50 {
		t.Fatalf("the table holds %d cases; it was trimmed", len(table.Cases))
	}
	for _, c := range table.Cases {
		t.Run(c.Name, func(t *testing.T) {
			rows := make([]Row, 0, len(c.Rows))
			for i, r := range c.Rows {
				// As Store.Load reads it: data that is not an object is no data.
				var data map[string]any
				if err := json.Unmarshal(r.Data, &data); err != nil {
					data = nil
				}
				rows = append(rows, Row{
					ID: fmt.Sprintf("r%02d", i), Type: r.Type, Section: "governance",
					Name: fmt.Sprintf("r%02d", i), Data: data, Enabled: r.Enabled,
				})
			}
			project, err := objectids.ParseProjectID(c.Project)
			if err != nil {
				t.Fatalf("project %q: %v", c.Project, err)
			}
			def, ok := Compile(rows, time.Time{}).DefaultBudget(project)
			var nano int64
			if ok {
				nano, ok = def.LimitNanoUSD()
			}
			// governance.CheckBudget applies a default only above zero.
			ok = ok && nano > 0
			if ok != c.Want.OK {
				t.Fatalf("a limit applies = %v, want %v (%+v)", ok, c.Want.OK, def)
			}
			if !ok {
				return
			}
			if *def.LimitUSD != c.Want.LimitUSD || nano != c.Want.LimitNano ||
				def.SoftAlertPct != c.Want.SoftAlertPct || def.NATSFailMode != c.Want.NATSFailMode {
				t.Fatalf("limit %v (%d nano), alert %d, fail mode %q; want %+v",
					*def.LimitUSD, nano, def.SoftAlertPct, def.NATSFailMode, c.Want)
			}
		})
	}
}
