package auditexport

// The lag and backlog of a sink on the admin read (issue 3634): a sink
// behind the head reports its backlog and lag, a sink at the head reports 0,
// and a sink with no position yet reports neither. Runs when
// ELITEA_TEST_DATABASE_URL is set.

import (
	"context"
	"testing"
	"time"
)

func TestSinkReadReportsLagAndBacklogPerSink(t *testing.T) {
	h := newSinkStoreHarness(t, nil)
	ctx := context.Background()
	// A sink with no position: listed with null lag and backlog.
	idle, err := h.svc.Create(ctx, webhookInput("backlog_idle", "https://siem.acme.example/in"), h.actor())
	if err != nil {
		t.Fatal(err)
	}

	insertAudit(t, h.pool, 3, time.Hour)
	fast, slow := &flakySink{name: "otlp"}, &flakySink{name: "webhook", down: true}
	relay := newRelay(t, h.pool, fast, func(c *AuditEventsConfig) { c.Sinks = []Sink{fast, slow}; c.FromBeginning = true })
	_, _ = relay.Drain(ctx)
	if got := len(fast.refs()); got < 3 {
		t.Fatalf("the fast sink got %d events, want at least 3", got)
	}

	sinks, err := h.svc.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]AdminSink{}
	for _, s := range sinks {
		byName[s.Name] = s
	}

	atHead := byName["otlp"]
	if atHead.Backlog == nil || *atHead.Backlog != 0 || atHead.LagSeconds == nil || *atHead.LagSeconds != 0 {
		t.Fatalf("sink at the head: backlog %v lag %v, want 0 and 0", derefCount(atHead.Backlog), derefCount(atHead.LagSeconds))
	}

	behind := byName["webhook"]
	if behind.Backlog == nil || *behind.Backlog < 3 {
		t.Fatalf("sink behind the head: backlog %v, want at least the 3 rows it did not take", derefCount(behind.Backlog))
	}
	// The lag is the age of the oldest event waiting: the rows written an
	// hour ago, or the events of the switch that the catalogue starts with,
	// whichever is older.
	var oldest int64
	if err := h.pool.QueryRow(ctx, `SELECT extract(epoch FROM clock_timestamp() - min(timestamp))::bigint FROM centry.audit_events`).Scan(&oldest); err != nil {
		t.Fatal(err)
	}
	if behind.LagSeconds == nil || *behind.LagSeconds < oldest-60 || *behind.LagSeconds < int64(time.Hour/time.Second)-60 && oldest >= int64(time.Hour/time.Second) {
		t.Fatalf("sink behind the head: lag %v s, want the age of the oldest event waiting (%d s)", derefCount(behind.LagSeconds), oldest)
	}
	if len(behind.BacklogStreams) == 0 || behind.BacklogStreams[0].Stream != StreamAdminAudit {
		t.Fatalf("per-stream detail = %+v, want the admin_audit stream", behind.BacklogStreams)
	}

	if s := byName[idle.Name]; s.Backlog != nil || s.LagSeconds != nil || len(s.BacklogStreams) != 0 {
		t.Fatalf("sink with no position: backlog %v lag %v streams %v, want none", derefCount(s.Backlog), derefCount(s.LagSeconds), s.BacklogStreams)
	}

	// The single read says the same.
	one, err := h.svc.Get(ctx, behind.ID)
	if err != nil {
		t.Fatal(err)
	}
	if one.Backlog == nil || *one.Backlog != *behind.Backlog {
		t.Fatalf("Get backlog %v, List %v", derefCount(one.Backlog), *behind.Backlog)
	}
}

func derefCount(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

// A row whose transaction is still open, or that committed after the oldest
// open transaction began, is not yet exportable (the relays' xmin bound): it
// is neither waiting nor the head, so a sink at the head reports 0 until the
// bound passes it (review of PR 3759).
func TestSinkBacklogCountsOnlyRowsTheRelayMayExport(t *testing.T) {
	h := newSinkStoreHarness(t, nil)
	ctx := context.Background()
	insertAudit(t, h.pool, 2, time.Minute)
	sink := &flakySink{name: "otlp"}
	relay := newRelay(t, h.pool, sink, func(c *AuditEventsConfig) { c.FromBeginning = true })
	_, _ = relay.Drain(ctx)

	// Hold the bound back: a transaction with a txid, left open.
	hold, err := h.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Rollback(ctx) }()
	if _, err := hold.Exec(ctx, `SELECT txid_current()`); err != nil {
		t.Fatal(err)
	}
	insertAuditRows(t, h.pool, 3, 0)

	h.svc.backlogs = nil // read the database on every read
	held := sinkByName(t, h, "otlp")
	if held.Backlog == nil || *held.Backlog != 0 || held.LagSeconds == nil || *held.LagSeconds != 0 {
		t.Fatalf("rows behind the bound: backlog %v lag %v, want 0 and 0", derefCount(held.Backlog), derefCount(held.LagSeconds))
	}

	if err := hold.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	awaitExportable(t, h.pool)
	freed := sinkByName(t, h, "otlp")
	if freed.Backlog == nil || *freed.Backlog < 3 {
		t.Fatalf("rows past the bound: backlog %v, want at least 3", derefCount(freed.Backlog))
	}
}

func sinkByName(t *testing.T, h *sinkStoreHarness, name string) AdminSink {
	t.Helper()
	sinks, err := h.svc.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sinks {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("no sink %q in %d", name, len(sinks))
	return AdminSink{}
}
