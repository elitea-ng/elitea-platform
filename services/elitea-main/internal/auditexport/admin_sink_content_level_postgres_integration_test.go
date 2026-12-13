package auditexport

// The content level of an administrator sink (ADR-0058 E4.3a with E7.1a,
// issues 2390, 2429 and 2684): the sink service stores the level the
// administrator chose (excerpt too, now that the export builds one) and
// refuses a level outside the three, and the signal relay, built by Build
// from the deployment's configuration, gives a reference sink a token under
// the platform ceiling. Requires ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport/exporttest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

// adminSignalRelay is the signal relay Build makes for the administrator
// sinks, with the reference signer.
func (h *sinkStoreHarness) adminSignalRelay(t *testing.T, signer securitysignal.ReferenceSigner) *AuditEventsRelay {
	t.Helper()
	values := map[string]string{EnvAuditEvents: "false", EnvRunSteps: "false", EnvSecuritySignals: "true",
		EnvAdministratorSinksEnabled: "true"}
	cfg := h.bootConfig(t, values)
	svc, err := Build(context.Background(), cfg, Deps{DB: h.pool, Logger: h.logger,
		SinkSecrets: SealedSinkSecrets{DB: h.pool, Sealer: h.sealer}, ReferenceSigner: signer})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close(context.Background()) })
	relays, err := svc.relays()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range relays {
		if r.spec.stream == StreamSecuritySignals {
			r.cfg.BatchSize = 50
			t.Cleanup(r.Close)
			return r
		}
	}
	t.Fatal("no signal relay")
	return nil
}

// receivedSignal is the signal part of one event the receiver holds.
func receivedSignal(t *testing.T, receiver *exporttest.WebhookReceiver, eventID string) *Signal {
	t.Helper()
	for _, body := range receiver.AllBodies() {
		var batch struct {
			Events []Event `json:"events"`
		}
		if err := json.Unmarshal(body, &batch); err != nil {
			t.Fatal(err)
		}
		for i := range batch.Events {
			if batch.Events[i].EventID == eventID && batch.Events[i].Signal != nil {
				return batch.Events[i].Signal
			}
		}
	}
	t.Fatalf("the receiver holds no signal %s", eventID)
	return nil
}

