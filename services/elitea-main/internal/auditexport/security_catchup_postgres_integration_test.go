package auditexport

// The security_audit catch-up from the durable store (issue 3628, ADR-0058
// section 6), against a real PostgreSQL: an administrator sink switched off
// and on by the operator receives every security_audit event it missed,
// once, in chain order, with gap-free delivery_seq; a sink being caught up
// never holds the outbox, whether it fails or hangs; and a project sink
// with no position yet catches up with no new event. The project sink case
// is TestProjectSinksStopAndResumeWithTheSetting. Requires
// ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"io"
	"log/slog"
	"strconv"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport/exporttest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

// assertSecurityAuditChainOrder fails unless the security_audit events a
// sink received follow their chains: per partition, each is the one after
// the previous, so none is missing, repeated or out of order.
func assertSecurityAuditChainOrder(t *testing.T, name string, events []Event) {
	t.Helper()
	last := map[string]int64{}
	for _, e := range events {
		if e.Source != SourceSecurityAudit || e.Chain == nil ||
			e.EventType == EventTypeCheckpoint || e.EventType == EventTypeChainLink {
			continue
		}
		p := e.Chain.Partition
		if prev, ok := last[p]; ok && e.Chain.Sequence != prev+1 {
			t.Fatalf("sink %s: partition %s sequence %d after %d", name, p, e.Chain.Sequence, prev)
		}
		last[p] = e.Chain.Sequence
	}
}

// securityAuditIDs answers the ids of the security_audit events of events.
func securityAuditIDs(events []Event) []string {
	var out []string
	for _, e := range events {
		if e.Source == SourceSecurityAudit && e.EventType != EventTypeCheckpoint && e.EventType != EventTypeChainLink {
			out = append(out, e.EventID)
		}
	}
	return out
}

