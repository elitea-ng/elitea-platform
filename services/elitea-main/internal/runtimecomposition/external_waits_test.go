package runtimecomposition

import (
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/conditionwait"
	schedulingapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/scheduling"
)

// TestExternalConditionPollerHasItsOwnRunner: the poller job rides its own
// runner of the platform scheduler, built from the pool alone, so it runs
// on a deployment that never turns index scheduling on (no scheduler
// instance name configured). A wait is never admitted where nothing polls.
func TestExternalConditionPollerHasItsOwnRunner(t *testing.T) {
	pool, err := pgxpool.New(t.Context(), "postgres://nobody@127.0.0.1:1/none?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	runner, err := externalConditionPollRunner(pool, "", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil || runner == nil || runner.runner == nil {
		t.Fatalf("runner without an index scheduler name: %v", err)
	}
	job, err := externalConditionPollJob(&externalConditionPoll{})
	if err != nil {
		t.Fatal(err)
	}
	registry, err := schedulingapp.NewRegistry(2*time.Minute, job)
	if err != nil {
		t.Fatal(err)
	}
	if jobs := registry.RegisteredJobs(); len(jobs) != 1 || job.ID != conditionwait.JobID ||
		job.Mode != schedulingapp.ModeLocalBounded || job.Cadence != "* * * * *" {
		t.Fatalf("jobs = %+v, job = %+v", jobs, job)
	}
	// The index scheduler's job list does not carry it any more.
	for _, indexJob := range scheduledJobs(nil, nil, nil, nil, nil, nil, nil, nil) {
		if indexJob.ID == conditionwait.JobID {
			t.Fatal("the poller rides the index scheduler")
		}
	}
	host, _ := os.Hostname()
	if id := externalConditionInstanceID(""); id == "" || (host == "" && id != "elitea-main") {
		t.Fatalf("instance id %q", id)
	}
	if id := externalConditionInstanceID("Main_Replica-1"); id != "main_replica-1" {
		t.Fatalf("instance id %q", id)
	}
}
