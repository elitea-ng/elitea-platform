package auditexport

// A refused credential pauses a sink, and dead letters can be re-driven
// (ADR-0058 E4.16, issue 2572), against a real PostgreSQL and the E0.19
// webhook receiver. Runs when ELITEA_TEST_DATABASE_URL is set.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport/exporttest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

const pauseHeader = "X-Intake-Key"

// pauseClock is the injected clock of the pipeline's back-off and health.
type pauseClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *pauseClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *pauseClock) Add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// rotatingKey is the intake key a sink sends: the operator rotates it.
type rotatingKey struct {
	mu sync.Mutex
	v  string
}

func (k *rotatingKey) set(v string) { k.mu.Lock(); k.v = v; k.mu.Unlock() }
func (k *rotatingKey) source() StaticHeaderSource {
	return func(context.Context) ([]StaticHeader, error) {
		k.mu.Lock()
		defer k.mu.Unlock()
		return []StaticHeader{{Name: pauseHeader, Value: NewSecretValue(k.v)}}, nil
	}
}

// pauseHarness is one relay over fixed sinks whose pipelines share a clock
// and a health recorder with a counting signaller.
type pauseHarness struct {
	pool    *pgxpool.Pool
	clock   *pauseClock
	signals map[string]int // sink -> pause signals ingested
	mu      sync.Mutex
	dead    DeadLetterRecorder
	health  *SinkHealthRecorder
}

func newPauseHarness(t *testing.T) *pauseHarness {
	t.Helper()
	h := &pauseHarness{pool: newExportPool(t), clock: &pauseClock{now: time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)}, signals: map[string]int{}}
	h.dead = DeadLetterRecorder{DB: h.pool}
	ingester := securitysignal.NewIngester(securitysignal.IngesterConfig{Keys: signaltest.Keys()})
	h.health = &SinkHealthRecorder{DB: h.pool, Signal: func(ctx context.Context, tx pgx.Tx, p securitysignal.ExportPause) error {
		if err := ingester.IngestExportPause(ctx, tx, p); err != nil {
			return err
		}
		h.mu.Lock()
		h.signals[p.Sink]++
		h.mu.Unlock()
		return nil
	}}
	return h
}

func (h *pauseHarness) signalCount(sink string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.signals[sink]
}

// wrap puts raw through the pipeline every sink runs through, with the
// harness's clock, health, dead letters and the default back-off.
func (h *pauseHarness) wrap(raw Sink, maxBackoff time.Duration) Sink {
	return Wrap(raw, PipelineConfig{
		DeadLetters: h.dead, Health: h.health, Now: h.clock.Now,
		BaseBackoff: DefaultSinkBaseBackoff, MaxBackoff: maxBackoff,
	})
}

// webhook is a raw webhook that sends the rotating intake key.
func pauseWebhook(t *testing.T, name, url string, key *rotatingKey, tweak func(*WebhookConfig)) Sink {
	t.Helper()
	auth, err := WebhookAuthenticators(AuthModeStaticHeader, WebhookCredentials{Headers: key.source()})
	if err != nil {
		t.Fatal(err)
	}
	return namedSink{Sink: newTestWebhook(t, url, nil, func(c *WebhookConfig) {
		c.Authenticators = auth
		c.MaxAttempts = 1
		if tweak != nil {
			tweak(c)
		}
	}), name: name}
}

