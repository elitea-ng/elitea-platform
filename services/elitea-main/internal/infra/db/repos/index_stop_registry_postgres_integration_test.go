package repos

// Stop against the real migrations (issue 3428). Requires
// ELITEA_TEST_DATABASE_URL; every test skips without it.
//
// Before the fix Stop recorded only the job's desired state: the registry row
// stayed `in_progress` until the worker observed the Stop or the outbox
// retired the command. The PENDING and RUNNING cases below read
// `in_progress` on the old code, which is the card the report shows (Stop
// confirmed, the run still "In Progress" after a reload).

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"
	"time"

	indexingapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/indexing"
	indexregistryapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/indexregistry"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
)

type stopFixture struct {
	executionID string
	outcome     indexingapp.AdmissionOutcome
	name        string
}

// admitStoppableRun admits a real index ingest (its job PENDING) with a Go
// execution id the Stop route accepts, and writes its registry row through the
// registry writer, as the admission initializer does.
func admitStoppableRun(
	t *testing.T,
	jobs *IndexIngestJobsRepository,
	registry *IndexRegistryRepository,
	executionID, key, name string,
) stopFixture {
	t.Helper()
	outcome := admitManualStopPostgresExecution(t, jobs, executionID, key, name)
	admittedAt := outcome.AdmittedAt
	if admittedAt.IsZero() {
		admittedAt = time.Now().UTC()
	}
	if err := registry.InitializeRegistryRun(context.Background(), indexingapp.RegistryInitialRun{
		ProjectID: objectids.ProjectIDFromTestNumber(1), ToolkitID: objectids.ToolkitIDFromTestNumber(19), IndexName: name,
		MetaID: outcome.IndexMetaID, ExecutionID: outcome.ExecutionID,
		CorrelationID: outcome.IndexMetaCorrelationID,
		Generation:    outcome.Generation, IndexGeneration: outcome.IndexGeneration,
		Configuration: []byte(`{"index_name":"` + name + `"}`),
		AdmittedAt:    admittedAt,
	}); err != nil {
		t.Fatalf("initialize the registry row of %s: %v", name, err)
	}
	if row := mustFind(t, registry, name); row.State != indexregistryapp.StateInProgress {
		t.Fatalf("admitted row %s is %s, want in_progress", name, row.State)
	}
	return stopFixture{executionID: outcome.ExecutionID, outcome: outcome, name: name}
}

// submitIndexRun admits a run as admitManualStopPostgresExecution does, but
// returns the admission's error instead of failing on it.
func submitIndexRun(t *testing.T, jobs *IndexIngestJobsRepository, executionID, key, name string) error {
	t.Helper()
	factory, err := indexingapp.NewInputBundleFactory(
		indexingapp.InputProfile{Classification: "project-confidential", RequiredGrantAudience: "elitea.runtime.input.read.v1"},
		postgresIndexIDs(key+"-bundle", key+"-toolkit-content", key+"-parameters-content"),
	)
	if err != nil {
		t.Fatal(err)
	}
	service, err := indexingapp.NewAdmissionService(jobs, factory, time.Now,
		postgresIndexIDs(executionID, key+"-command", key+"-outbox", key+"-index-meta"))
	if err != nil {
		t.Fatal(err)
	}
	request := postgresIndexSubmitRequest(key, name)
	request.Identity.TenantID = objectids.ProjectIDFromTestNumber(1).String()
	request.Inputs.ToolkitConfiguration = json.RawMessage(`{"id":19,"type":"confluence","settings":{"token":"secret-ref://toolkit/19"}}`)
	_, err = service.Submit(context.Background(), request)
	return err
}

func stopRequest(executionID, name string) indexingapp.CurrentIndexCancelRequest {
	return indexingapp.CurrentIndexCancelRequest{ProjectID: objectids.ProjectIDFromTestNumber(1), ToolkitID: objectids.ToolkitIDFromTestNumber(19), IndexName: name, ExecutionID: executionID}
}

// assertListedState checks the row as the index list reads it, and the stored
// state: a Stop must leave the row itself at rest, not only its read.
func assertListedState(t *testing.T, registry *IndexRegistryRepository, name string, want indexregistryapp.State) indexregistryapp.Row {
	t.Helper()
	row := mustFind(t, registry, name)
	if row.State != want {
		t.Fatalf("%s: stored state %s, want %s", name, row.State, want)
	}
	if listed := indexregistryapp.Metadata(row.Effective())["state"]; listed != string(want) {
		t.Fatalf("%s: listed state %v, want %s", name, listed, want)
	}
	return row
}

