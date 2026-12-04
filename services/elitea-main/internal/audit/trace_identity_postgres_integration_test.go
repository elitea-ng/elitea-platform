package audit

// The trace identity trigger of shared 0300 (ADR-0058 E10.1, issue 2473)
// against a real PostgreSQL, in the convention of
// chain_postgres_integration_test.go (same TestMain and template). Runs when
// ELITEA_TEST_DATABASE_URL is set; skips otherwise.

import (
	"context"
	"io"
	"log/slog"
	"testing"
)

// A raw INSERT that sets no ids, in the shape of the browser session relay
// (internal/auth/browsersession/lifecycle.go: INSERT ... SELECT, several rows
// per statement), is stored with a trace id and a span id per row, and the
// chain, which hashes trace_id and span_id, verifies. A row stored before the
// trigger existed (trigger off) keeps NULL and still verifies. Ids the Go
// recorder set are kept.
func TestTheTriggerGivesARawInsertATraceIdentityAndTheChainVerifies(t *testing.T) {
	pool := newChainPool(t, 4)
	ctx := context.Background()

	// Before the change: chained, no trace id.
	if _, err := pool.Exec(ctx, `
ALTER TABLE centry.audit_events DISABLE TRIGGER audit_events_trace_identity;
INSERT INTO centry.audit_events (timestamp, event_type, action, is_error) VALUES (now() - interval '1 day', 'session', 'session.start', false);
ALTER TABLE centry.audit_events ENABLE TRIGGER audit_events_trace_identity`); err != nil {
		t.Fatal(err)
	}

	if _, err := pool.Exec(ctx, `
INSERT INTO centry.audit_events
    (timestamp, user_id, user_email, project_id, event_type, action,
     is_error, duration_ms, entity_type, entity_id, entity_name)
SELECT clock_timestamp() - make_interval(secs => n), 7, 'user@example.com', NULL, 'session', 'session.start',
       FALSE, 0, 'browser_session', n, 'provider=oidc'
  FROM generate_series(1, 3) AS n ORDER BY n`); err != nil {
		t.Fatalf("raw insert: %v", err)
	}

	recorder := NewPostgresRecorder(pool, slog.New(slog.NewTextHandler(io.Discard, nil)))
	recorder.Record(ctx, Event{EventType: EventTypeAPI, Action: "GET /kept", TraceID: "0123456789abcdef0123456789abcdef", SpanID: "0123456789abcdef"})
	if err := recorder.Close(ctx); err != nil {
		t.Fatal(err)
	}

	var untraced, filled, distinct, kept int64
	if err := pool.QueryRow(ctx, `
SELECT count(*) FILTER (WHERE trace_id IS NULL),
       count(*) FILTER (WHERE action = 'session.start' AND trace_id ~ '^[0-9a-f]{32}$' AND span_id ~ '^[0-9a-f]{16}$'),
       count(DISTINCT trace_id),
       count(*) FILTER (WHERE action = 'GET /kept' AND trace_id = '0123456789abcdef0123456789abcdef' AND span_id = '0123456789abcdef')
  FROM centry.audit_events`).Scan(&untraced, &filled, &distinct, &kept); err != nil {
		t.Fatal(err)
	}
	if untraced != 1 || filled != 3 || distinct != 4 || kept != 1 {
		t.Fatalf("untraced %d (want the 1 old row), trigger-filled %d (want 3), distinct traces %d (want 4), kept %d (want 1)",
			untraced, filled, distinct, kept)
	}

	report := verify(t, pool, 0, 0)
	if report.Break != nil || report.Checked != 5 {
		t.Fatalf("chain report %+v, break %+v; want 5 rows verified", report, report.Break)
	}
}
