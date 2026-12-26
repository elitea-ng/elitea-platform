package toolkittargetreport_test

// The report over a real database (#4595): the toolkits with no list come from
// the tenant table, the calls from the step records, the targets from the
// index registry. Skips with no ELITEA_TEST_DATABASE_URL, like every
// _postgres_integration_test.go here.

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkittargetreport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

func TestTheReportReadsToolkitsCallsAndIndexTargets(t *testing.T) {
	database := dbtest.New(t)
	project := dbtest.DefaultProject
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	now := time.Now().UTC()

	noList := database.SeedToolkit(t, project, dbtest.ToolkitSeed{Name: "no list", Type: "github",
		Settings: json.RawMessage(`{"repository": "acme/widgets"}`)})
	database.SeedToolkit(t, project, dbtest.ToolkitSeed{Name: "has list", Type: "github",
		Settings: json.RawMessage(`{"allowed_targets": ["acme/widgets"]}`)})
	database.SeedToolkit(t, project, dbtest.ToolkitSeed{Name: "other family", Type: "jira"})

	insertStep := func(seq int, toolkitID string, at time.Time) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `
INSERT INTO elitea_runtime.run_steps (run_id, seq, step_id, generation, project_guid, kind, actor, name, toolkit_id,
    started_at, ended_at, prev_hash, hash)
VALUES ('report-run', $1, gen_random_uuid(), 1, $2::uuid, 'tool_call', 'user:x', 'create_file', $3, $4, $4,
    decode(repeat('00', 32), 'hex'), decode(repeat('11', 32), 'hex'))`, seq, project.String(), toolkitID, at); err != nil {
			t.Fatal(err)
		}
	}
	insertStep(1, noList.String(), now.Add(-time.Hour))
	insertStep(2, noList.String(), now.Add(-48*time.Hour))
	// Older than the window: not counted.
	insertStep(3, noList.String(), now.AddDate(0, 0, -45))

	if _, err := database.Pool.Exec(ctx, `
INSERT INTO elitea_runtime.index_registry (project_id, toolkit_id, name, state, target, target_branch)
VALUES ($1::uuid, $2::uuid, 'code', 'completed', 'acme/widgets', 'main')`, project.String(), noList.String()); err != nil {
		t.Fatal(err)
	}

	report, err := toolkittargetreport.Build(ctx, toolkittargetreport.Postgres{Pool: database.Pool}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Toolkits) != 1 {
		t.Fatalf("toolkits = %+v, want only the one with no list", report.Toolkits)
	}
	row := report.Toolkits[0]
	if row.ToolkitID != noList.String() || row.Calls != 2 || row.CallsWithoutRecordedTarget != 2 {
		t.Fatalf("row = %+v", row)
	}
	if len(row.Targets) != 1 || row.Targets[0].Value != "acme/widgets" || row.Targets[0].Branch != "main" ||
		row.Targets[0].Source != toolkittargetreport.SourceIndexRegistry {
		t.Fatalf("targets = %+v", row.Targets)
	}
}