func TestAdministratorSinkContentLevel(t *testing.T) {
	signaltest.Install(t)
	h := newSinkStoreHarness(t, nil)
	ctx := context.Background()
	if _, err := h.pool.Exec(ctx, `
CREATE TABLE IF NOT EXISTS centry.platform_config (
    section VARCHAR(64) NOT NULL, key VARCHAR(128) NOT NULL, value JSONB NOT NULL,
    updated_at TIMESTAMP NOT NULL DEFAULT now(), updated_by VARCHAR(255), PRIMARY KEY (section, key))`); err != nil {
		t.Fatal(err)
	}
	receiver := exporttest.NewWebhookReceiver(t, registryKey)
	on := true

	// A level outside the three is refused at create and at update; nothing
	// is written.
	in := webhookInput("admin_verbatim", receiver.URL())
	in.ContentLevel, in.SignalsEnabled = "verbatim", &on
	var refusal *SinkError
	if _, err := h.svc.Create(ctx, in, h.actor()); !errors.As(err, &refusal) || refusal.Code != SinkErrInvalidDefinition {
		t.Fatalf("an unknown level at create: %v", err)
	}
	var rows int
	if err := h.pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.audit_export_sinks WHERE name = 'admin_verbatim'`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("a refused create left %d rows (%v)", rows, err)
	}

	// excerpt is stored at create and at update (issue 2684).
	in = webhookInput("admin_excerpt", receiver.URL())
	in.ContentLevel, in.SignalsEnabled = ContentLevelExcerpt, &on
	excerptSink, err := h.svc.Create(ctx, in, h.actor())
	if err != nil {
		t.Fatalf("an excerpt create: %v", err)
	}
	var stored string
	if err := h.pool.QueryRow(ctx, `SELECT content_level FROM elitea_runtime.audit_export_sinks WHERE id = $1::uuid`, excerptSink.ID).Scan(&stored); err != nil || stored != ContentLevelExcerpt {
		t.Fatalf("the excerpt sink's stored level is %q (%v)", stored, err)
	}
	if err := h.svc.Delete(ctx, excerptSink.ID, h.actor(), ""); err != nil {
		t.Fatal(err)
	}

	in = webhookInput("admin_reference", receiver.URL())
	in.ContentLevel, in.SignalsEnabled = ContentLevelReference, &on
	created, err := h.svc.Create(ctx, in, h.actor())
	if err != nil {
		t.Fatal(err)
	}
	unknown, excerpt, reference := "verbatim", ContentLevelExcerpt, ContentLevelReference
	if _, err := h.svc.Update(ctx, created.ID, SinkPatch{ContentLevel: &unknown}, h.actor()); !errors.As(err, &refusal) || refusal.Code != SinkErrInvalidDefinition {
		t.Fatalf("an unknown level at update: %v", err)
	}
	if _, err := h.svc.Update(ctx, created.ID, SinkPatch{ContentLevel: &excerpt}, h.actor()); err != nil {
		t.Fatalf("an excerpt update: %v", err)
	}
	if err := h.pool.QueryRow(ctx, `SELECT content_level FROM elitea_runtime.audit_export_sinks WHERE id = $1::uuid`, created.ID).Scan(&stored); err != nil || stored != ContentLevelExcerpt {
		t.Fatalf("the updated level is %q (%v), want excerpt", stored, err)
	}
	// Back to reference for the token checks below.
	if _, err := h.svc.Update(ctx, created.ID, SinkPatch{ContentLevel: &reference}, h.actor()); err != nil {
		t.Fatal(err)
	}

	// Under a reference ceiling the administrator sink gets a token that
	// verifies and names the signal's row; a signal with no step gets the
	// label instead.
	if _, err := h.pool.Exec(ctx, `INSERT INTO centry.platform_config (section, key, value, updated_at) VALUES ('security_signals', 'content_level_ceiling', '"reference"', now() AT TIME ZONE 'UTC')`); err != nil {
		t.Fatal(err)
	}
	signer := newTestSigner(t)
	relay := h.adminSignalRelay(t, signer)
	if _, err := relay.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	step := insertStep(t, h.pool, "exec-admin", 1, false)
	withStep := appendStepSignal(t, h.pool, "exec-admin", step.String()+":outputs")
	direct := appendStepSignal(t, h.pool, "", "")
	deadline := time.Now().Add(30 * time.Second)
	for receiver.Delivered(withStep) == 0 || receiver.Delivered(direct) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the administrator sink did not receive the signals")
		}
		if _, err := relay.Drain(ctx); err != nil {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	got := receivedSignal(t, receiver, withStep)
	ref, err := securitysignal.ReferenceCodec{Keys: signer}.Verify(refOf(got), time.Now())
	if err != nil || ref.RunID != "exec-admin" || ref.StepID != step || ref.Side != securitysignal.SideOutputs {
		t.Fatalf("the administrator sink's reference: %+v %v", ref, err)
	}
	var rowID int64
	if err := h.pool.QueryRow(ctx, `SELECT id FROM elitea_runtime.security_signals WHERE event_id = $1::uuid`, withStep).Scan(&rowID); err != nil || ref.SignalID != rowID {
		t.Fatalf("the token names row %d, the signal is row %d (%v)", ref.SignalID, rowID, err)
	}
	if plain := receivedSignal(t, receiver, direct); refOf(plain) != "" || len(contentLabels(plain)) != 1 || contentLabels(plain)[0] != securitysignal.LabelContentUnavailable+securitysignal.ContentUnavailableNoStepContent {
		t.Fatalf("a signal with no step: ref %q labels %v", refOf(plain), plain.Labels)
	}
}
