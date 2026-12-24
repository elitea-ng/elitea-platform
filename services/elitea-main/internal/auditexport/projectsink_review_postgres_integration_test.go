package auditexport

// Project export sinks (E4.13a, issue 2400) where the setting meets the
// rest of the export: the posture, a narrowing write while the setting is
// off, a deleted project's sinks (audited, dead letters gone, no wait for a
// checkpoint no relay can send), a failed settings read, and the delivery
// checkpoint of a global chain under a break. Requires
// ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"errors"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport/exporttest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

func postureReasons(t *testing.T, h *projectSinkHarness) []string {
	t.Helper()
	rows, err := ReadPosture(context.Background(), h.pool, PostureConfig{SignalsGate: true, AdministratorSinks: true})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range rows {
		out = append(out, r.Reason+":"+r.Sink)
	}
	return out
}

// A project sink alone never answers no_checkpoint_receiver (it receives
// only its own project's checkpoints), and while the setting is off it is
// not read as served at all.
func TestPostureCountsNoProjectSinkAsTheCheckpointReceiver(t *testing.T) {
	signaltest.Install(t)
	h := newProjectSinkHarness(t)
	ctx := context.Background()
	h.setPlatform(t, "project_sinks_enabled", true)
	rcv := exporttest.NewWebhookReceiver(t, registryKey)
	sink, err := h.projects.Create(ctx, objectids.ProjectIDFromTestNumber(uint64(projectA)), projectWebhook("posture", rcv.URL()), h.actor())
	if err != nil {
		t.Fatal(err)
	}
	stored := ProjectSinkStoredName(objectids.ProjectIDFromInt64(projectA), "posture")
	// A failing record shows only while it is served.
	if _, err := h.pool.Exec(ctx, `UPDATE elitea_runtime.audit_export_sinks
   SET last_error_class = 'transient', last_error_at = clock_timestamp() WHERE id = $1::uuid`, sink.ID); err != nil {
		t.Fatal(err)
	}
	got := postureReasons(t, h)
	if !slices.Contains(got, PostureNoCheckpointReceive+":") {
		t.Fatalf("only a project sink: posture %v, want no_checkpoint_receiver", got)
	}
	if !slices.Contains(got, PostureSinkFailing+":"+stored) {
		t.Fatalf("the served project sink's failure is missing: %v", got)
	}
	h.setPlatform(t, "project_sinks_enabled", false)
	got = postureReasons(t, h)
	if slices.Contains(got, PostureSinkFailing+":"+stored) || !slices.Contains(got, PostureNoCheckpointReceive+":") {
		t.Fatalf("setting off: posture %v, want the project sink unread and no_checkpoint_receiver", got)
	}
	platform := exporttest.NewWebhookReceiver(t, registryKey)
	if _, err := h.svc.Create(ctx, webhookInput("platform_siem", platform.URL()), h.actor()); err != nil {
		t.Fatal(err)
	}
	if got := postureReasons(t, h); slices.Contains(got, PostureNoCheckpointReceive+":") {
		t.Fatalf("with an administrator sink: posture %v, want no no_checkpoint_receiver", got)
	}
}

