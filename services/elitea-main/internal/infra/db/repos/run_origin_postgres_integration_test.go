package repos

// The origin of a run (ADR-0069 decision 14.3, #4558) against a REAL migrated
// database. It SKIPS without ELITEA_TEST_DATABASE_URL. The answer is the stored
// execution's trigger origin, so a test that sets it by hand and reads it back
// proves where the flag comes from.

import (
	"context"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func TestPostgresRunOriginReadsTheStoredExecution(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx := context.Background()
	project := objectids.ProjectIDFromTestNumber(9)
	for _, run := range []struct{ execution, origin string }{
		{"exec-origin-webhook-root", "webhook"},
		{"exec-origin-webhook-child", "manual"},
		{"exec-origin-person", "manual"},
		{"exec-origin-schedule", "schedule"},
	} {
		seedEgressExecution(t, pool, run.execution, project, objectids.ApplicationID{})
		if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.execution_jobs SET trigger_origin = $2 WHERE execution_id = $1`, run.execution, run.origin); err != nil {
			t.Fatal(err)
		}
	}
	reader, err := NewRunOriginReader(pool)
	if err != nil {
		t.Fatal(err)
	}
	for name, test := range map[string]struct {
		execution, root string
		want            bool
	}{
		"the run of a webhook":                   {"exec-origin-webhook-root", "exec-origin-webhook-root", true},
		"a child follows the record of its root": {"exec-origin-webhook-child", "exec-origin-webhook-root", true},
		"a person's run":                         {"exec-origin-person", "exec-origin-person", false},
		"a schedule's run":                       {"exec-origin-schedule", "", false},
		"an execution with no job":               {"exec-origin-absent", "", false},
	} {
		got, err := reader.WebhookRun(ctx, test.execution, test.root)
		if err != nil || got != test.want {
			t.Errorf("%s: webhook = %v, err = %v; want %v", name, got, err, test.want)
		}
	}
	if _, err := NewRunOriginReader(nil); err == nil {
		t.Error("want an error without a database")
	}
}