func TestIndexStopEndsTheRegistryRow(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	jobs, err := NewIndexIngestJobsRepository(pool, IndexIngestDispatchPolicy{
		CredentialProfile: profile.LegacyAdmission(false),
		StreamName:        "elitea:runtime:index:commands", CapabilityVersion: "1", ResourceClass: "indexing",
		IsolationClass: "project", Priority: 1, DeadlineTTL: time.Hour, LimitsRevision: "index-limits-v1", MaxOutstanding: 16,
	})
	if err != nil {
		t.Fatal(err)
	}
	cancellations, err := NewCurrentIndexCancellationRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := NewIndexRegistryRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	service, err := indexingapp.NewCurrentIndexCancellationService(cancellations, registry)
	if err != nil {
		t.Fatal(err)
	}
	stop := func(executionID, name string) bool {
		t.Helper()
		transitioned, err := service.Cancel(ctx, stopRequest(executionID, name))
		if err != nil {
			t.Fatalf("Stop %s: %v", name, err)
		}
		return transitioned
	}
	desiredState := func(executionID string) string {
		t.Helper()
		var desired string
		if err := pool.QueryRow(ctx,
			`SELECT desired_state FROM elitea_runtime.execution_jobs WHERE execution_id = $1`, executionID,
		).Scan(&desired); err != nil {
			t.Fatal(err)
		}
		return desired
	}

	t.Run("a pending run ends cancelled at once", func(t *testing.T) {
		run := admitStoppableRun(t, jobs, registry, "a0000000000000000000000000000001", "stop-pending", "StopPending")
		if !stop(run.executionID, run.name) {
			t.Fatal("Stop of a pending run recorded no cancellation")
		}
		row := assertListedState(t, registry, run.name, indexregistryapp.StateCancelled)
		if row.TaskID != nil {
			t.Fatalf("a cancelled row keeps task_id %q", *row.TaskID)
		}
		if desiredState(run.executionID) != "CANCELLED" {
			t.Fatal("the job was not asked to stop")
		}
		// A repeated Stop is a no-op and still succeeds.
		if stop(run.executionID, run.name) {
			t.Fatal("a repeated Stop transitioned again")
		}
		assertListedState(t, registry, run.name, indexregistryapp.StateCancelled)
	})

	t.Run("a claimed or running run before its first write ends cancelled at once", func(t *testing.T) {
		for _, state := range []string{"CLAIMED", "RUNNING"} {
			run := admitStoppableRun(t, jobs, registry,
				map[string]string{"CLAIMED": "b0000000000000000000000000000001", "RUNNING": "b0000000000000000000000000000002"}[state],
				"stop-"+state, "Stop"+state)
			setJobState(t, pool, run.executionID, state)
			if !stop(run.executionID, run.name) {
				t.Fatalf("Stop of a %s run recorded no cancellation", state)
			}
			assertListedState(t, registry, run.name, indexregistryapp.StateCancelled)

			// The row is at rest, but its job is still winding down: a new
			// run of the index is refused until the job ends, so two runs
			// never write into one index (the admission's active-target
			// check, not the registry row, guards it).
			var active *indexingapp.ActiveIndexConflictError
			if err := submitIndexRun(t, jobs, "f"+run.executionID[1:], "restart-"+state, run.name); !errors.As(err, &active) ||
				active.TaskID != run.executionID {
				t.Fatalf("a new run while the stopped job is %s = %v, want the active-index conflict naming it", state, err)
			}

			// The worker settles later: its cancelled terminal effect and any
			// late result find the row at rest and change nothing.
			terminal := indexingapp.RegistryTerminal{ProjectID: objectids.ProjectIDFromTestNumber(1), CurrentTerminalIndexMeta: indexingapp.CurrentTerminalIndexMeta{
				MetaID: run.outcome.IndexMetaID, ExecutionID: run.executionID,
				Generation: run.outcome.Generation, IndexGeneration: run.outcome.IndexGeneration,
				IndexName: run.name, ToolkitID: objectids.ToolkitIDFromTestNumber(19),
				State: indexingapp.CurrentIndexMetaCancelled, OccurredAt: time.Now().UTC(),
			}}
			if err := registry.ApplyRegistryTerminal(ctx, terminal); err != nil {
				t.Fatalf("late terminal effect: %v", err)
			}
			if _, err := registry.ApplyResult(ctx, g7Project(1), indexregistryapp.Result{
				ExecutionID: run.executionID, Generation: run.outcome.Generation,
				OccurredAt: time.Now().UTC(), Summary: registrySummary(8, "m"),
			}); err != nil {
				t.Fatalf("late result: %v", err)
			}
			assertListedState(t, registry, run.name, indexregistryapp.StateCancelled)
		}
	})

	t.Run("a run whose job already ended takes its real end state", func(t *testing.T) {
		failed := admitStoppableRun(t, jobs, registry, "c0000000000000000000000000000001", "stop-failed", "StopFailed")
		setJobState(t, pool, failed.executionID, "FAILED")
		if stop(failed.executionID, failed.name) {
			t.Fatal("Stop of an ended job recorded a cancellation")
		}
		assertListedState(t, registry, failed.name, indexregistryapp.StateFailed)

		cancelled := admitStoppableRun(t, jobs, registry, "c0000000000000000000000000000002", "stop-cancelled", "StopCancelled")
		setJobState(t, pool, cancelled.executionID, "CANCELLED")
		stop(cancelled.executionID, cancelled.name)
		assertListedState(t, registry, cancelled.name, indexregistryapp.StateCancelled)
	})

	t.Run("a stop left over from another run touches nothing", func(t *testing.T) {
		run := admitStoppableRun(t, jobs, registry, "d0000000000000000000000000000001", "stop-stale", "StopStale")
		if stop("d00000000000000000000000000000ff", run.name) {
			t.Fatal("a Stop naming another execution recorded a cancellation")
		}
		assertListedState(t, registry, run.name, indexregistryapp.StateInProgress)
		if desiredState(run.executionID) != "RUNNING" {
			t.Fatal("a Stop naming another execution asked this run to stop")
		}
	})

	t.Run("a succeeded run whose result is being applied is left for that result", func(t *testing.T) {
		run := admitStoppableRun(t, jobs, registry, "e0000000000000000000000000000001", "stop-settling", "StopSettling")
		setJobState(t, pool, run.executionID, "SUCCEEDED")
		stop(run.executionID, run.name)
		assertListedState(t, registry, run.name, indexregistryapp.StateInProgress)
		if _, err := registry.ApplyResult(ctx, g7Project(1), indexregistryapp.Result{
			ExecutionID: run.executionID, Generation: run.outcome.Generation,
			OccurredAt: time.Now().UTC(), Summary: registrySummary(8, "m"),
		}); err != nil {
			t.Fatal(err)
		}
		assertListedState(t, registry, run.name, indexregistryapp.StateCompleted)
	})
}