// While the setting is off a project administrator can still disable a
// sink, tighten its filter, lower its content level or clear its secrets;
// a change of where or how it sends, an enable or a wider filter is
// refused with project_sinks_disabled.
func TestNarrowingProjectSinkUpdatesWhileTheSettingIsOff(t *testing.T) {
	signaltest.Install(t)
	h := newProjectSinkHarness(t)
	ctx := context.Background()
	h.setPlatform(t, "project_sinks_enabled", true)
	rcv := exporttest.NewWebhookReceiver(t, registryKey)
	in := projectWebhook("narrow", rcv.URL())
	in.Filter = &StoredFilter{MinSeverity: "low"}
	sink, err := h.projects.Create(ctx, objectids.ProjectIDFromTestNumber(uint64(projectA)), in, h.actor())
	if err != nil {
		t.Fatal(err)
	}
	h.setPlatform(t, "project_sinks_enabled", false)
	refused := []ProjectSinkPatch{
		{Enabled: ptr(true)},
		{Target: ptr(rcv.URL() + "/other")},
		{Options: &map[string]any{}},
		{IdentityMode: ptr(IdentityIdentified)},
	}
	for i, patch := range refused {
		var refusal *SinkError
		if _, err := h.projects.Update(ctx, objectids.ProjectIDFromTestNumber(uint64(projectA)), sink.ID, patch, h.actor()); !errors.As(err, &refusal) || refusal.Code != SinkErrProjectSinksDisabled {
			t.Fatalf("refused patch %d with the setting off: %v", i, err)
		}
	}
	tighter, err := h.projects.Update(ctx, objectids.ProjectIDFromTestNumber(uint64(projectA)), sink.ID, ProjectSinkPatch{Filter: &FilterPatch{MinSeverity: ptr("high")}}, h.actor())
	if err != nil || tighter.Filter.MinSeverity != "high" {
		t.Fatalf("a tighter filter with the setting off: %+v %v", tighter.Filter, err)
	}
	var refusal *SinkError
	if _, err := h.projects.Update(ctx, objectids.ProjectIDFromTestNumber(uint64(projectA)), sink.ID, ProjectSinkPatch{Filter: &FilterPatch{MinSeverity: ptr("low")}}, h.actor()); !errors.As(err, &refusal) || refusal.Code != SinkErrProjectSinksDisabled {
		t.Fatalf("a wider filter with the setting off: %v", err)
	}
	off, err := h.projects.Update(ctx, objectids.ProjectIDFromTestNumber(uint64(projectA)), sink.ID, ProjectSinkPatch{Enabled: ptr(false)}, h.actor())
	if err != nil || off.Enabled {
		t.Fatalf("a disable with the setting off: enabled=%v %v", off.Enabled, err)
	}
	// Turned on again, the sink the administrator disabled stays off.
	h.setPlatform(t, "project_sinks_enabled", true)
	got, err := h.projects.Get(ctx, objectids.ProjectIDFromTestNumber(uint64(projectA)), sink.ID)
	if err != nil || got.Enabled {
		t.Fatalf("after the setting came back: enabled=%v %v", got.Enabled, err)
	}
}

// A deleted project's sink is removed with its config.changed event (the
// system actor, marked sink_disabled) and its dead letters; while the
// setting is off it goes at once, since no relay can send it the final
// checkpoint, so the scheduler finds no sink of the partition to wait for.
func TestADeletedProjectsSinkGoesAuditedAndWithoutItsDeadLetters(t *testing.T) {
	signaltest.Install(t)
	h := newProjectSinkHarness(t)
	ctx := context.Background()
	h.setPlatform(t, "project_sinks_enabled", true)
	rcv := exporttest.NewWebhookReceiver(t, registryKey)
	gone, err := h.projects.Create(ctx, objectids.ProjectIDFromTestNumber(uint64(projectB)), projectWebhook("gone", rcv.URL()), h.actor())
	if err != nil {
		t.Fatal(err)
	}
	stored := ProjectSinkStoredName(objectids.ProjectIDFromInt64(projectB), "gone")
	svc, relays := h.exportService(t)
	exportPass(t, svc, relays, nil, false)
	id := appendTyped(t, h.pool, projectB, "content.prompt_injection", "content", securitysignal.SeverityHigh, securitysignal.DispositionBlocked, time.Now().UTC())
	awaitExportable(t, h.pool)
	for range 2 {
		exportPass(t, svc, relays, nil, false)
	}
	if rcv.Delivered(id) == 0 {
		t.Fatal("project B's sink did not receive its signal")
	}
	if _, err := h.pool.Exec(ctx, `
INSERT INTO elitea_runtime.audit_export_dead_letters (source_ref, event_id, sink, reason, attempts, event)
VALUES ('security_signal:1', 'dead-1', $1, 'refused', 1, '{}'::jsonb)`, stored); err != nil {
		t.Fatal(err)
	}
	if _, err := h.pool.Exec(ctx, `INSERT INTO centry.project_deletions (project_id, cleanup) VALUES ($1, '{}')`, projectB); err != nil {
		t.Fatal(err)
	}
	// Served: held for the final checkpoint.
	if names, err := DeleteGoneProjectSinks(ctx, h.pool); err != nil || len(names) != 0 {
		t.Fatalf("served, before the final checkpoint: deleted %v (%v)", names, err)
	}
	// Not served: nothing can send it, so it goes now.
	h.setPlatform(t, "project_sinks_enabled", false)
	names, err := DeleteGoneProjectSinks(ctx, h.pool)
	if err != nil || !slices.Equal(names, []string{stored}) {
		t.Fatalf("setting off: deleted %v (%v), want %s", names, err, stored)
	}
	var cursors, dead int
	if err := h.pool.QueryRow(ctx, `SELECT
  (SELECT count(*) FROM elitea_runtime.audit_export_cursors WHERE stream = 'security_signal' AND partition_key = $1),
  (SELECT count(*) FROM elitea_runtime.audit_export_dead_letters WHERE sink = $2)`,
		strconv.FormatInt(projectB, 10), stored).Scan(&cursors, &dead); err != nil {
		t.Fatal(err)
	}
	if cursors != 0 || dead != 0 {
		t.Fatalf("after the delete: %d positions in the partition (the scheduler would wait), %d dead letters", cursors, dead)
	}
	events := sinkEvents(t, h.pool, gone.ID)
	data := eventData(events[len(events)-1])
	if data["action"] != ActionSinkDeleted || data["principal_ref"] != projectDeletionPrincipal {
		t.Fatalf("the removal's audit event: %v", data)
	}
	reasons, _ := data["reasons"].([]any)
	if !slices.Contains(reasons, any(securityaudit.ReasonControlDisabled+securitysignal.ChangeSinkDisabled)) {
		t.Fatalf("the removal's audit event is not marked sink_disabled: %v", reasons)
	}
}