// relay builds an admin_audit relay over sinks.
func (h *pauseHarness) relay(t *testing.T, sinks ...Sink) *AuditEventsRelay {
	t.Helper()
	relay, err := NewAuditEventsRelay(h.pool, AuditEventsConfig{Sinks: sinks, BatchSize: 50, FromBeginning: true,
		Logger: discardLogger(), CheckpointInterval: -1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relay.Close)
	return relay
}

func discardLogger() *slog.Logger { return slog.New(slog.DiscardHandler) }

// insertVisible inserts n admin_audit rows and waits (real time, at most 20
// seconds) until the relay can read them: a row is exportable only when no
// transaction older than it is still open on the server (selectRowsSQL).
// In CI other packages share the server, and their open transactions hold
// a new row back for a while. Without this wait a pass of the relay finds
// nothing, and the test measures the server instead of the pipeline.
func (h *pauseHarness) insertVisible(t *testing.T, n int, age time.Duration) []int64 {
	t.Helper()
	ids := insertAudit(t, h.pool, n, age)
	deadline := time.Now().Add(20 * time.Second)
	for {
		var visible bool
		if err := h.pool.QueryRow(context.Background(), `
SELECT bool_and(export_txid <> 0 AND export_txid < pg_snapshot_xmin(pg_current_snapshot())::text::bigint)
  FROM centry.audit_events WHERE id = ANY($1::bigint[])`, ids).Scan(&visible); err != nil {
			t.Fatal(err)
		}
		if visible {
			return ids
		}
		if time.Now().After(deadline) {
			t.Fatalf("admin_audit rows %v are not exportable after 20s: %s", ids, h.snapshotBlockers(t))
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
func (h *pauseHarness) snapshotBlockers(t *testing.T) string {
	t.Helper()
	rows, err := h.pool.Query(context.Background(), blockersSQL)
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

// health reads a sink's health columns.
type sinkHealthRow struct {
	health      string
	reason      *string
	since       *time.Time
	class       *string
	lastSuccess *time.Time
}

func (h *pauseHarness) healthOf(t *testing.T, sink string) sinkHealthRow {
	t.Helper()
	var r sinkHealthRow
	if err := h.pool.QueryRow(context.Background(), `
SELECT health, paused_reason, paused_since, last_error_class, last_success_at
  FROM elitea_runtime.audit_export_sinks WHERE name = $1`, sink).Scan(&r.health, &r.reason, &r.since, &r.class, &r.lastSuccess); err != nil {
		t.Fatalf("read the health of %s: %v", sink, err)
	}
	return r
}

func (h *pauseHarness) deadLetters(t *testing.T, sink string) int {
	t.Helper()
	var n int
	if err := h.pool.QueryRow(context.Background(), `SELECT count(*) FROM elitea_runtime.audit_export_dead_letters WHERE sink = $1`, sink).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// pass runs one relay pass: errors are expected while a sink fails.
func pass(relay *AuditEventsRelay) { _, _ = relay.Drain(context.Background()) }

// allDelivered fails unless every admin_audit row reached the receiver.
func allDelivered(t *testing.T, r *exporttest.WebhookReceiver, ids []int64) {
	t.Helper()
	got := r.Received()
	for _, id := range ids {
		if got[AuditEventID(id)] == 0 {
			t.Fatalf("admin_audit row %d never arrived; received %d events", id, len(got))
		}
	}
}

// AC 1 and 4 (part): an intake that refuses the credential for an hour
// (injected clock), then accepts it: nothing is dead-lettered, the signal is
// raised once, every event arrives, and the wait between offers never
// passes the cap.
func TestARefusedCredentialPausesTheSinkAndLosesNothing(t *testing.T) {
	h := newPauseHarness(t)
	intake := exporttest.NewWebhookReceiver(t)
	intake.AcceptUnsigned()
	intake.RequireHeader(pauseHeader, "new-intake-key-0123456789")
	key := &rotatingKey{v: "old-intake-key-0123456789"}
	const capWait = 2 * time.Minute
	sink := h.wrap(pauseWebhook(t, "siem", intake.URL(), key, nil), capWait)
	relay := h.relay(t, sink)
	pass(relay) // records and positions
	ids := h.insertVisible(t, 6, 0)

	// One hour of refusals, offered at the back-off's pace.
	var waits []time.Duration
	last := h.clock.Now()
	end := last.Add(time.Hour)
	for h.clock.Now().Before(end) {
		before := intake.Requests()
		pass(relay)
		if intake.Requests() > before {
			if n := len(waits); n > 0 || !h.clock.Now().Equal(last) {
				waits = append(waits, h.clock.Now().Sub(last))
			}
			last = h.clock.Now()
		}
		h.clock.Add(time.Second)
	}
	if len(waits) == 0 {
		t.Fatal("the paused sink was never offered again")
	}
	for _, w := range waits {
		if w > capWait+time.Second {
			t.Fatalf("a wait of %s passed the cap of %s", w, capWait)
		}
	}
	if w := waits[len(waits)-1]; w < capWait {
		t.Fatalf("the last wait %s did not reach the cap %s", w, capWait)
	}
	got := h.healthOf(t, "siem")
	if got.health != SinkHealthPaused || got.reason == nil || *got.reason != "credential_refused" || got.since == nil {
		t.Fatalf("health = %+v, want paused for credential_refused", got)
	}
	if n := h.signalCount("siem"); n != 1 {
		t.Fatalf("platform.export_degraded raised %d times in one episode, want 1", n)
	}
	if n := h.deadLetters(t, "siem"); n != 0 {
		t.Fatalf("%d dead letters for a refused credential, want 0", n)
	}

	// The operator rotates the key: the next offer at the cap delivers.
	key.set("new-intake-key-0123456789")
	h.clock.Add(capWait)
	pass(relay)
	allDelivered(t, intake, ids)
	got = h.healthOf(t, "siem")
	if got.health != SinkHealthOK || got.reason != nil || got.since != nil || got.lastSuccess == nil {
		t.Fatalf("health after the rotation = %+v, want ok with a last success", got)
	}
	if n := h.signalCount("siem"); n != 1 {
		t.Fatalf("signals after the rotation = %d, want still 1", n)
	}
	// A second episode raises again.
	key.set("old-intake-key-0123456789")
	h.insertVisible(t, 1, 0)
	h.clock.Add(time.Minute)
	pass(relay)
	if n := h.signalCount("siem"); n != 2 {
		t.Fatalf("signals after a second episode = %d, want 2", n)
	}
}

// AC 2: rotating the receiver's token, with the old one refused first,
// loses nothing: the events written before, during and after the rotation
// all arrive.
func TestRotatingTheReceiverTokenLosesNothing(t *testing.T) {
	h := newPauseHarness(t)
	intake := exporttest.NewWebhookReceiver(t)
	intake.AcceptUnsigned()
	key := &rotatingKey{v: "first-intake-key-0123456789"}
	intake.RequireHeader(pauseHeader, "first-intake-key-0123456789")
	sink := h.wrap(pauseWebhook(t, "siem", intake.URL(), key, nil), DefaultSinkMaxBackoff)
	relay := h.relay(t, sink)
	pass(relay)
	before := h.insertVisible(t, 3, 0)
	pass(relay)
	allDelivered(t, intake, before)

	// The receiver rotates first: the old key is refused.
	intake.RequireHeader(pauseHeader, "second-intake-key-0123456789")
	during := h.insertVisible(t, 4, 0)
	for range 3 {
		pass(relay)
		h.clock.Add(DefaultSinkMaxBackoff)
	}
	if got := h.healthOf(t, "siem"); got.health != SinkHealthPaused {
		t.Fatalf("health = %+v, want paused while the old key is refused", got)
	}
	// Then the sink's key is rotated.
	key.set("second-intake-key-0123456789")
	after := h.insertVisible(t, 2, 0)
	h.clock.Add(DefaultSinkMaxBackoff)
	pass(relay)
	pass(relay)
	allDelivered(t, intake, append(append(before, during...), after...))
	if n := h.deadLetters(t, "siem"); n != 0 {
		t.Fatalf("%d dead letters, want 0", n)
	}
}

// failingAuth is an authenticator whose token request is refused (E4.14's
// ErrCredentialRefused), until it is fixed.
type failingAuth struct {
	mu     sync.Mutex
	refuse bool
}

func (a *failingAuth) Apply(context.Context, *http.Request) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.refuse {
		return fmt.Errorf("token request: %w", ErrCredentialRefused)
	}
	return nil
}

// AC 3: a 400 is dead-lettered after the bound (5 passes) and does not
// pause the sink; a 403 and a failed token request pause it.
func TestOnlyAContentRefusalIsDeadLetteredAndA403OrTokenRefusalPauses(t *testing.T) {
	h := newPauseHarness(t)
	key := &rotatingKey{v: "content-intake-key-0123456789"}

	// content answers 400 for one event; forbidden answers 403; token's
	// authenticator gets a refused token request, so nothing reaches it.
	content := exporttest.NewWebhookReceiver(t)
	content.AcceptUnsigned()
	forbidden := exporttest.NewWebhookReceiver(t)
	forbidden.AcceptUnsigned()
	forbidden.RequireHeader(pauseHeader, "a-key-the-sink-does-not-send-0123")
	token := exporttest.NewWebhookReceiver(t)
	token.AcceptUnsigned()
	auth := &failingAuth{refuse: true}
	tokenSink := namedSink{Sink: newTestWebhook(t, token.URL(), nil, func(c *WebhookConfig) {
		c.Authenticators = []Authenticator{auth}
		c.MaxAttempts = 1
	}), name: "token"}
	relay := h.relay(t,
		h.wrap(pauseWebhook(t, "content", content.URL(), key, nil), DefaultSinkMaxBackoff),
		h.wrap(pauseWebhook(t, "forbidden", forbidden.URL(), key, nil), DefaultSinkMaxBackoff),
		h.wrap(tokenSink, DefaultSinkMaxBackoff))
	pass(relay)
	ids := h.insertVisible(t, 1, 0)
	content.Refusals()[eventIDOfRow(t, h.pool, ids[0])] = http.StatusBadRequest
	for i := 0; i < DefaultMaxPermanentAttempts+1; i++ {
		pass(relay)
		h.clock.Add(DefaultSinkMaxBackoff)
	}

	if n := h.deadLetters(t, "content"); n != 1 {
		t.Fatalf("%d dead letters after the bound, want 1", n)
	}
	if got := h.healthOf(t, "content"); got.health != SinkHealthOK || h.signalCount("content") != 0 {
		t.Fatalf("a content refusal paused the sink: %+v, %d signals", got, h.signalCount("content"))
	}
	if got := h.healthOf(t, "content"); got.class == nil || *got.class != string(FailurePermanent) {
		t.Fatalf("the content sink's last error class = %v, want permanent", got.class)
	}
	if got := h.healthOf(t, "forbidden"); got.health != SinkHealthPaused || h.signalCount("forbidden") != 1 {
		t.Fatalf("a 403: %+v, %d signals; want paused once", got, h.signalCount("forbidden"))
	}
	if got := h.healthOf(t, "token"); got.health != SinkHealthPaused || h.signalCount("token") != 1 {
		t.Fatalf("a refused token request: %+v, %d signals; want paused once", got, h.signalCount("token"))
	}
	if token.Requests() != 0 {
		t.Fatalf("the receiver got %d requests from a sink whose token was refused", token.Requests())
	}
	if n := h.deadLetters(t, "token") + h.deadLetters(t, "forbidden"); n != 0 {
		t.Fatalf("%d dead letters for refused credentials, want 0", n)
	}

	// The token endpoint accepts again: the next offer delivers and ends
	// the pause.
	auth.mu.Lock()
	auth.refuse = false
	auth.mu.Unlock()
	h.clock.Add(DefaultSinkMaxBackoff)
	pass(relay)
	if got := h.healthOf(t, "token"); got.health != SinkHealthOK {
		t.Fatalf("a fixed token: %+v, want ok", got)
	}
	allDelivered(t, token, ids)
}

// eventIDOfRow is the export event id of an admin_audit row: the relay
// reads it the way the receiver sees it.
func eventIDOfRow(t *testing.T, _ *pgxpool.Pool, row int64) string {
	t.Helper()
	return AuditEventID(row)
}

// AC 4: while one sink is paused, another keeps receiving.
func TestAPausedSinkDoesNotStopTheOthers(t *testing.T) {
	h := newPauseHarness(t)
	refusing := exporttest.NewWebhookReceiver(t)
	refusing.AcceptUnsigned()
	refusing.RequireHeader(pauseHeader, "never-this-key-0123456789")
	healthy := exporttest.NewWebhookReceiver(t)
	healthy.AcceptUnsigned()
	key := &rotatingKey{v: "a-shared-intake-key-0123456789"}
	relay := h.relay(t,
		h.wrap(pauseWebhook(t, "paused", refusing.URL(), key, nil), time.Minute),
		h.wrap(pauseWebhook(t, "healthy", healthy.URL(), key, nil), time.Minute))
	pass(relay)
	for range 4 {
		ids := h.insertVisible(t, 2, 0)
		pass(relay)
		allDelivered(t, healthy, ids)
		h.clock.Add(10 * time.Second)
	}
	if got := h.healthOf(t, "paused"); got.health != SinkHealthPaused {
		t.Fatalf("health = %+v, want paused", got)
	}
	if got := h.healthOf(t, "healthy"); got.health != SinkHealthOK {
		t.Fatalf("the healthy sink = %+v, want ok", got)
	}
}

// AC 5: a re-drive delivers the dead letters once and writes an audit row;
// a re-drive over a time range moves only that range.
func TestARedriveDeliversTheDeadLettersOnceAndOnlyTheRange(t *testing.T) {
	h := newPauseHarness(t)
	ctx := context.Background()
	intake := exporttest.NewWebhookReceiver(t)
	intake.AcceptUnsigned()
	key := &rotatingKey{v: "redrive-intake-key-0123456789"}
	relay := h.relay(t, h.wrap(pauseWebhook(t, "siem", intake.URL(), key, nil), DefaultSinkMaxBackoff))
	pass(relay)
	ids := h.insertVisible(t, 3, 0)
	for _, id := range ids {
		intake.Refusals()[eventIDOfRow(t, h.pool, id)] = http.StatusUnprocessableEntity
	}
	for i := 0; i < 4*DefaultMaxPermanentAttempts; i++ {
		pass(relay)
		h.clock.Add(DefaultSinkMaxBackoff)
	}
	if n := h.deadLetters(t, "siem"); n != 3 {
		t.Fatalf("%d dead letters, want 3", n)
	}
	// Spread the dead letters in time: one old, two new.
	old := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	if _, err := h.pool.Exec(ctx, `UPDATE elitea_runtime.audit_export_dead_letters SET dead_lettered_at = $2
	   WHERE sink = 'siem' AND source_ref = $1`, ref(ids[0]), old); err != nil {
		t.Fatal(err)
	}
	clear(intake.Refusals())
	var sinkID string
	if err := h.pool.QueryRow(ctx, `SELECT id::text FROM elitea_runtime.audit_export_sinks WHERE name = 'siem'`).Scan(&sinkID); err != nil {
		t.Fatal(err)
	}
	recorder := &recordingRecorder{}
	appender := &recordingAppender{}
	svc := &RedriveService{DB: h.pool, AdminAudit: recorder, Appender: appender}

	// The range: only the old dead letter.
	from, to := old.Add(-time.Hour), old.Add(time.Hour)
	got, err := svc.RequestRedrive(ctx, sinkID, &from, &to, SinkActor{UserID: 1})
	if err != nil || got.Marked != 1 {
		t.Fatalf("a re-drive of the range = %+v, %v; want 1 marked", got, err)
	}
	if len(recorder.events) != 1 || !strings.Contains(recorder.events[0].Action, "1 dead letters of export sink siem") ||
		!strings.Contains(recorder.events[0].Action, "from 2026-11-30T23:00:00Z to 2026-12-01T01:00:00Z") || recorder.events[0].UserID == nil {
		t.Fatalf("admin audit rows = %+v; want who, sink, range and how many", recorder.events)
	}
	if len(appender.events) != 1 || appender.events[0].Action != ActionSinkRedriveRequested || appender.events[0].ResourceID != sinkID {
		t.Fatalf("security audit events = %+v", appender.events)
	}
	oldEvent := eventIDOfRow(t, h.pool, ids[0])
	delivered := intake.Delivered(oldEvent)
	pass(relay)
	pass(relay)
	if intake.Delivered(oldEvent) != delivered+1 {
		t.Fatalf("the re-driven event arrived %d times, want once more", intake.Delivered(oldEvent)-delivered)
	}
	if n := h.deadLetters(t, "siem"); n != 2 {
		t.Fatalf("%d dead letters after the range re-drive, want the 2 outside it", n)
	}
	for _, id := range ids[1:] {
		if intake.Delivered(eventIDOfRow(t, h.pool, id)) != 0 {
			t.Fatalf("a dead letter outside the range was sent")
		}
	}

	// All: the rest, once; a refused one is kept and counted again.
	intake.Refusals()[eventIDOfRow(t, h.pool, ids[2])] = http.StatusBadRequest
	got, err = svc.RequestRedrive(ctx, sinkID, nil, nil, SinkActor{UserID: 1})
	if err != nil || got.Marked != 2 {
		t.Fatalf("a re-drive of all = %+v, %v; want 2 marked", got, err)
	}
	pass(relay)
	pass(relay)
	if intake.Delivered(eventIDOfRow(t, h.pool, ids[1])) != 1 {
		t.Fatal("the re-driven dead letter did not arrive once")
	}
	var attempts int
	var marked *time.Time
	if err := h.pool.QueryRow(ctx, `SELECT attempts, redrive_requested_at FROM elitea_runtime.audit_export_dead_letters
	   WHERE sink = 'siem' AND source_ref = $1`, ref(ids[2])).Scan(&attempts, &marked); err != nil {
		t.Fatalf("the refused dead letter is gone: %v", err)
	}
	if attempts != DefaultMaxPermanentAttempts+1 || marked != nil {
		t.Fatalf("refused again: attempts %d, mark %v; want %d and cleared", attempts, marked, DefaultMaxPermanentAttempts+1)
	}
	if n := h.deadLetters(t, "siem"); n != 1 {
		t.Fatalf("%d dead letters, want the one refused again", n)
	}
	// A re-driven event keeps its event_id (checked above by id) and takes
	// a new delivery_seq from the sink's one counter: the values the
	// receiver recorded only go up.
	seqs := intake.DeliverySeqs(t)
	for i := 1; i < len(seqs); i++ {
		if seqs[i] <= seqs[i-1] {
			t.Fatalf("delivery_seq values %v do not go up", seqs)
		}
	}
	// Refusals: no actor, bad range, unknown sink.
	if _, err := svc.RequestRedrive(ctx, sinkID, nil, nil, SinkActor{}); !errors.Is(err, ErrBackfill) {
		t.Fatalf("no actor: %v", err)
	}
	if _, err := svc.RequestRedrive(ctx, sinkID, &to, &from, SinkActor{UserID: 1}); !errors.Is(err, ErrBackfill) {
		t.Fatalf("a reversed range: %v", err)
	}
	if _, err := svc.RequestRedrive(ctx, "00000000-0000-0000-0000-000000000000", nil, nil, SinkActor{UserID: 1}); !errors.Is(err, ErrBackfill) {
		t.Fatalf("an unknown sink: %v", err)
	}
}

// AC 5: a re-drive to a pseudonymous sink carries no user id or e-mail.
func TestARedriveToAPseudonymousSinkCarriesNoUserIdentity(t *testing.T) {
	h := newPauseHarness(t)
	ctx := context.Background()
	intake := exporttest.NewWebhookReceiver(t)
	intake.AcceptUnsigned()
	key := &rotatingKey{v: "pseudo-intake-key-0123456789"}
	raw := pauseWebhook(t, "pseudo", intake.URL(), key, nil)
	modes := fixedModes{"pseudo": {Mode: IdentityPseudonymous, KeyID: "k1"}}
	pkeys := fixedPseudonymKeys{"pseudo": sinkKey("k1", "p")}
	sink := h.wrap(NewIdentitySink(raw, "pseudo", modes, pkeys, fixedSubjects{7: plantedSurrogate}), DefaultSinkMaxBackoff)
	relay := h.relay(t, sink)
	pass(relay)

	// An identified dead letter, as decision 7 stores it: user id 7 and an
	// e-mail address. Its row id is one the relay never reads, so only the
	// re-drive sends it.
	const row = int64(900000001)
	uid := int64(7)
	identified := FromAuditRow(AuditRow{ID: row, Timestamp: time.Now(), UserID: &uid, EventType: "api", Action: "GET /x"})
	identified.Actor.Email = "person@example.com" // the relay's prepare pass sets the current e-mail
	if identified.Actor.ID != "7" || identified.Actor.Email == "" {
		t.Fatalf("the stored envelope is not identified: %+v", identified.Actor)
	}
	if err := h.dead.RecordDeadLetters(ctx, "pseudo", []Event{identified}, "permanent rejection: receiver answered 400", 5); err != nil {
		t.Fatal(err)
	}
	var sinkID string
	if err := h.pool.QueryRow(ctx, `SELECT id::text FROM elitea_runtime.audit_export_sinks WHERE name = 'pseudo'`).Scan(&sinkID); err != nil {
		t.Fatal(err)
	}
	svc := &RedriveService{DB: h.pool, AdminAudit: &recordingRecorder{}, Appender: &recordingAppender{}}
	if got, err := svc.RequestRedrive(ctx, sinkID, nil, nil, SinkActor{UserID: 1}); err != nil || got.Marked != 1 {
		t.Fatalf("re-drive = %+v, %v", got, err)
	}
	pass(relay)
	if intake.Delivered(identified.EventID) != 1 {
		t.Fatalf("the re-driven event arrived %d times, want 1", intake.Delivered(identified.EventID))
	}
	for _, body := range intake.AllBodies() {
		text := string(body)
		if strings.Contains(text, "person@example.com") || strings.Contains(text, `"id":"7"`) || strings.Contains(text, `"user:7"`) {
			t.Fatalf("a re-drive to a pseudonymous sink carried the user's identity: %s", text)
		}
	}
}
