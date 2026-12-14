package auditexport

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestWithBacklogSumsTheBacklogAndTakesTheLargestLag(t *testing.T) {
	view := withBacklog(AdminSink{Name: "s"}, []SinkStreamBacklog{
		{Stream: StreamAdminAudit, Backlog: 3, LagSeconds: 40},
		{Stream: StreamSecuritySignals, Backlog: 5, LagSeconds: 90},
	})
	if view.Backlog == nil || *view.Backlog != 8 || view.LagSeconds == nil || *view.LagSeconds != 90 {
		t.Fatalf("backlog %v lag %v, want 8 and 90", derefCount(view.Backlog), derefCount(view.LagSeconds))
	}
	if len(view.BacklogStreams) != 2 {
		t.Fatalf("streams = %+v", view.BacklogStreams)
	}
	none := withBacklog(AdminSink{Name: "s"}, nil)
	if none.Backlog != nil || none.LagSeconds != nil || none.BacklogStreams != nil {
		t.Fatalf("no position: %+v", none)
	}
}

// failingQuerier answers every query with an error and counts the calls.
type failingQuerier struct {
	calls    int
	deadline bool
}

func (q *failingQuerier) Query(ctx context.Context, _ string, _ ...any) (pgx.Rows, error) {
	q.calls++
	_, q.deadline = ctx.Deadline()
	return nil, errors.New("canceling statement due to statement timeout")
}

// A failed or slow backlog read leaves the fields null and never fails the
// sink read: the figures are advisory (review of PR 3759).
func TestSinkBacklogsDegradeToNoneWhenTheReadFails(t *testing.T) {
	q := &failingQuerier{}
	got := sinkBacklogs(context.Background(), q, nil, []string{"a", "b"})
	if len(got) != 0 {
		t.Fatalf("a failed read answered %+v, want nothing", got)
	}
	if q.calls != 1 || !q.deadline {
		t.Fatalf("calls %d, bounded %v: want one read with a deadline", q.calls, q.deadline)
	}
}

// A sink read within backlogTTL of the last reuses its answer; a failed read
// is not kept, so the next read tries again.
func TestSinkBacklogsAreKeptForAFewSeconds(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	cache := newBacklogCache(func() time.Time { return now })
	cache.byID["a"] = backlogEntry{at: now, streams: []SinkStreamBacklog{{Stream: StreamAdminAudit, Backlog: 4}}}
	cache.byID["b"] = backlogEntry{at: now} // no position: kept as such

	q := &failingQuerier{}
	got := sinkBacklogs(context.Background(), q, cache, []string{"a", "b"})
	if q.calls != 0 {
		t.Fatalf("fresh entries read the database %d times", q.calls)
	}
	if len(got["a"]) != 1 || got["a"][0].Backlog != 4 || got["b"] != nil {
		t.Fatalf("cached answer = %+v", got)
	}

	now = now.Add(backlogTTL)
	got = sinkBacklogs(context.Background(), q, cache, []string{"a", "b"})
	if q.calls != 1 || len(got) != 0 {
		t.Fatalf("stale entries: calls %d answer %+v, want one read and nothing", q.calls, got)
	}
	_ = sinkBacklogs(context.Background(), q, cache, []string{"a"})
	if q.calls != 2 {
		t.Fatalf("a failed read was kept: calls %d", q.calls)
	}
}
