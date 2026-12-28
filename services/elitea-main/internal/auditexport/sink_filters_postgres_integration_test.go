package auditexport

// Sink filters, the start at the head and the audited backfill (ADR-0058
// E4.1b, issue 2660) against a real PostgreSQL. Runs when
// ELITEA_TEST_DATABASE_URL is set.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport/exporttest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

// appendTyped appends one signal of a type, category and severity.
func appendTyped(t *testing.T, pool *pgxpool.Pool, projectID int64, typ, category string, severity securitysignal.Severity, disposition securitysignal.Disposition, at time.Time) string {
	t.Helper()
	ctx := context.Background()
	var id string
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		row, err := securitysignal.NewAppender(nil).Append(ctx, tx, securitysignal.Entry{
			EventID: uuid.NewString(), Time: at, ProjectID: testProject(projectID),
			Actor: securitysignal.Actor{Type: "system", ID: "elitea-main", Role: "subject"},
			Signal: securitysignal.Signal{
				Type: typ, TaxonomyVersion: securitysignal.TaxonomyVersion, Category: category,
				Severity: severity, Disposition: disposition,
			},
		})
		id = row.EventID
		return err
	}); err != nil {
		t.Fatalf("append %s: %v", typ, err)
	}
	return id
}

// signalsRelayOf boots a service with signals on and returns its signal relay.
func (h *registryHarness) signalsRelayOf(t *testing.T, entries ...string) (*Service, *AuditEventsRelay) {
	t.Helper()
	svc, _ := h.boot(t, map[string]string{EnvSecuritySignals: "true"}, entries...)
	relays, err := svc.relays()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range relays {
		if r.spec.stream == StreamSecuritySignals {
			t.Cleanup(r.Close)
			return svc, r
		}
	}
	t.Fatal("no signal relay")
	return nil, nil
}

func signalEntry(name, url, filter string) string {
	entry := fmt.Sprintf(`{"name":%q,"type":"webhook","url":%q,"keysFile":"keys.json","signalsEnabled":true,"options":{"egressAllowlist":["127.0.0.1"]}`, name, url)
	if filter != "" {
		entry += `,"filter":` + filter
	}
	return entry + "}"
}

// receivedSignals answers the delivered signal event ids and delivery_seq
// values of a receiver, in delivery order.
func receivedSignals(t *testing.T, r *exporttest.WebhookReceiver) ([]string, []int64) {
	t.Helper()
	var (
		ids  []string
		seqs []int64
	)
	for _, raw := range r.AllBodies() {
		var batch struct {
			Events []receivedEnvelope `json:"events"`
		}
		if err := json.Unmarshal(raw, &batch); err != nil {
			t.Fatal(err)
		}
		for _, e := range batch.Events {
			if e.Source != string(SourceSecuritySignal) {
				continue
			}
			ids = append(ids, e.EventID)
			if e.DeliverySeq != nil {
				seqs = append(seqs, *e.DeliverySeq)
			}
		}
	}
	return ids, seqs
}

func drainAll(t *testing.T, relay *AuditEventsRelay, rounds int) {
	t.Helper()
	for range rounds {
		if _, err := relay.Drain(context.Background()); err != nil {
			t.Fatalf("drain: %v", err)
		}
	}
}

