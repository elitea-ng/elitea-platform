package repos

// Removing an operator sink from the sinks file (ADR-0058 E4.1a, issue
// 2388) deletes its record at the next boot, and with it its run_steps
// positions (ON DELETE CASCADE), so the run step retention and DeleteRun
// stop waiting for it. Runs against a real PostgreSQL.

import (
	"context"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/runevidence"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/ocsf"
)

// bootOperatorSinks builds the audit export from a sinks file of OTLP
// sinks (no secret file needed), as elitea-main does at boot, and returns
// the run_steps sink names retention waits for.
func bootOperatorSinks(t *testing.T, pool interface {
	auditexport.DB
	auditexport.TxBeginner
}, names ...string) []string {
	t.Helper()
	entries := ""
	for i, name := range names {
		if i > 0 {
			entries += ","
		}
		entries += fmt.Sprintf(`{"name":%q,"type":"otlp","endpoint":"https://otel.example.invalid"}`, name)
	}
	path := filepath.Join(t.TempDir(), "sinks.json")
	if err := os.WriteFile(path, []byte(`{"secretsDir":"","sinks":[`+entries+`]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{auditexport.EnvSinksFile: path}
	cfg, err := auditexport.ConfigFromEnv(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	if err != nil {
		t.Fatal(err)
	}
	if err := ocsf.RegisterWebhookFormat(); err != nil {
		t.Fatal(err)
	}
	svc, err := auditexport.Build(context.Background(), cfg, auditexport.Deps{DB: pool, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	return cfg.RunStepsSinks()
}

func TestRunStepsRetentionStopsWaitingForARemovedOperatorSink(t *testing.T) {
	pool, store, service, _ := setUpRunSteps(t)
	ctx := context.Background()
	seedEgressExecution(t, pool, "exec-rs-removed-operator-sink", objectids.ProjectIDFromTestNumber(3), objectids.ApplicationIDFromTestNumber(31))
	if _, err := service.Report(ctx, "exec-rs-removed-operator-sink", 1, twoToolsAndARetrieval()); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.run_step_heads SET updated_at = $1`, time.Now().Add(-10*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.run_steps SET inputs_object_key = NULL, outputs_object_key = NULL`); err != nil {
		t.Fatal(err)
	}
	sinks := bootOperatorSinks(t, pool, "siem_eu", "siem_us")
	// siem_us's relay started before the run: its position is behind it.
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.audit_export_cursors (stream, sink_id, last_txid, last_id)
SELECT 'run_steps', id, 0, 0 FROM elitea_runtime.audit_export_sinks WHERE name = 'siem_us'`); err != nil {
		t.Fatal(err)
	}
	cutoff := time.Now().Add(-7 * 24 * time.Hour)
	wait := runevidence.ExportWait{Sinks: sinks}
	if runs, err := store.ExpiredRuns(ctx, objectids.ProjectIDFromTestNumber(3), cutoff, wait, 10); err != nil || len(runs) != 0 {
		t.Fatalf("expired runs with siem_us behind = %v, %v; want none", runs, err)
	}
	if deleted, err := store.DeleteRun(ctx, "exec-rs-removed-operator-sink", cutoff, wait); err != nil || deleted {
		t.Fatalf("DeleteRun with siem_us behind = %v, %v; want held", deleted, err)
	}

	// The next boot's sinks file no longer lists siem_us.
	sinks = bootOperatorSinks(t, pool, "siem_eu")
	var records, positions int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.audit_export_sinks WHERE name = 'siem_us'`).Scan(&records); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.audit_export_cursors WHERE stream = 'run_steps'`).Scan(&positions); err != nil {
		t.Fatal(err)
	}
	if records != 0 || positions != 0 {
		t.Fatalf("after removing siem_us: %d records, %d run_steps positions; want none", records, positions)
	}
	wait = runevidence.ExportWait{Sinks: sinks}
	if runs, err := store.ExpiredRuns(ctx, objectids.ProjectIDFromTestNumber(3), cutoff, wait, 10); err != nil || len(runs) != 1 {
		t.Fatalf("expired runs after removing siem_us = %v, %v; want the run", runs, err)
	}
	if deleted, err := store.DeleteRun(ctx, "exec-rs-removed-operator-sink", cutoff, wait); err != nil || !deleted {
		t.Fatalf("DeleteRun after removing siem_us = %v, %v; want deleted", deleted, err)
	}
}

// While the export serves administrator sinks (ADR-0058 E4.3a), an enabled
// administrator sink that is behind holds an expired run like an operator
// sink, and a run the export grace releases records its loss. With the
// switch off, or the sink disabled, it holds nothing.
func TestRunStepsRetentionWaitsForAnAdministratorSink(t *testing.T) {
	pool, store, service, _ := setUpRunSteps(t)
	ctx := context.Background()
	seedEgressExecution(t, pool, "exec-rs-admin-sink", objectids.ProjectIDFromTestNumber(3), objectids.ApplicationIDFromTestNumber(31))
	if _, err := service.Report(ctx, "exec-rs-admin-sink", 1, twoToolsAndARetrieval()); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.run_step_heads SET updated_at = $1`, time.Now().Add(-10*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.run_steps SET inputs_object_key = NULL, outputs_object_key = NULL`); err != nil {
		t.Fatal(err)
	}
	var sinkID string
	if err := pool.QueryRow(ctx, `
INSERT INTO elitea_runtime.audit_export_sinks (name, type, origin, target)
VALUES ('admin_siem', 'webhook', 'administrator', 'https://siem.acme.example/in') RETURNING id::text`).Scan(&sinkID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.audit_export_cursors (stream, sink_id, last_txid, last_id) VALUES ('run_steps', $1::uuid, 0, 0)`, sinkID); err != nil {
		t.Fatal(err)
	}
	served := auditexport.Config{AuditEvents: true, RunSteps: true, AdministratorSinks: true,
		AllowedTargets: []auditexport.AllowedTarget{{Host: "siem.acme.example"}}}
	cutoff := time.Now().Add(-7 * 24 * time.Hour)
	wait := runevidence.ExportWait{Sinks: served.RunStepsSinks()}
	if runs, err := store.ExpiredRuns(ctx, objectids.ProjectIDFromTestNumber(3), cutoff, wait, 10); err != nil || len(runs) != 0 {
		t.Fatalf("expired runs with the administrator sink behind = %v, %v; want none", runs, err)
	}
	if deleted, err := store.DeleteRun(ctx, "exec-rs-admin-sink", cutoff, wait); err != nil || deleted {
		t.Fatalf("DeleteRun with the administrator sink behind = %v, %v; want held", deleted, err)
	}
	// The switch off: the export does not serve it, so it holds nothing.
	off := served
	off.AdministratorSinks = false
	if runs, err := store.ExpiredRuns(ctx, objectids.ProjectIDFromTestNumber(3), cutoff, runevidence.ExportWait{Sinks: off.RunStepsSinks()}, 10); err != nil || len(runs) != 1 {
		t.Fatalf("expired runs with the switch off = %v, %v; want the run", runs, err)
	}
	// The grace ends: the run goes and the loss names the sink.
	past := runevidence.ExportWait{Sinks: served.RunStepsSinks(), Until: time.Now().Add(-8 * 24 * time.Hour)}
	if deleted, err := store.DeleteRun(ctx, "exec-rs-admin-sink", cutoff, past); err != nil || !deleted {
		t.Fatalf("DeleteRun past the grace = %v, %v; want deleted", deleted, err)
	}
	var lost int
	if err := pool.QueryRow(ctx, `SELECT coalesce(sum(rows), 0) FROM elitea_runtime.audit_export_expiry_losses
 WHERE stream = 'run_steps' AND sink_name = 'admin_siem'`).Scan(&lost); err != nil || lost == 0 {
		t.Fatalf("the administrator sink's loss: %d rows, %v; want the steps it had not received", lost, err)
	}
}
