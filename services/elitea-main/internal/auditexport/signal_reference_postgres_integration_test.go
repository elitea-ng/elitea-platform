package auditexport

// The reference content level through the real signal relay (ADR-0058
// E7.1a, issue 2429): two sinks of one deployment, one at metadata and one
// at reference, under the platform ceiling; the step content status read
// from run_steps.

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// namedCapture keeps what one named sink was sent, by event id.
type namedCapture struct {
	name   string
	mu     sync.Mutex
	events map[string]Event
}

func (c *namedCapture) Name() string { return c.name }

func (c *namedCapture) Send(_ context.Context, events []Event) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, e := range events {
		c.events[e.EventID] = e
	}
	return nil
}

func (c *namedCapture) get(t *testing.T, eventID string) Event {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.events[eventID]
	if !ok {
		t.Fatalf("%s: event %s was not exported", c.name, eventID)
	}
	return e
}

// appendStepSignal appends one content signal of project 3 whose locator
// names stepRef in run, and returns its event id.
func appendStepSignal(t *testing.T, pool *pgxpool.Pool, run, stepRef string) string {
	t.Helper()
	e := securitysignal.Entry{
		EventID: uuid.NewString(), Time: time.Now().UTC(), ProjectID: testProject(3),
		Actor:  securitysignal.Actor{Type: "system", ID: "elitea-main", Role: "subject"},
		Signal: securitysignal.Signal{Type: "content.prompt_injection", TaxonomyVersion: securitysignal.TaxonomyVersion, Category: "content", Severity: securitysignal.SeverityHigh, Disposition: securitysignal.DispositionBlocked},
	}
	if run != "" {
		e.Correlation = &securitysignal.Correlation{CorrelationID: run}
	}
	if stepRef != "" {
		e.Signal.Locator = &securitysignal.SignalLocator{StepRef: stepRef}
	}
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		_, err := securitysignal.NewAppender(nil).Append(context.Background(), tx, e)
		return err
	}); err != nil {
		t.Fatalf("append a signal: %v", err)
	}
	return e.EventID
}

func insertStep(t *testing.T, pool *pgxpool.Pool, run string, seq int, expired bool) uuid.UUID {
	t.Helper()
	step := uuid.New()
	var expiredAt, policy any
	if expired {
		expiredAt, policy = time.Now().UTC(), "step_content:1d"
	}
	if _, err := pool.Exec(context.Background(), `
INSERT INTO elitea_runtime.run_step_heads (run_id, project_id) VALUES ($1, $2) ON CONFLICT (run_id) DO NOTHING`, run, testProject(3)); err != nil {
		t.Fatalf("seed a run head: %v", err)
	}
	if _, err := pool.Exec(context.Background(), `
INSERT INTO elitea_runtime.run_steps (run_id, seq, step_id, generation, project_guid, kind, actor, started_at, ended_at,
                                      outputs_digest, outputs_size, outputs_original_size, outputs_media_type, outputs_object_key,
                                      content_expired_at, content_expired_policy, prev_hash, hash)
VALUES ($1, $2, $3, 1, $7, 'tool_call', 'user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000000-0000-0000-0000-000000000007', clock_timestamp(), clock_timestamp(),
        decode(repeat('ab', 32), 'hex'), 4, 4, 'application/json', $4, $5, $6,
        decode(repeat('00', 32), 'hex'), decode(repeat('11', 32), 'hex'))`,
		run, seq, step, testProject(3).String()+"/runs/"+run+"/"+step.String()+"/outputs", expiredAt, policy, testProject(3)); err != nil {
		t.Fatalf("seed a step: %v", err)
	}
	awaitExportable(t, pool)
	return step
}

