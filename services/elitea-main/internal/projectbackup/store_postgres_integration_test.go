package projectbackup_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/publicproject"
)

// testPool is the pool of the store that the last newStore made, for the tests
// that read or age a row directly.
var testPool *pgxpool.Pool

func newStore(t *testing.T) (*projectbackup.Store, string, string) {
	t.Helper()
	t.Setenv(publicproject.Canonical, dbtest.DefaultProject.String())
	database := dbtest.New(t)
	testPool = database.Pool
	return projectbackup.NewStore(database.Pool), dbtest.DefaultProject.String(), dbtest.DefaultUserID.String()
}

func queue(t *testing.T, store *projectbackup.Store, project, person string) projectbackup.Job {
	t.Helper()
	job, err := store.CreateJob(context.Background(), projectbackup.NewJob{
		Project: project, Kind: projectbackup.KindBackup, CreatedBy: person,
		Categories: []projectbackup.Category{projectbackup.CategoryDefinitions},
	})
	if err != nil {
		t.Fatal(err)
	}
	return job
}

// Dropping the unique index lets two jobs of a project run: this test fails.
func TestOnlyOneActiveJobPerProject(t *testing.T) {
	store, project, person := newStore(t)
	queue(t, store, project, person)
	_, err := store.CreateJob(context.Background(), projectbackup.NewJob{Project: project, Kind: projectbackup.KindBackup, CreatedBy: person})
	if !errors.Is(err, projectbackup.ErrInProgress) {
		t.Fatalf("got %v", err)
	}
}

