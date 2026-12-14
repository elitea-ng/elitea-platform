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
	// The rows were written an hour ago: the oldest one waiting is at least
	// that old.
	if behind.LagSeconds == nil || *behind.LagSeconds < int64(time.Hour/time.Second)-60 {
		t.Fatalf("sink behind the head: lag %v s, want about an hour", derefCount(behind.LagSeconds))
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