// An administrator sink while the operator switch is off is not served;
// the export goes on to the others. When it is on again the sink receives
// every security_audit event it missed, of every partition, once, in chain
// order, with gap-free delivery_seq.
func TestAdministratorSinkCatchesUpAfterTheOperatorSwitch(t *testing.T) {
	signaltest.Install(t)
	h := newProjectSinkHarness(t)
	ctx := context.Background()
	h.setPlatform(t, "project_sinks_enabled", true)
	// The project sink keeps the export running while the switch is off.
	project := exporttest.NewWebhookReceiver(t, registryKey)
	if _, err := h.projects.Create(ctx, objectids.ProjectIDFromTestNumber(uint64(projectA)), projectWebhook("keeps", project.URL()), h.actor()); err != nil {
		t.Fatal(err)
	}
	admin := exporttest.NewWebhookReceiver(t, registryKey)
	if _, err := h.svc.Create(ctx, webhookInput("admin_catchup", admin.URL()), h.actor()); err != nil {
		t.Fatal(err)
	}
	on, onRelays := h.exportService(t)
	onSecurity := h.securityRelay(t, on)
	// The operator switch (main.auditExport.administratorSinks.enabled) is
	// the served origins of the sink set (ServedOrigins), read on every
	// pass. Off alone, with only a project sink besides, is not an export
	// Build accepts, so the switch is turned on the running export's set.
	switchAdministratorSinks := func(enabled bool) {
		on.sinks.Source = PostgresSinkSource{DB: h.pool, Origins: ServedOrigins(enabled)}
	}
	exportPass(t, on, onRelays, onSecurity, false)
	before := seedEverything(t, h.pool, "before")
	for range 2 {
		exportPass(t, on, onRelays, onSecurity, false)
	}
	for _, p := range []int64{projectA, projectB, 0} {
		if admin.Delivered(before[p][2]) != 1 {
			t.Fatalf("before: the security_audit event of partition %d was not delivered once", p)
		}
	}

	switchAdministratorSinks(false)
	during := seedEverything(t, h.pool, "during")
	for range 2 {
		exportPass(t, on, onRelays, onSecurity, false)
	}
	for _, p := range []int64{projectA, projectB, 0} {
		if admin.Delivered(during[p][2]) != 0 {
			t.Fatalf("during: the security_audit event of partition %d reached the sink with the switch off", p)
		}
	}
	if project.Delivered(during[projectA][2]) != 1 {
		t.Fatal("during: the served project sink did not receive its security_audit event")
	}
	var backlog int
	if err := h.pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.security_audit_outbox WHERE exported_at IS NULL`).Scan(&backlog); err != nil || backlog != 0 {
		t.Fatalf("during: %d security_audit rows pending (%v); the switch held the outbox", backlog, err)
	}

	switchAdministratorSinks(true)
	after := seedEverything(t, h.pool, "after")
	for range 3 {
		exportPass(t, on, onRelays, onSecurity, false)
	}
	for _, p := range []int64{projectA, projectB, 0} {
		for _, id := range []string{during[p][2], after[p][2]} {
			if n := admin.Delivered(id); n != 1 {
				t.Fatalf("resume: the security_audit event %s of partition %d was delivered %d times, want once", id, p, n)
			}
		}
	}
	events := received(t, admin)
	assertSecurityAuditChainOrder(t, "admin_catchup", events)
	assertSeqsGapFree(t, "admin_catchup", events)
	// The missed events arrive before the newer ones of their partition.
	order := map[string]int{}
	for i, id := range securityAuditIDs(events) {
		order[id] = i
	}
	for _, p := range []int64{projectA, projectB, 0} {
		if order[during[p][2]] > order[after[p][2]] {
			t.Fatalf("partition %d: the missed event arrived after the newer one", p)
		}
	}
}

// blockingSink is a keepingSink whose Send can be made to wait until it is
// released (a slow receiver), saying when a send has started.
type blockingSink struct {
	keepingSink
	block   bool
	started chan struct{}
	release chan struct{}
}

func (b *blockingSink) Send(ctx context.Context, events []Event) error {
	if b.block {
		b.started <- struct{}{}
		select {
		case <-b.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return b.keepingSink.Send(ctx, events)
}

// A sink being caught up never holds the outbox for the other sinks:
// failing, the export passes succeed and the other sink receives every
// event; hanging in a catch-up send, a concurrent export pass completes
// without it. When it recovers it receives what it missed, once, in chain
// order, and then the outbox delivers to it again.
func TestACatchingUpSinkHoldsOnlyItself(t *testing.T) {
	pool := newExportPool(t)
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	one := &downableSink{keepingSink: keepingSink{name: "one"}}
	two := &blockingSink{keepingSink: keepingSink{name: "two"}, started: make(chan struct{}, 1), release: make(chan struct{})}
	failing := &downableSink{keepingSink: keepingSink{name: "three"}}
	relayFor := func(sinks ...Sink) *securityaudit.Relay {
		r, err := securityaudit.NewRelay(pool, securityaudit.RelayConfig{
			BacklogAlertThreshold: 100, BatchSize: 3, Logger: logger,
			Exporter: SecurityExporter{Sink: Fanout(sinks), DeadLetters: DeadLetterRecorder{DB: pool},
				delivery: &securityDelivery{db: pool, timeout: 30 * time.Second, logger: logger, state: &catchUpState{}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	all := relayFor(one, two, failing)
	onlyOne := relayFor(one)
	drain := func(r *securityaudit.Relay) {
		t.Helper()
		if _, err := r.Drain(ctx); err != nil {
			t.Fatalf("drain: %v", err)
		}
	}

	appendSecurityEvents(t, pool, 42, 2)
	drain(all)
	// two and three are not served: one alone settles the outbox.
	appendSecurityEvents(t, pool, 42, 4)
	appendSecurityEvents(t, pool, 43, 1)
	drain(onlyOne)

	// three fails: it is behind, so its failure holds only itself.
	failing.down = true
	appendSecurityEvents(t, pool, 42, 1)
	two.block = true
	caught := make(chan error, 1)
	go func() { caught <- all.CatchUp(ctx) }()
	<-two.started // two's catch-up send hangs, holding two's lock
	appendSecurityEvents(t, pool, 43, 1)
	drain(all) // completes while two hangs: two and three are deferred
	var backlog int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.security_audit_outbox WHERE exported_at IS NULL`).Scan(&backlog); err != nil || backlog != 0 {
		t.Fatalf("%d rows pending (%v): a sink being caught up held the outbox", backlog, err)
	}
	if got := len(securityAuditIDs(one.all())); got != 9 {
		t.Fatalf("the served sink received %d events, want 9", got)
	}
	two.block = false
	close(two.release)
	if err := <-caught; err != nil {
		t.Fatalf("a catch-up with a failing sink reported %v; it holds only that sink", err)
	}
	if len(securityAuditIDs(failing.all())) != 2 {
		t.Fatalf("the failing sink received %d events while down", len(securityAuditIDs(failing.all())))
	}

	failing.down = false
	if err := all.CatchUp(ctx); err != nil {
		t.Fatal(err)
	}
	appendSecurityEvents(t, pool, 42, 1)
	drain(all) // every sink is at the outbox again: it delivers to them
	for _, s := range []*keepingSink{&one.keepingSink, &two.keepingSink, &failing.keepingSink} {
		events := s.all()
		ids := securityAuditIDs(events)
		if len(ids) != 10 {
			t.Fatalf("sink %s received %d security_audit events, want 10", s.name, len(ids))
		}
		seen := map[string]bool{}
		for _, id := range ids {
			if seen[id] {
				t.Fatalf("sink %s received %s twice", s.name, id)
			}
			seen[id] = true
		}
		assertSecurityAuditChainOrder(t, s.name, events)
		assertSeqsGapFree(t, s.name, events)
	}
}

