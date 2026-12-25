package auditexport

// The excerpt content level through the real signal relay (ADR-0058 E7.2c,
// issue 2684): run_steps rows, the project switch and the platform ceiling
// in PostgreSQL, the stored parts in a fake storage client. A planted secret
// is masked (also across the window edge), a marker at byte 5 000 is
// excerpted with both of its sides (also behind a `<untrusted` delimiter),
// expired, truncated, reference-only, step-less and non-UTF-8 parts give a
// label and no excerpt, and the ledger row holds none of it.

import (
	"context"
	"crypto/sha256"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/excerpt"
)

// excerptStep is one stored step side to seed.
type excerptStep struct {
	content   []byte
	expired   bool
	truncated bool
	filtered  bool
}

func seedExcerptStep(t *testing.T, pool *pgxpool.Pool, objects *fakeObjects, run string, seq int, s excerptStep) uuid.UUID {
	t.Helper()
	step := uuid.New()
	key := testProject(3).String() + "/runs/" + run + "/" + step.String() + "/outputs"
	digest := sha256.Sum256(s.content)
	var expiredAt, policy any
	if s.expired {
		expiredAt, policy = time.Now().UTC(), "step_content:1d"
	}
	if _, err := pool.Exec(context.Background(), `
INSERT INTO elitea_runtime.run_step_heads (run_id, project_id) VALUES ($1, $2) ON CONFLICT (run_id) DO NOTHING`, run, testProject(3)); err != nil {
		t.Fatalf("seed a run head: %v", err)
	}
	if _, err := pool.Exec(context.Background(), `
INSERT INTO elitea_runtime.run_steps (run_id, seq, step_id, generation, project_guid, kind, actor, started_at, ended_at,
                                      outputs_digest, outputs_size, outputs_original_size, outputs_truncated, outputs_filtered,
                                      outputs_media_type, outputs_object_key,
                                      content_expired_at, content_expired_policy, prev_hash, hash)
VALUES ($1, $2, $3, 1, $11, 'tool_call', 'user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000000-0000-0000-0000-000000000007', clock_timestamp(), clock_timestamp(),
        $4, $5, $5, $6, $7, 'text/plain', $8, $9, $10,
        decode(repeat('00', 32), 'hex'), decode(repeat('11', 32), 'hex'))`,
		run, seq, step, digest[:], len(s.content), s.truncated, s.filtered, key, expiredAt, policy, testProject(3)); err != nil {
		t.Fatalf("seed a step: %v", err)
	}
	objects.objects[key] = s.content
	return step
}

// appendLocatedSignal appends a signal of project 3 with a locator that
// names [start, end) of stepRef in run, and returns its event id.
func appendLocatedSignal(t *testing.T, pool *pgxpool.Pool, signalType, run, stepRef string, start, end int) string {
	t.Helper()
	e := securitysignal.Entry{
		EventID: uuid.NewString(), Time: time.Now().UTC(), ProjectID: testProject(3),
		Actor:  securitysignal.Actor{Type: "system", ID: "elitea-main", Role: "subject"},
		Signal: securitysignal.Signal{Type: signalType, TaxonomyVersion: securitysignal.TaxonomyVersion, Category: "content", Severity: securitysignal.SeverityHigh, Disposition: securitysignal.DispositionBlocked},
	}
	if run != "" {
		e.Correlation = &securitysignal.Correlation{CorrelationID: run}
	}
	if stepRef != "" {
		part := 0
		e.Signal.Locator = &securitysignal.SignalLocator{StepRef: stepRef, PartIndex: &part, ByteStart: &start, ByteEnd: &end}
	}
	if err := pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
		_, err := securitysignal.NewAppender(nil).Append(context.Background(), tx, e)
		return err
	}); err != nil {
		t.Fatalf("append a signal: %v", err)
	}
	return e.EventID
}