// A failed read of the project sink settings fails the pass (the set keeps
// its instances) instead of silently serving no project sink.
func TestAFailedSettingsReadFailsTheSinkPass(t *testing.T) {
	signaltest.Install(t)
	h := newProjectSinkHarness(t)
	ctx := context.Background()
	h.setPlatform(t, "project_sinks_enabled", true)
	src := PostgresSinkSource{DB: h.pool, Origins: ServedOrigins(true)}
	if _, err := src.EnabledSinks(ctx); err != nil {
		t.Fatal(err)
	}
	// A settings table that cannot be read.
	if _, err := h.pool.Exec(ctx, `ALTER TABLE centry.platform_config RENAME COLUMN value TO value_gone`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = h.pool.Exec(context.Background(), `ALTER TABLE centry.platform_config RENAME COLUMN value_gone TO value`)
	})
	if _, err := src.EnabledSinks(ctx); err == nil {
		t.Fatal("a failed settings read served the records")
	}
}

// A project sink's delivery checkpoint of the global admin_audit chain
// carries no chain status, so a break of that chain does not make the
// checkpoint due on every pass: unchanged, it is not repeated.
func TestABrokenGlobalChainDoesNotRepeatAProjectSinksCheckpoint(t *testing.T) {
	signaltest.Install(t)
	h := newProjectSinkHarness(t)
	ctx := context.Background()
	h.setPlatform(t, "project_sinks_enabled", true)
	rcv := exporttest.NewWebhookReceiver(t, registryKey)
	if _, err := h.projects.Create(ctx, objectids.ProjectIDFromTestNumber(uint64(projectA)), projectWebhook("quiet", rcv.URL()), h.actor()); err != nil {
		t.Fatal(err)
	}
	svc, relays := h.exportService(t)
	var admin *AuditEventsRelay
	for _, r := range relays {
		if r.spec.stream == StreamAdminAudit {
			admin = r
		}
	}
	if admin == nil {
		t.Fatal("no admin_audit relay")
	}
	// Every checkpoint is due by time: only "unchanged" can skip it.
	admin.cfg.CheckpointInterval = time.Nanosecond
	exportPass(t, svc, relays, nil, false)
	seedEverything(t, h.pool, "quiet")
	for range 2 {
		exportPass(t, svc, relays, nil, false)
	}
	if _, err := h.pool.Exec(ctx, `
INSERT INTO elitea_runtime.audit_export_chain_state (stream, partition_key, broken_since_sequence, reason, signal_event_id)
VALUES ($1, '0', 1, 'link_mismatch', 'review-break') ON CONFLICT DO NOTHING`, StreamAdminAudit); err != nil {
		t.Fatal(err)
	}
	if n, err := admin.Checkpoint(ctx); err != nil || n != 1 {
		t.Fatalf("first checkpoint pass: %d, %v", n, err)
	}
	for i := range 2 {
		if n, err := admin.Checkpoint(ctx); err != nil || n != 0 {
			t.Fatalf("unchanged pass %d under a broken global chain: %d checkpoints, %v", i, n, err)
		}
	}
	assertScoped(t, "quiet", projectA, received(t, rcv))
}
