package repos

import (
	"context"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

// A snapshot row that the upgrade kept names its project by number inside the
// stored descriptor. The sweep drops it and goes on; a row whose descriptor is
// broken in any other way still stops the claim.
func TestClaimExpiredDropsASnapshotMadeBeforeTheSwitch(t *testing.T) {
	db := dbtest.New(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	// The row stands alone: its compile receipt is not part of this test.
	if _, err := conn.Exec(ctx, `SET session_replication_role = replica`); err != nil {
		t.Skip("the session cannot skip the foreign keys:", err)
	}
	insert := func(key byte, descriptor string) {
		t.Helper()
		_, err := conn.Exec(ctx, `
INSERT INTO elitea_runtime.rust_compiled_snapshots
 (tenant_id, project_id, snapshot_key, descriptor_root, descriptor_json, content_bytes, compilation_job_key,
  compilation_request_digest, compilation_runtime_id, compilation_lease_epoch, state, created_at, expires_at)
VALUES ('tenant', $1, $2, $2, $3, 10, $2, $2, 'runtime', 1, 'publishing', now() - interval '2 hours', now() - interval '1 hour')`,
			objectids.ProjectIDFromTestNumber(1), repeat32(key), []byte(descriptor))
		if err != nil {
			t.Fatal(err)
		}
	}
	count := func() (n int) {
		t.Helper()
		if err := conn.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.rust_compiled_snapshots`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	r, err := NewCompiledSnapshotsRepository(db.Pool, compiledPGQuota())
	if err != nil {
		t.Fatal(err)
	}

	insert(1, `{"revision":1,"binding":{"project_id":31}}`)
	rows, err := r.ClaimExpired(ctx, "sweeper", 10, time.Minute)
	if err != nil || len(rows) != 0 || count() != 0 {
		t.Fatalf("old-form row: rows %d, err %v, left %d", len(rows), err, count())
	}

	insert(2, `not json at all`)
	if _, err := r.ClaimExpired(ctx, "sweeper", 10, time.Minute); err == nil || count() != 1 {
		t.Fatalf("a broken row must still stop the claim: err %v, left %d", err, count())
	}
}

func repeat32(b byte) []byte {
	out := make([]byte, 32)
	for i := range out {
		out[i] = b
	}
	return out
}
