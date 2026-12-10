package repos

// Removing an operator sink from the sinks file (ADR-0058 E4.1a, issue
// 2388) deletes its record at the next boot, and with it its run_steps
// positions (ON DELETE CASCADE), so the run step retention and DeleteRun
// stop waiting for it. Runs against a real PostgreSQL.

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/runevidence"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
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
	seedEgressExecution(t, pool, "exec-rs-removed-operator-sink", 3, 31)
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
	if runs, err := store.ExpiredRuns(ctx, 3, cutoff, wait, 10); err != nil || len(runs) != 0 {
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
	if runs, err := store.ExpiredRuns(ctx, 3, cutoff, wait, 10); err != nil || len(runs) != 1 {
		t.Fatalf("expired runs after removing siem_us = %v, %v; want the run", runs, err)
	}
	if deleted, err := store.DeleteRun(ctx, "exec-rs-removed-operator-sink", cutoff, wait); err != nil || !deleted {
		t.Fatalf("DeleteRun after removing siem_us = %v, %v; want deleted", deleted, err)
	}
}
