package projectbackup_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/projectbackup"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/publicproject"
)

func newStore(t *testing.T) (*projectbackup.Store, string, string) {
	t.Helper()
	t.Setenv(publicproject.Canonical, dbtest.DefaultProject.String())
	database := dbtest.New(t)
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