// Two webhook sinks with different filters receive different events; a
// default sink receives no info signal; a dropped event takes no
// delivery_seq (each sink's sequence is gap-free over what it received);
// a floor type reaches both.
func TestSinkFiltersSendDifferentEventsToTwoSinks(t *testing.T) {
	h := newRegistryHarness(t)
	ctx := context.Background()
	access := exporttest.NewWebhookReceiver(t, registryKey)
	all := exporttest.NewWebhookReceiver(t, registryKey)
	_, relay := h.signalsRelayOf(t,
		signalEntry("access_high", access.URL(), `{"categories":["access"],"minSeverity":"high"}`),
		signalEntry("defaults", all.URL(), ""))
	drainAll(t, relay, 1) // positions at the head

	now := time.Now().UTC()
	denyHigh := appendTyped(t, h.pool, 5, "access.authz_denied", "access", securitysignal.SeverityHigh, securitysignal.DispositionRejected, now)
	denyLow := appendTyped(t, h.pool, 5, "access.authz_denied", "access", securitysignal.SeverityLow, securitysignal.DispositionRejected, now)
	info := appendTyped(t, h.pool, 5, "access.authz_denied", "access", securitysignal.SeverityInfo, securitysignal.DispositionRejected, now)
	rateLimited := appendTyped(t, h.pool, 5, "resource.rate_limited", "resource", securitysignal.SeverityHigh, securitysignal.DispositionThrottled, now)
	floor := appendTyped(t, h.pool, 0, securitysignal.TypeSinkChanged, "platform", securitysignal.SeverityHigh, securitysignal.DispositionObserved, now)
	drainAll(t, relay, 3)

	gotAccess, seqAccess := receivedSignals(t, access)
	gotAll, seqAll := receivedSignals(t, all)
	slices.Sort(gotAccess)
	slices.Sort(gotAll)
	wantAccess := []string{denyHigh, floor}
	wantAll := []string{denyHigh, denyLow, floor}
	slices.Sort(wantAccess)
	slices.Sort(wantAll)
	if !slices.Equal(gotAccess, wantAccess) {
		t.Fatalf("the access/high sink got %v, want %v", gotAccess, wantAccess)
	}
	if !slices.Equal(gotAll, wantAll) {
		t.Fatalf("the default sink got %v, want %v (no info signal, no rate_limited)", gotAll, wantAll)
	}
	for _, id := range []string{info, rateLimited} {
		if slices.Contains(gotAll, id) || slices.Contains(gotAccess, id) {
			t.Fatalf("event %s reached a sink whose filter drops it", id)
		}
	}
	assertGapFree(t, "access_high", seqAccess)
	assertGapFree(t, "defaults", seqAll)
	// The dropped events moved the positions past them: nothing is pending.
	var pending int
	if err := h.pool.QueryRow(ctx, `
SELECT count(*) FROM elitea_runtime.audit_export_cursors c
  JOIN elitea_runtime.security_signal_heads h ON h.partition = c.partition_key
 WHERE c.stream = 'security_signal' AND (c.last_txid, c.last_id) < (h.epoch, h.last_seq)`).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Fatalf("%d positions stayed behind the events their filter dropped", pending)
	}
	// A filter change applies from the next batch, with no restart.
	if _, err := h.pool.Exec(ctx, `UPDATE elitea_runtime.audit_export_sinks SET filter_types = ARRAY['resource.rate_limited'] WHERE name = 'defaults'`); err != nil {
		t.Fatal(err)
	}
	later := appendTyped(t, h.pool, 5, "resource.rate_limited", "resource", securitysignal.SeverityInfo, securitysignal.DispositionThrottled, now)
	drainAll(t, relay, 2)
	if got, _ := receivedSignals(t, all); !slices.Contains(got, later) {
		t.Fatal("a type named in filter_types after the start was not delivered")
	}
}