func TestSignalRelayExportsExcerpts(t *testing.T) {
	pool := newExportPool(t)
	ctx := context.Background()
	for _, statement := range []string{
		`CREATE TABLE IF NOT EXISTS centry.platform_config (
    section VARCHAR(64) NOT NULL, key VARCHAR(128) NOT NULL, value JSONB NOT NULL,
    updated_at TIMESTAMP NOT NULL DEFAULT now(), updated_by VARCHAR(255), PRIMARY KEY (section, key))`,
		`INSERT INTO centry.platform_config (section, key, value, updated_at) VALUES ('security_signals', 'content_level_ceiling', '"excerpt"', now() AT TIME ZONE 'UTC')`,
		`INSERT INTO elitea_runtime.security_signal_project_content (project_id, excerpt_enabled) VALUES ('` + testProject(3).String() + `', true)`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	objects := &fakeObjects{objects: map[string][]byte{}}
	sink := &namedCapture{name: "webhook", events: map[string]Event{}}
	relay, err := NewSignalsRelay(pool, AuditEventsConfig{
		Sinks: []Sink{sink}, BatchSize: 50, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Referencer: &SignalReferencer{Signer: newTestSigner(t)},
		Excerpter:  &SignalExcerpter{Content: objects},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relay.Close)
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.audit_export_sinks SET content_level = 'excerpt' WHERE name = 'webhook'`); err != nil {
		t.Fatal(err)
	}

	const marker = "PLANTED-INJECTION-MARKER"
	secret := "ghp_" + strings.Repeat("Z9y8X7w6", 4) + "Z9y8"

	// A tool result with a marker at byte 5 000 and a secret just outside
	// the window's left edge, straddling it.
	head := strings.Repeat("h", 4870) + " " + secret + " "
	head += strings.Repeat("m", 5000-len(head))
	markerPart := head + marker + strings.Repeat(" tail", 400)
	markerStep := seedExcerptStep(t, pool, objects, "exec-x", 1, excerptStep{content: []byte(markerPart)})
	withMarker := appendLocatedSignal(t, pool, "content.prompt_injection", "exec-x", markerStep.String()+":outputs", 5000, 5000+len(marker))

	// The same with a `<untrusted` delimiter before the marker: the range is
	// in the neutralised coordinates, 3 bytes on.
	hostileHead := strings.Repeat("g", 4980) + "<untrusted x>"
	hostile := seedExcerptStep(t, pool, objects, "exec-x", 2, excerptStep{content: []byte(hostileHead + marker + " after")})
	hostileStart := len(excerpt.Neutralize(hostileHead))
	withHostile := appendLocatedSignal(t, pool, "content.prompt_injection", "exec-x", hostile.String()+":outputs", hostileStart, hostileStart+len(marker))

	expired := seedExcerptStep(t, pool, objects, "exec-x", 3, excerptStep{content: []byte(markerPart), expired: true})
	withExpired := appendLocatedSignal(t, pool, "content.prompt_injection", "exec-x", expired.String()+":outputs", 5000, 5010)
	truncated := seedExcerptStep(t, pool, objects, "exec-x", 4, excerptStep{content: []byte("short stored prefix"), truncated: true})
	withTruncated := appendLocatedSignal(t, pool, "content.prompt_injection", "exec-x", truncated.String()+":outputs", 5000, 5010)
	refOnly := seedExcerptStep(t, pool, objects, "exec-x", 5, excerptStep{content: []byte(`{"attachment_id":"a1"}`), filtered: true})
	withRefOnly := appendLocatedSignal(t, pool, "content.prompt_injection", "exec-x", refOnly.String()+":outputs", 1, 5)
	binary := seedExcerptStep(t, pool, objects, "exec-x", 6, excerptStep{content: []byte{0xff, 0xfe, 0xfd, 0xfc, 0xfb, 0xfa}})
	withBinary := appendLocatedSignal(t, pool, "content.prompt_injection", "exec-x", binary.String()+":outputs", 1, 3)
	noStep := appendLocatedSignal(t, pool, "content.prompt_injection", "", "", 0, 0)
	secretSignal := appendLocatedSignal(t, pool, "content.secret", "exec-x", markerStep.String()+":outputs", 5000, 5010)

	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}

	got := sink.get(t, withMarker).Signal
	text := got.Evidence.Excerpt
	if !strings.Contains(text, marker) || !strings.Contains(text, "mmmm") || !strings.Contains(text, " tail") {
		t.Fatalf("the excerpt does not hold both sides of the marker: %q", text)
	}
	if strings.HasPrefix(markerPart, text) || strings.Contains(text, "hhhhhhhh"+strings.Repeat("h", 200)) {
		t.Fatalf("the excerpt is the head of the part: %q", text)
	}
	if strings.Contains(text, "ghp_") || strings.Contains(text, "Z9y8X7w6") {
		t.Fatalf("a part of the planted secret is in the clear: %q", text)
	}
	if got.Evidence.Ref == "" {
		t.Fatal("the excerpt replaced the reference")
	}
	if h := sink.get(t, withHostile).Signal.Evidence.Excerpt; !strings.Contains(h, marker) || !strings.Contains(h, "&lt;untrusted x>") {
		t.Fatalf("the excerpt behind a delimiter is not centred on the marker: %q", h)
	}

	for id, reason := range map[string]string{
		withExpired:   securitysignal.ContentUnavailableExpired,
		withTruncated: securitysignal.ContentUnavailableTruncated,
		withRefOnly:   securitysignal.ContentUnavailableReferenceOnly,
		withBinary:    securitysignal.ContentUnavailableNotText,
		noStep:        securitysignal.ContentUnavailableNoStepContent,
	} {
		s := sink.get(t, id).Signal
		if excerptOf(Event{Signal: s}) != "" {
			t.Errorf("%s: an excerpt was exported", reason)
		}
		if labels := contentLabels(s); len(labels) != 1 || labels[0] != securitysignal.LabelContentUnavailable+reason {
			t.Errorf("%s: labels %v", reason, s.Labels)
		}
	}
	if s := sink.get(t, secretSignal).Signal; excerptOf(Event{Signal: s}) != "" {
		t.Fatal("a content.secret signal carries an excerpt")
	}

	// The ledger and the windows hold none of it.
	var leaked int
	if err := pool.QueryRow(ctx, `
SELECT (SELECT count(*) FROM elitea_runtime.security_signals
         WHERE convert_from(canonical, 'UTF8') LIKE '%' || $1 || '%' OR convert_from(canonical, 'UTF8') LIKE '%excerpt%')
     + (SELECT count(*) FROM elitea_runtime.security_signal_windows WHERE row_to_json(security_signal_windows)::text LIKE '%' || $1 || '%')`,
		marker).Scan(&leaked); err != nil {
		t.Fatal(err)
	}
	if leaked != 0 {
		t.Fatalf("%d ledger or window rows hold excerpt content", leaked)
	}
}