// A project sink that never had a position (no event of its project was
// exported while it was served) catches up the events written while
// project_sinks_enabled was off, with no new event to drive the outbox,
// and none of another project's.
func TestProjectSinkWithoutAPositionCatchesUpWithNoNewEvent(t *testing.T) {
	signaltest.Install(t)
	h := newProjectSinkHarness(t)
	ctx := context.Background()
	h.setPlatform(t, "project_sinks_enabled", true)
	rcv := exporttest.NewWebhookReceiver(t, registryKey)
	if _, err := h.projects.Create(ctx, objectids.ProjectIDFromTestNumber(uint64(projectB)), projectWebhook("late", rcv.URL()), h.actor()); err != nil {
		t.Fatal(err)
	}
	platform := exporttest.NewWebhookReceiver(t, registryKey)
	if _, err := h.svc.Create(ctx, webhookInput("platform_siem", platform.URL()), h.actor()); err != nil {
		t.Fatal(err)
	}
	svc, relays := h.exportService(t)
	h.setPlatform(t, "project_sinks_enabled", false)
	security := h.securityRelay(t, svc)
	during := seedEverything(t, h.pool, "during")
	exportPass(t, svc, relays, security, false)
	if rcv.Delivered(during[projectB][2]) != 0 {
		t.Fatal("the project sink received an event with the setting off")
	}

	h.setPlatform(t, "project_sinks_enabled", true)
	// No new security_audit event: only the catch-up runs.
	if err := security.CatchUp(ctx); err != nil {
		t.Fatal(err)
	}
	if n := rcv.Delivered(during[projectB][2]); n != 1 {
		t.Fatalf("the missed event was delivered %d times, want once", n)
	}
	for _, p := range []int64{projectA, 0} {
		if rcv.Delivered(during[p][2]) != 0 {
			t.Fatalf("the security_audit event of partition %s reached the project sink", strconv.FormatInt(p, 10))
		}
	}
	events := received(t, rcv)
	assertScoped(t, "late", projectB, events)
	assertSecurityAuditChainOrder(t, "late", events)
	assertSeqsGapFree(t, "late", events)
}

// An operator sink the operator removed (its record kept for its dead
// letters, disabled, its positions deleted, as retireOperatorSinks does) and
// configured again starts at the newest row, as a new sink: the catch-up
// never sends it what was written while it was removed, nor its history.
func TestAReconfiguredOperatorSinkReplaysNothing(t *testing.T) {
	pool := newExportPool(t)
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	one := &downableSink{keepingSink: keepingSink{name: "one"}}
	back := &downableSink{keepingSink: keepingSink{name: "back"}}
	relayFor := func(sinks ...Sink) *securityaudit.Relay {
		r, err := securityaudit.NewRelay(pool, securityaudit.RelayConfig{
			BacklogAlertThreshold: 100, BatchSize: 3, Logger: logger,
			Exporter: SecurityExporter{Sink: Fanout(sinks), DeadLetters: DeadLetterRecorder{DB: pool},
				delivery: &securityDelivery{db: pool, timeout: 30 * time.Second, logger: logger, state: &catchUpState{}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	both, onlyOne := relayFor(one, back), relayFor(one)
	appendSecurityEvents(t, pool, 42, 2)
	if _, err := both.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	// The operator removes it.
	if _, err := pool.Exec(ctx, `
UPDATE elitea_runtime.audit_export_sinks SET enabled = false, updated_at = clock_timestamp() WHERE name = 'back'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
DELETE FROM elitea_runtime.audit_export_cursors c USING elitea_runtime.audit_export_sinks k
 WHERE c.sink_id = k.id AND k.name = 'back'`); err != nil {
		t.Fatal(err)
	}
	appendSecurityEvents(t, pool, 42, 3)
	appendSecurityEvents(t, pool, 43, 1)
	if _, err := onlyOne.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	// Configured again: the next send re-enables the record (ensureSinksSQL).
	appendSecurityEvents(t, pool, 42, 1)
	if _, err := both.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if err := both.CatchUp(ctx); err != nil {
		t.Fatal(err)
	}
	if got := len(securityAuditIDs(back.all())); got != 3 {
		t.Fatalf("the reconfigured sink received %d security_audit events, want its 2 before removal and the 1 after", got)
	}
}