// A new sink on a database with 30 days of history receives nothing older
// than its creation, on the admin audit and the signal stream; an accepted
// backfill re-sends the history with consecutive new delivery_seq values;
// one without a reason or older than the bound is refused.
func TestNewSinkStartsAtTheHeadAndBackfillIsAudited(t *testing.T) {
	signaltest.Install(t)
	h := newRegistryHarness(t)
	ctx := context.Background()
	old := insertAudit(t, h.pool, 3, 30*24*time.Hour)
	recent := insertAudit(t, h.pool, 2, 2*time.Hour)
	// The catalogue starts with the events of the switch, which carry the
	// transaction ids of the build, and a backfill rewinds to the first row
	// in export order at or after its start. The history of this test is
	// older than the switch in that order too, as a real history is: its
	// rows take the order of their ids, ahead of the switch events.
	if _, err := h.pool.Exec(ctx, `UPDATE centry.audit_events SET export_txid = id WHERE id = ANY($1)`, append(slices.Clone(old), recent...)); err != nil {
		t.Fatal(err)
	}
	oldSignal := appendTyped(t, h.pool, 9, "access.authz_denied", "access", securitysignal.SeverityMedium, securitysignal.DispositionRejected, time.Now().Add(-29*24*time.Hour))

	receiver := exporttest.NewWebhookReceiver(t, registryKey)
	svc, audits := h.boot(t, map[string]string{EnvSecuritySignals: "true"}, signalEntry("siem", receiver.URL(), ""))
	relays, err := svc.relays()
	if err != nil {
		t.Fatal(err)
	}
	_ = audits
	// drainUntilDelivered runs every relay until the receiver holds each of
	// ids. The admin audit stream is read in commit order: a row waits while
	// any transaction that could still add an earlier one is open, and on a
	// shared database other tests hold such transactions, so a fixed number
	// of passes is not enough.
	drainUntilDelivered := func(ids []string) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for {
			for _, r := range relays {
				if _, err := r.Drain(ctx); err != nil {
					t.Fatal(err)
				}
			}
			done := true
			for _, id := range ids {
				if receiver.Delivered(id) == 0 {
					done = false
				}
			}
			if done {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("the receiver did not get %v", ids)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	// The first pass takes the new sink's start positions, at the head;
	// a marker event written after it proves the sink is live before the
	// history is checked.
	for _, r := range relays {
		if _, err := r.Drain(ctx); err != nil {
			t.Fatal(err)
		}
	}
	marker := insertAudit(t, h.pool, 1, 0)
	drainUntilDelivered(eventIDs(marker))
	for _, id := range append(eventIDs(old), eventIDs(recent)...) {
		if receiver.Delivered(id) != 0 {
			t.Fatalf("a new sink received history: %s", id)
		}
	}
	if receiver.Delivered(oldSignal) != 0 {
		t.Fatal("a new sink received a signal of the history")
	}
	fresh := insertAudit(t, h.pool, 1, 0)
	drainUntilDelivered(eventIDs(fresh))
	if receiver.Delivered(eventIDs(fresh)[0]) != 1 {
		t.Fatal("a new sink received a new event more than once")
	}

	var sinkID string
	if err := h.pool.QueryRow(ctx, `SELECT id::text FROM elitea_runtime.audit_export_sinks WHERE name = 'siem'`).Scan(&sinkID); err != nil {
		t.Fatal(err)
	}
	var recorded int
	backfills := &BackfillService{DB: h.pool, AdminAudit: countingRecorder{n: &recorded},
		MaxAge: func() (time.Duration, error) { return 7 * 24 * time.Hour, nil }}
	actor := SinkActor{UserID: objectids.UserIDFromTestNumber(1)}
	var refusal *BackfillError
	if _, err := backfills.RequestBackfill(ctx, sinkID, time.Now().Add(-3*time.Hour), "  ", actor); !errors.As(err, &refusal) || refusal.Code != BackfillReasonRequired {
		t.Fatalf("a backfill without a reason: %v", err)
	}
	if _, err := backfills.RequestBackfill(ctx, sinkID, time.Now().Add(-8*24*time.Hour), "incident 42", actor); !errors.As(err, &refusal) || refusal.Code != BackfillTooOld {
		t.Fatalf("a backfill older than the bound: %v", err)
	}
	if n := len(signaltest.SignalsOf(t, h.pool, securitysignal.TypeSinkChanged)); n != 0 || recorded != 0 {
		t.Fatalf("a refused backfill raised %d signals and %d admin audit rows", n, recorded)
	}
	_, seqsBefore := receivedSignals(t, receiver)
	maxBefore := slices.Max(append(receiver.DeliverySeqs(t), seqsBefore...))
	res, err := backfills.RequestBackfill(ctx, sinkID, time.Now().Add(-3*time.Hour), "incident 42", actor)
	if err != nil || res.Positions == 0 {
		t.Fatalf("an accepted backfill: %+v %v", res, err)
	}
	if recorded != 1 {
		t.Fatalf("%d admin audit rows for the backfill, want 1", recorded)
	}
	raised := signaltest.SignalsOf(t, h.pool, securitysignal.TypeSinkChanged)
	if len(raised) != 1 || !slices.Contains(raised[0].Labels, securitysignal.LabelChange+SinkChangeBackfillRequested) {
		t.Fatalf("platform.sink_changed %+v, want one with change backfill_requested", raised)
	}
	var audited int
	if err := h.pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.security_audit_outbox WHERE event::text LIKE '%' || $1 || '%'`,
		ActionSinkBackfillRequested).Scan(&audited); err != nil || audited != 1 {
		t.Fatalf("%d backfill security audit events (%v), want 1", audited, err)
	}
	drainUntilDelivered(eventIDs(recent))
	for _, id := range eventIDs(recent) {
		if receiver.Delivered(id) != 1 {
			t.Fatalf("backfilled event %s delivered %d times, want once", id, receiver.Delivered(id))
		}
	}
	for _, id := range eventIDs(old) {
		if receiver.Delivered(id) != 0 {
			t.Fatalf("an event older than the backfill start was sent: %s", id)
		}
	}
	// The counter was not reset: the re-sent events carry new values above
	// every value before, and all values stay consecutive.
	seqs := receiver.DeliverySeqs(t)
	slices.Sort(seqs)
	for i := 1; i < len(seqs); i++ {
		if seqs[i] != seqs[i-1]+1 {
			t.Fatalf("delivery_seq %v is not consecutive", seqs)
		}
	}
	if seqs[len(seqs)-1] <= maxBefore {
		t.Fatalf("the backfill reused delivery_seq values: max %d before, %v after", maxBefore, seqs)
	}
}

// countingRecorder counts the admin audit rows recorded.
type countingRecorder struct{ n *int }

func (r countingRecorder) Record(context.Context, audit.Event) { *r.n++ }

// A sinks-file entry that states only contentLevel keeps the record's
// filter (an upgraded record's info + opt-in types) and changes only the
// level; a stated filter replaces it and keeps the content level. (The
// record holds reference, a level a later story serves, so the entry's
// metadata is a change.)
func TestSinksFileContentLevelAloneKeepsTheFilter(t *testing.T) {
	h := newRegistryHarness(t)
	ctx := context.Background()
	receiver := exporttest.NewWebhookReceiver(t, registryKey)
	h.boot(t, nil, signalEntry("siem", receiver.URL(), ""))
	if _, err := h.pool.Exec(ctx, `UPDATE elitea_runtime.audit_export_sinks
   SET min_severity = 'info', filter_types = ARRAY['resource.rate_limited','sandbox.resource_kill'],
       content_level = 'reference' WHERE name = 'siem'`); err != nil {
		t.Fatal(err)
	}
	read := func() (string, []string, string) {
		t.Helper()
		var sev, level string
		var types []string
		if err := h.pool.QueryRow(ctx, `SELECT min_severity, coalesce(filter_types, '{}'), content_level
  FROM elitea_runtime.audit_export_sinks WHERE name = 'siem'`).Scan(&sev, &types, &level); err != nil {
			t.Fatal(err)
		}
		return sev, types, level
	}
	h.boot(t, nil, strings.TrimSuffix(signalEntry("siem", receiver.URL(), ""), "}")+`,"contentLevel":"metadata"}`)
	if sev, types, level := read(); sev != "info" || len(types) != 2 || level != "metadata" {
		t.Fatalf("contentLevel alone reset the filter: %s %v %s", sev, types, level)
	}
	h.boot(t, nil, signalEntry("siem", receiver.URL(), `{"minSeverity":"medium"}`))
	if sev, types, level := read(); sev != "medium" || len(types) != 0 || level != "metadata" {
		t.Fatalf("a stated filter: %s %v %s, want medium, no types, metadata", sev, types, level)
	}
}

// A backfill of a sink the relay has not started yet is refused and audits
// nothing; a backfill waits for a batch that holds the sink lock; a start
// in the legacy range (export_txid 0) re-sends the legacy rows.
func TestBackfillNotStartedLockAndLegacyRows(t *testing.T) {
	signaltest.Install(t)
	h := newRegistryHarness(t)
	ctx := context.Background()
	legacy := insertAudit(t, h.pool, 2, 3*time.Hour)
	if _, err := h.pool.Exec(ctx, `UPDATE centry.audit_events SET export_txid = 0 WHERE id = ANY($1)`, legacy); err != nil {
		t.Fatal(err)
	}
	receiver := exporttest.NewWebhookReceiver(t, registryKey)
	_, relay := h.boot(t, nil, signalEntry("siem", receiver.URL(), ""))
	var sinkID string
	if err := h.pool.QueryRow(ctx, `SELECT id::text FROM elitea_runtime.audit_export_sinks WHERE name = 'siem'`).Scan(&sinkID); err != nil {
		t.Fatal(err)
	}
	var recorded int
	backfills := &BackfillService{DB: h.pool, AdminAudit: countingRecorder{n: &recorded}}
	actor := SinkActor{UserID: objectids.UserIDFromTestNumber(1)}
	var refusal *BackfillError
	if _, err := backfills.RequestBackfill(ctx, sinkID, time.Now().Add(-4*time.Hour), "incident 7", actor); !errors.As(err, &refusal) || refusal.Code != BackfillNotStarted {
		t.Fatalf("a backfill before the first pass: %v", err)
	}
	if recorded != 0 || len(signaltest.SignalsOf(t, h.pool, securitysignal.TypeSinkChanged)) != 0 {
		t.Fatal("a refused backfill was audited")
	}
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range eventIDs(legacy) {
		if receiver.Delivered(id) != 0 {
			t.Fatalf("a new sink received a legacy row: %s", id)
		}
	}

	// A batch in flight holds the sink lock: the backfill waits for it.
	release, err := trySinkSession(ctx, h.pool, "siem")
	if err != nil {
		t.Fatal(err)
	}
	// Released once, here or at cleanup: a held session would keep the
	// pool from closing after a failure.
	unlock := sync.OnceFunc(release)
	t.Cleanup(unlock)
	done := make(chan error, 1)
	go func() {
		_, err := backfills.RequestBackfill(ctx, sinkID, time.Now().Add(-4*time.Hour), "incident 7", actor)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the backfill did not wait for the sink lock: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	unlock()
	if err := <-done; err != nil {
		t.Fatalf("the backfill after the lock was released: %v", err)
	}
	drainFor(t, relay, eventIDs(legacy), receiver)
}