// A worker that is killed leaves a lease that runs out; another worker takes
// the job again and the first one cannot finish it any more.
func TestAJobOfAKilledWorkerIsTakenAgain(t *testing.T) {
	store, project, person := newStore(t)
	ctx := context.Background()
	queue(t, store, project, person)
	first, ok, err := store.Claim(ctx, "worker-a", time.Second)
	if err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if _, taken, _ := store.Claim(ctx, "worker-b", time.Minute); taken {
		t.Fatal("a job with a live lease was taken by another worker")
	}
	time.Sleep(1500 * time.Millisecond)
	second, ok, err := store.Claim(ctx, "worker-b", time.Minute)
	if err != nil || !ok || second.ID != first.ID || second.Attempts != 2 {
		t.Fatalf("the job was not taken again: %+v %v %v", second, ok, err)
	}
	if err := store.Finish(ctx, first.ID, "worker-a", projectbackup.StateSucceeded, "", "", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	done, _ := store.Job(ctx, project, first.ID)
	if done.State != projectbackup.StateRunning {
		t.Errorf("the lost worker finished the job: %s", done.State)
	}
	owned, _, err := store.Heartbeat(ctx, first.ID, "worker-a", time.Minute, 1, 2)
	if err != nil || owned {
		t.Errorf("the lost worker still holds the lease: %v %v", owned, err)
	}
}

func TestCancelEndsAQueuedJobAndDropsItsKey(t *testing.T) {
	store, project, person := newStore(t)
	ctx := context.Background()
	id := uuid.NewString()
	if _, err := store.CreateJob(ctx, projectbackup.NewJob{ID: id, Project: project, Kind: projectbackup.KindBackup, CreatedBy: person, Encrypted: true, SealedKey: []byte("sealed")}); err != nil {
		t.Fatal(err)
	}
	job, err := store.RequestCancel(ctx, project, id)
	if err != nil || job.State != projectbackup.StateCanceled {
		t.Fatalf("cancel: %+v %v", job, err)
	}
	if _, ok, _ := store.Claim(ctx, "w", time.Minute); ok {
		t.Error("a cancelled job was claimed")
	}
}

func TestKeepsAtMostTenArchives(t *testing.T) {
	store, project, person := newStore(t)
	ctx := context.Background()
	for range projectbackup.MaxKept {
		if _, err := store.CreateArchive(ctx, project, "backup", person, false, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.CreateArchive(ctx, project, "backup", person, false, nil); !errors.Is(err, projectbackup.ErrLimitReached) {
		t.Fatalf("the eleventh archive: %v", err)
	}
}

func TestAJobOfAnotherProjectIsNotFound(t *testing.T) {
	store, project, person := newStore(t)
	job := queue(t, store, project, person)
	if _, err := store.Job(context.Background(), uuid.NewString(), job.ID); !errors.Is(err, projectbackup.ErrNotFound) {
		t.Fatalf("got %v", err)
	}
}

func sealedKeyLength(t *testing.T, store *projectbackup.Store, id string) (state string, length *int) {
	t.Helper()
	if err := testPool.QueryRow(context.Background(), `SELECT state, length(sealed_key) FROM centry.project_backup_jobs WHERE id = $1`, id).Scan(&state, &length); err != nil {
		t.Fatal(err)
	}
	return state, length
}

func queueEncrypted(t *testing.T, store *projectbackup.Store, project, person string) string {
	t.Helper()
	id := uuid.NewString()
	if _, err := store.CreateJob(context.Background(), projectbackup.NewJob{
		ID: id, Project: project, Kind: projectbackup.KindBackup, CreatedBy: person, Encrypted: true, SealedKey: []byte("sealed-key-bytes"),
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

// Removing the cancelled-and-dead arm of EndStuck leaves the key of a cancelled
// job whose worker died: this test fails then.
func TestTheKeyOfACancelledJobWhoseWorkerDiedIsDeleted(t *testing.T) {
	store, project, person := newStore(t)
	ctx := context.Background()
	id := queueEncrypted(t, store, project, person)
	if _, ok, err := store.Claim(ctx, "worker-a", time.Second); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if _, err := store.RequestCancel(ctx, project, id); err != nil {
		t.Fatal(err)
	}
	if state, length := sealedKeyLength(t, store, id); state != "running" || length == nil {
		t.Fatalf("before the worker is lost: %s %v", state, length)
	}
	time.Sleep(1500 * time.Millisecond)
	if _, ok, _ := store.Claim(ctx, "worker-b", time.Minute); ok {
		t.Fatal("a cancelled job was taken again")
	}
	if state, length := sealedKeyLength(t, store, id); state != "canceled" || length != nil {
		t.Errorf("after the worker died: state %s, key length %v", state, length)
	}
}

// Removing the age arm leaves the key of a job that nobody finishes.
func TestTheKeyOfAnExpiredJobIsDeleted(t *testing.T) {
	store, project, person := newStore(t)
	ctx := context.Background()
	id := queueEncrypted(t, store, project, person)
	if _, err := testPool.Exec(ctx, `UPDATE centry.project_backup_jobs SET created_at = clock_timestamp() - interval '25 hours' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := store.Claim(ctx, "worker", time.Minute); ok {
		t.Fatal("an expired job was taken")
	}
	if state, length := sealedKeyLength(t, store, id); state != "failed" || length != nil {
		t.Errorf("expired job: state %s, key length %v", state, length)
	}
}

// Removing the attempts arm lets a job whose worker keeps dying run for ever.
func TestAJobThatKillsItsWorkersEndsAndLosesItsKey(t *testing.T) {
	store, project, person := newStore(t)
	ctx := context.Background()
	id := queueEncrypted(t, store, project, person)
	if _, err := testPool.Exec(ctx, `UPDATE centry.project_backup_jobs SET attempts = $2 WHERE id = $1`, id, projectbackup.MaxAttempts); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := store.Claim(ctx, "worker", time.Minute); ok {
		t.Fatal("a job that was taken too often was taken again")
	}
	if state, length := sealedKeyLength(t, store, id); state != "failed" || length != nil {
		t.Errorf("state %s, key length %v", state, length)
	}
}

// A failed run ends without a key, whatever the reason.
func TestFinishAsFailedDropsTheKey(t *testing.T) {
	store, project, person := newStore(t)
	ctx := context.Background()
	id := queueEncrypted(t, store, project, person)
	if _, ok, err := store.Claim(ctx, "worker", time.Minute); err != nil || !ok {
		t.Fatal(err)
	}
	if err := store.Finish(ctx, id, "worker", projectbackup.StateFailed, "scan_failed", "", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if state, length := sealedKeyLength(t, store, id); state != "failed" || length != nil {
		t.Errorf("state %s, key length %v", state, length)
	}
}

// Removing the count lets any number of tries through: this test fails then.
// The count is in the database, so a second store (a second replica) shares it.
func TestAttemptLimitHoldsAcrossReplicas(t *testing.T) {
	store, _, person := newStore(t)
	other := projectbackup.NewStore(testPool)
	ctx := context.Background()
	for i := range 6 {
		replica := store
		if i%2 == 1 {
			replica = other
		}
		if ok, err := replica.Attempt(ctx, person, 6, time.Minute); err != nil || !ok {
			t.Fatalf("try %d: %v %v", i+1, ok, err)
		}
	}
	if ok, err := store.Attempt(ctx, person, 6, time.Minute); err != nil || ok {
		t.Fatalf("the seventh try: %v %v", ok, err)
	}
	if ok, _ := other.Attempt(ctx, person, 6, time.Minute); ok {
		t.Fatal("the other replica let the eighth try through")
	}
	if ok, err := store.Attempt(ctx, uuid.NewString(), 6, time.Minute); err != nil || !ok {
		t.Fatalf("another person was limited: %v %v", ok, err)
	}
}
