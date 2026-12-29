package projectbackup_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
)

func queueRestore(t *testing.T, store *projectbackup.Store, project, person, target string) projectbackup.Job {
	t.Helper()
	job, err := store.CreateJob(context.Background(), projectbackup.NewJob{
		ID: uuid.NewString(), Project: project, Kind: projectbackup.KindRestore, CreatedBy: person,
		TargetMode: "new_project", TargetProject: target,
	})
	if err != nil {
		t.Fatal(err)
	}
	return job
}

// Removing the lease test from EndStuck ends a job whose worker is alive.
func TestAJobWithALiveLeaseIsNeverEndedAsStuck(t *testing.T) {
	store, project, person := newStore(t)
	ctx := context.Background()
	job := queue(t, store, project, person)
	if _, ok, err := store.Claim(ctx, "worker-a", time.Minute); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if _, err := testPool.Exec(ctx, `UPDATE centry.project_backup_jobs SET created_at = clock_timestamp() - interval '30 hours', attempts = 9 WHERE id = $1`, job.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := store.EndStuck(ctx); err != nil || n != 0 {
		t.Fatalf("ended %d jobs (%v) although the lease is alive", n, err)
	}
}

// A restore that applied and whose worker is lost ends as "partial", with the
// report of what was written, and never as failed. Removing the applied arm of
// EndStuck turns it into a failure.
func TestAnAppliedRestoreThatIsLostEndsAsPartialWithItsReport(t *testing.T) {
	store, project, person := newStore(t)
	ctx := context.Background()
	job := queueRestore(t, store, project, person, project)
	if _, ok, err := store.Claim(ctx, "worker-a", time.Second); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if err := store.MarkApplied(ctx, job.ID, map[string]any{"objects": 3}); err != nil {
		t.Fatal(err)
	}
	if _, err := testPool.Exec(ctx, `UPDATE centry.project_backup_jobs SET created_at = clock_timestamp() - interval '30 hours', lease_until = clock_timestamp() - interval '1 minute' WHERE id = $1`, job.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EndStuck(ctx); err != nil {
		t.Fatal(err)
	}
	done, err := store.Job(ctx, project, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if done.State != projectbackup.StatePartial || len(done.Report) == 0 {
		t.Fatalf("state %s, report %s", done.State, done.Report)
	}
	targets, err := store.AbandonedTargets(ctx, 10)
	if err != nil || len(targets) != 0 {
		t.Errorf("a project with applied objects is up for removal: %v %v", targets, err)
	}
}

// A restore into a new project that never applied leaves the project to be
// removed; one that applied keeps it (also when it expired).
func TestOnlyAProjectWithNothingAppliedIsAbandoned(t *testing.T) {
	store, project, person := newStore(t)
	ctx := context.Background()
	target := project
	job := queueRestore(t, store, project, person, target)
	if _, ok, err := store.Claim(ctx, "worker-a", time.Minute); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if err := store.Finish(ctx, job.ID, "worker-a", projectbackup.StateFailed, "restore_failed", "", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	targets, err := store.AbandonedTargets(ctx, 10)
	if err != nil || len(targets) != 1 || targets[0].Project != target {
		t.Fatalf("got %v %v", targets, err)
	}
}

// A job that is taken again after a crash after the apply keeps the marker, so
// that the worker applies nothing twice.
func TestTheMarkOfAnAppliedRestoreSurvivesBeingTakenAgain(t *testing.T) {
	store, project, person := newStore(t)
	ctx := context.Background()
	job := queueRestore(t, store, project, person, project)
	if _, ok, err := store.Claim(ctx, "worker-a", time.Second); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if err := store.MarkApplied(ctx, job.ID, map[string]any{"objects": 3}); err != nil {
		t.Fatal(err)
	}
	// A second mark does not replace the first report.
	if err := store.MarkApplied(ctx, job.ID, map[string]any{"objects": 99}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1500 * time.Millisecond)
	again, ok, err := store.Claim(ctx, "worker-b", time.Minute)
	if err != nil || !ok || again.AppliedAt == nil || string(again.Applied) != `{"objects": 3}` {
		t.Fatalf("taken again: %+v %v %v", again, ok, err)
	}
}

// Removing the NOT EXISTS arm of Expired deletes the archive a restore reads.
func TestAnArchiveThatARestoreReadsDoesNotExpire(t *testing.T) {
	store, project, person := newStore(t)
	ctx := context.Background()
	archive, err := store.CreateArchive(ctx, project, "upload", person, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ReadyUploaded(ctx, archive.ID, projectbackup.ObjectKeyFor(archive.ID), 10, strings.Repeat("0", 64), false); err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateJob(ctx, projectbackup.NewJob{
		ID: uuid.NewString(), Project: project, Kind: projectbackup.KindRestore, CreatedBy: person,
		ArchiveID: archive.ID, TargetMode: "this_project", TargetProject: project,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := testPool.Exec(ctx, `UPDATE centry.project_backup_archives SET expires_at = clock_timestamp() - interval '1 hour' WHERE id = $1`, archive.ID); err != nil {
		t.Fatal(err)
	}
	if inUse, err := store.ArchiveInUse(ctx, archive.ID); err != nil || !inUse {
		t.Fatalf("in use: %v %v", inUse, err)
	}
	gone, err := store.Expired(ctx, 10)
	if err != nil || len(gone) != 0 {
		t.Fatalf("expired %v (%v) while a restore reads it", gone, err)
	}
}

// Old finished rows go after the retention; a young one stays.
func TestOldJobRowsAreRemovedAfterTheRetention(t *testing.T) {
	store, project, person := newStore(t)
	ctx := context.Background()
	old := queue(t, store, project, person)
	if _, ok, _ := store.Claim(ctx, "w", time.Minute); !ok {
		t.Fatal("no claim")
	}
	if err := store.Finish(ctx, old.ID, "w", projectbackup.StateFailed, "x", "", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if n, err := store.DeleteOldRows(ctx); err != nil || n != 0 {
		t.Fatalf("a young row was removed: %d %v", n, err)
	}
	if _, err := testPool.Exec(ctx, `UPDATE centry.project_backup_jobs SET finished_at = clock_timestamp() - interval '91 days' WHERE id = $1`, old.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := store.DeleteOldRows(ctx); err != nil || n != 1 {
		t.Fatalf("an old row stayed: %d %v", n, err)
	}
}

func TestHasActiveJobSeesOnlyQueuedAndRunning(t *testing.T) {
	store, project, person := newStore(t)
	ctx := context.Background()
	if active, err := store.HasActiveJob(ctx, project); err != nil || active {
		t.Fatalf("empty project: %v %v", active, err)
	}
	queue(t, store, project, person)
	if active, err := store.HasActiveJob(ctx, project); err != nil || !active {
		t.Fatalf("queued job: %v %v", active, err)
	}
	if active, err := store.HasActiveJob(ctx, uuid.NewString()); err != nil || active {
		t.Fatalf("another project: %v %v", active, err)
	}
}
