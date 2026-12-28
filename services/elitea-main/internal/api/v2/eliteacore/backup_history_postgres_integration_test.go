package eliteacore_test

// The run history of a project backup (issue 3920, step F). Past runs come back
// as history only: a line in restored_run_history, in a table that nothing reads
// to run, resume, retry, bill or count. Each test names the check whose removal
// makes it fail. They run on the converted (GUID) schema.

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
)

func seedHistory(t *testing.T, h *hostileHarness) {
	t.Helper()
	ctx := context.Background()
	var app string
	if err := h.pool.QueryRow(ctx, `SELECT id::text FROM `+schemaOf(1)+`.applications ORDER BY id LIMIT 1`).Scan(&app); err != nil {
		t.Fatal(err)
	}
	mustExec(t, h.pool, `INSERT INTO `+schemaOf(1)+`.eval_datasets (name, application_id) VALUES ('history set', $1::uuid)`, app)
	run := func(status, errorText string, done, total int) {
		mustExec(t, h.pool, `INSERT INTO `+schemaOf(1)+`.eval_runs
			(dataset_id, application_id, status, progress_done, progress_total, headline_score, error, started_at, finished_at, heartbeat_at)
			SELECT id, $1::uuid, $2, $3, $4, 80.5, $5, now() - interval '2 hours', now() - interval '1 hour', now() FROM `+schemaOf(1)+`.eval_datasets WHERE name = 'history set'`,
			app, status, done, total, errorText)
	}
	run("finished", "", 3, 3)
	run("errored", "the call failed with password="+canaryPassword, 1, 3)
	run("running", "", 1, 3)
	mustExec(t, h.pool, `INSERT INTO public.pipeline_runs (execution_id, project_id, application_id, version_id, conversation_uuid, origin, error_summary)
		SELECT 'exec-history-1', $1::text, a.id, v.id, 'c1', 'Webhook', '' FROM `+schemaOf(1)+`.applications a
		JOIN `+schemaOf(1)+`.application_versions v ON v.application_id = a.id LIMIT 1`, projectOf(1).String())
}

func historyHarness(t *testing.T) (*hostileHarness, *bytes.Buffer) {
	t.Helper()
	h := newHostileHarness(t)
	var logs bytes.Buffer
	h.service.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	h.service.History = eliteacore.NewBackupSource(eliteacore.NewHandler(h.pool))
	seedHistory(t, h)
	return h, &logs
}

// Without the run history reader the category is not buildable; without the
// status filter the running run would be carried; without the scanner the
// password of an error text would be in the archive.
func TestRunHistoryIsBackedUpFinishedAndScanned(t *testing.T) {
	h, logs := historyHarness(t)
	cats := []projectbackup.Category{projectbackup.CategoryDefinitions, projectbackup.CategoryRunHistory}
	job, err := queueSecretsBackup(t, h, cats, "")
	if err != nil || job.State != projectbackup.StateSucceeded || job.ArchiveID == nil {
		t.Fatalf("backup: %v %+v", err, job)
	}
	archive, err := h.service.Store.Archive(context.Background(), h.source, *job.ArchiveID)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := h.service.OpenArchive(context.Background(), h.source, archive, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	if opened.Manifest.Count(projectbackup.CategoryRunHistory) != 3 {
		t.Fatalf("the manifest counts %d runs, want 3 (two finished eval runs and one pipeline run): %+v",
			opened.Manifest.Count(projectbackup.CategoryRunHistory), opened.Manifest.Categories)
	}
	data, err := opened.Reader.ReadAll(projectbackup.HistoryName, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte(canaryPassword)) {
		t.Error("a password of an error text is in the archive")
	}
	if strings.Contains(string(data), `"running"`) {
		t.Error("a run that is still running was carried")
	}
	// A next backup of the restored project carries the restored history on.
	carried := 0
	if err := lister.History(ctx, projectOf(2), func(projectbackup.HistoryRecord) error { carried++; return nil }); err != nil {
		t.Fatal(err)
	}
	if carried != 3 {
		t.Errorf("a backup of the restored project carries %d runs of history, want 3", carried)
	}
	if place := h.leaks(t, logs, canaryPassword); len(place) > 0 {
		t.Errorf("the password is in a row, an audit event or a log: %v", place)
	}
}

// A restored run must never be something that runs. Writing into the eval tables
// or the pipeline run table (or the kernel) would make these counts move.
func TestRestoredRunsAreHistoryOnly(t *testing.T) {
	h, logs := historyHarness(t)
	ctx := context.Background()
	cats := []projectbackup.Category{projectbackup.CategoryDefinitions, projectbackup.CategoryRunHistory}
	job, err := queueSecretsBackup(t, h, cats, "")
	if err != nil || job.ArchiveID == nil {
		t.Fatalf("backup: %v %+v", err, job)
	}
	archive, err := h.service.Store.Archive(ctx, h.source, *job.ArchiveID)
	if err != nil {
		t.Fatal(err)
	}
	var before int
	if err := h.pool.QueryRow(ctx, `SELECT count(*) FROM public.pipeline_runs`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	done := restoreSecrets(t, h, archive, cats, "")
	if done.State != projectbackup.StateSucceeded {
		t.Fatalf("restore: state %s reason %q", done.State, done.ErrorReason)
	}
	if n := h.count(t, `SELECT count(*) FROM %s.restored_run_history`); n != 3 {
		t.Fatalf("%d runs of history restored, want 3", n)
	}
	for _, query := range []string{
		`SELECT count(*) FROM %s.eval_runs`,
		`SELECT count(*) FROM %s.eval_case_runs`,
		`SELECT count(*) FROM %s.pipeline_schedules`,
	} {
		if n := h.count(t, query); n != 0 {
			t.Errorf("a restored run reached a table that runs things (%d rows): %s", n, query)
		}
	}
	var after int
	if err := h.pool.QueryRow(ctx, `SELECT count(*) FROM public.pipeline_runs`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("a restored run was written into pipeline_runs (%d new rows)", after-before)
	}
	if n := h.count(t, `SELECT count(*) FROM %s.restored_run_history WHERE application_id IS NOT NULL AND application_id NOT IN (SELECT id FROM %[1]s.applications)`); n != 0 {
		t.Errorf("%d runs point to an agent that the restore did not make", n)
	}
	lister := eliteacore.NewBackupSource(eliteacore.NewHandler(h.pool))
	listed, err := lister.RestoredHistory(ctx, projectOf(2), 100)
	if err != nil || len(listed) != 3 {
		t.Fatalf("listed %d runs, err %v", len(listed), err)
	}
	if place := h.leaks(t, logs, canaryPassword); len(place) > 0 {
		t.Errorf("the password is in a row, an audit event or a log: %v", place)
	}
}
