package auditretention

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// appendOnlyMigrationPath is elitea-main's migration that moves the batch
// into an owner function (issue 3486), applied for real as the other
// migrations of this package's tests are.
const appendOnlyMigrationPath = "../../../elitea-main/migrations/shared/0381_audit_tables_append_only.sql"

// TestTheOwnerFunctionPrunesTheChainAsThePassDid: with shared 0381 a pass
// sends no statement of its own; the function deletes the same rows, the
// chain still as a prefix, and the chain still verifies.
func TestTheOwnerFunctionPrunesTheChainAsThePassDid(t *testing.T) {
	t.Parallel()

	pool := newAuditPool(t)
	now := time.Now().UTC()
	day := 24 * time.Hour
	insertAuditRow(t, pool, now.Add(-90*day), "before the chain", "chain")
	applyMainMigration(t, pool, auditExportMigrationPath)
	applyMainMigration(t, pool, auditChainMigrationPath)
	for _, row := range []struct {
		action string
		age    time.Duration
	}{
		{"seq 1, expired", 60 * day},
		{"seq 2, inside the window", 10 * day},
		{"seq 3, expired behind seq 2", 40 * day},
	} {
		insertAuditRow(t, pool, now.Add(-row.age), row.action, "chain")
	}
	applyMainMigration(t, pool, appendOnlyMigrationPath)

	store := &countingStore{Store: pool}
	sweeper := newTestSweeper(t, store, openGate, Config{RetentionDays: 30, BatchSize: 100, MaxBatchesPerPass: 10}, now)
	stats, err := sweeper.Sweep(context.Background())
	if err != nil || stats.Deleted != 2 || !stats.Drained {
		t.Fatalf("pass: stats=%+v err=%v; want 2 deleted and drained", stats, err)
	}
	if store.execs != 0 {
		t.Fatalf("the pass sent %d statements of its own; want none", store.execs)
	}
	surviving := survivingActions(t, pool)
	if len(surviving) != 2 || !surviving["seq 2, inside the window"] || !surviving["seq 3, expired behind seq 2"] {
		t.Fatalf("surviving = %v", surviving)
	}
	if pruned, last := assertChainVerifies(t, pool); pruned != 1 || last != 3 {
		t.Fatalf("after the pass: pruned %d, head %d; want 1 and 3", pruned, last)
	}
}

// countingStore counts the statements a pass sends through Exec.
type countingStore struct {
	Store
	execs int
}

func (s *countingStore) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	s.execs++
	return s.Store.Exec(ctx, sql, args...)
}
