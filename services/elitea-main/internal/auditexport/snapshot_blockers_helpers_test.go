package auditexport

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// exportableWait bounds awaitExportable.
const exportableWait = 20 * time.Second

// awaitExportable waits (real time, at most exportableWait) until every row
// committed before the call is exportable: a table relay reads a row only
// when its export_txid is below the snapshot xmin, so no transaction older
// than the row is still open on the server (selectRowsSQL). In CI other
// packages share the server, and their open transactions hold a new row
// back for a while; a relay pass then finds nothing and the test measures
// the server instead of the export. It takes a new transaction id, which is
// above the export_txid of every row already committed, and waits until the
// snapshot xmin passes it. Every helper that inserts rows a relay then reads
// calls it. On the bound the failure names the backends that hold it back.
func awaitExportable(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	var mark int64
	if err := pool.QueryRow(ctx, `SELECT pg_current_xact_id()::text::bigint`).Scan(&mark); err != nil {
		t.Fatalf("take a transaction id: %v", err)
	}
	deadline := time.Now().Add(exportableWait)
	for {
		var xmin int64
		if err := pool.QueryRow(ctx, `SELECT pg_snapshot_xmin(pg_current_snapshot())::text::bigint`).Scan(&xmin); err != nil {
			t.Fatalf("read the snapshot xmin: %v", err)
		}
		if xmin > mark {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the rows of this test are not exportable after %s: %s", exportableWait, snapshotBlockers(pool))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// blockersSQL lists the other backends whose open transaction holds the
// snapshot xmin back: the oldest first.
const blockersSQL = `
SELECT pid, coalesce(application_name, ''), coalesce(state, ''),
       coalesce(extract(epoch FROM clock_timestamp() - xact_start), 0)::float8,
       coalesce(query, '')
  FROM pg_stat_activity
 WHERE pid <> pg_backend_pid()
   AND (backend_xid IS NOT NULL OR backend_xmin IS NOT NULL)
   AND (backend_xid::text::bigint <= pg_snapshot_xmin(pg_current_snapshot())::text::bigint
        OR backend_xmin::text::bigint <= pg_snapshot_xmin(pg_current_snapshot())::text::bigint)
 ORDER BY xact_start NULLS LAST`

// snapshotBlockers names the backends that hold the snapshot xmin back.
func snapshotBlockers(pool *pgxpool.Pool) string {
	rows, err := pool.Query(context.Background(), blockersSQL)
	if err != nil {
		return "the blockers could not be read: " + err.Error()
	}
	blockers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (snapshotBlocker, error) {
		var b snapshotBlocker
		var age float64
		err := row.Scan(&b.PID, &b.Application, &b.State, &age, &b.Query)
		b.XactAge = time.Duration(age * float64(time.Second))
		return b, err
	})
	if err != nil {
		return "the blockers could not be read: " + err.Error()
	}
	return describeBlockers(blockers)
}

// snapshotBlocker is a backend whose open transaction holds the snapshot
// xmin back, so a newer row is not exportable yet.
type snapshotBlocker struct {
	PID         int32
	Application string
	State       string
	XactAge     time.Duration
	Query       string
}

// blockerQueryLimit bounds the query text a blocker shows.
const blockerQueryLimit = 200

// describeBlockers is the failure text of a visibility wait that timed out:
// each backend that holds the snapshot back, the oldest first.
func describeBlockers(blockers []snapshotBlocker) string {
	if len(blockers) == 0 {
		return "no other backend holds the snapshot xmin back now (it was released at the bound)"
	}
	parts := make([]string, 0, len(blockers))
	for _, b := range blockers {
		q := strings.Join(strings.Fields(b.Query), " ")
		if r := []rune(q); len(r) > blockerQueryLimit {
			q = string(r[:blockerQueryLimit]) + "..."
		}
		parts = append(parts, fmt.Sprintf("pid %d application %q state %q transaction open %s query %q",
			b.PID, b.Application, b.State, b.XactAge.Round(time.Millisecond), q))
	}
	return "the snapshot xmin is held back by: " + strings.Join(parts, "; ")
}