func TestSignalRelayExportsReferencesPerSinkLevel(t *testing.T) {
	pool := newExportPool(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
CREATE TABLE IF NOT EXISTS centry.platform_config (
    section VARCHAR(64) NOT NULL, key VARCHAR(128) NOT NULL, value JSONB NOT NULL,
    updated_at TIMESTAMP NOT NULL DEFAULT now(), updated_by VARCHAR(255), PRIMARY KEY (section, key))`); err != nil {
		t.Fatal(err)
	}
	signer := newTestSigner(t)
	plain := &namedCapture{name: "otlp", events: map[string]Event{}}
	referenced := &namedCapture{name: "webhook", events: map[string]Event{}}
	relay, err := NewSignalsRelay(pool, AuditEventsConfig{
		Sinks: []Sink{plain, referenced}, BatchSize: 50, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Referencer: &SignalReferencer{Signer: signer},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relay.Close)
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.audit_export_sinks SET content_level = 'reference' WHERE name = 'webhook'`); err != nil {
		t.Fatal(err)
	}

	stored := insertStep(t, pool, "exec-1", 1, false)
	expired := insertStep(t, pool, "exec-1", 2, true)
	withStep := appendStepSignal(t, pool, "exec-1", stored.String()+":outputs")
	withExpired := appendStepSignal(t, pool, "exec-1", expired.String()+":outputs")
	direct := appendStepSignal(t, pool, "", "")

	// Under the default ceiling (metadata) nothing carries a reference.
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{withStep, withExpired, direct} {
		if e := referenced.get(t, id); e.Signal.Evidence != nil || len(contentLabels(e.Signal)) != 0 {
			t.Fatalf("under a metadata ceiling: %+v labels %v", e.Signal.Evidence, e.Signal.Labels)
		}
	}

	// The ceiling raised to reference applies from the next batch.
	if _, err := pool.Exec(ctx, `INSERT INTO centry.platform_config (section, key, value, updated_at) VALUES ('security_signals', 'content_level_ceiling', '"reference"', now() AT TIME ZONE 'UTC')`); err != nil {
		t.Fatal(err)
	}
	withStep = appendStepSignal(t, pool, "exec-1", stored.String()+":outputs")
	withExpired = appendStepSignal(t, pool, "exec-1", expired.String()+":outputs")
	direct = appendStepSignal(t, pool, "", "")
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	e := referenced.get(t, withStep)
	ref, err := securitysignal.ReferenceCodec{Keys: signer}.Verify(refOf(e.Signal), time.Now())
	if err != nil || ref.RunID != "exec-1" || ref.StepID != stored || ref.Side != securitysignal.SideOutputs {
		t.Fatalf("reference sink: %+v %v", ref, err)
	}
	var rowID int64
	if err := pool.QueryRow(ctx, `SELECT id FROM elitea_runtime.security_signals WHERE event_id = $1::uuid`, withStep).Scan(&rowID); err != nil || ref.SignalID != rowID {
		t.Fatalf("the token names row %d, the signal is row %d (%v)", ref.SignalID, rowID, err)
	}
	for id, label := range map[string]string{withExpired: "content_unavailable:expired", direct: "content_unavailable:no_step_content"} {
		got := referenced.get(t, id).Signal
		if refOf(got) != "" || len(contentLabels(got)) != 1 || contentLabels(got)[0] != label {
			t.Errorf("%s: ref %q labels %v, want %s", id, refOf(got), got.Labels, label)
		}
	}
	for _, id := range []string{withStep, withExpired, direct} {
		if got := plain.get(t, id).Signal; got.Evidence != nil || len(contentLabels(got)) != 0 {
			t.Errorf("metadata sink got %+v labels %v", got.Evidence, got.Labels)
		}
	}
	// The ledger row holds none of it: the reference and the labels are
	// export-time fields.
	var canonical string
	if err := pool.QueryRow(ctx, `SELECT canonical::text FROM elitea_runtime.security_signals WHERE id = $1`, rowID).Scan(&canonical); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(canonical, refOf(e.Signal)) || strings.Contains(canonical, "content_unavailable") {
		t.Fatalf("the ledger row holds export-time fields: %s", canonical)
	}
}
