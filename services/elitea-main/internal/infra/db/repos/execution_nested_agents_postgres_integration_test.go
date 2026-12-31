package repos

// Stopping an agent covers its runs as a sub-agent (ADR-0041 decision 1)
// against a real PostgreSQL: the run that holds the agent in
// elitea_runtime.execution_nested_agents is stopped with the suspension, and
// a launch that races a suspension either is refused or is stopped, as a root
// admission is. Requires ELITEA_TEST_DATABASE_URL.

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
)

func agentSuspension(project, application uint64) safety.NewSuspension {
	return safety.NewSuspension{
		Target: safety.Target{
			Scope: safety.ScopeAgent, ProjectID: objectids.ProjectIDFromTestNumber(project),
			ApplicationID: objectids.ApplicationIDFromTestNumber(application),
		},
		Reason: "incident", ActorID: objectids.UserIDFromTestNumber(7), Source: safety.SourceManual, ResumeRequires: safety.ResumeAnyAdmin,
	}
}

func nestedRows(t *testing.T, repo *ExecutionSuspensionRepository, executionID string, project, application uint64) {
	t.Helper()
	tx, err := repo.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if err := recordNestedAgents(t.Context(), pgxExecutor{queryer: tx}, executionID, 1,
		objectids.ProjectIDFromTestNumber(project),
		[]objectids.ApplicationID{objectids.ApplicationIDFromTestNumber(application)}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func cancelReasonOf(t *testing.T, repo *ExecutionSuspensionRepository, executionID string) string {
	t.Helper()
	var reason *string
	if err := repo.pool.QueryRow(t.Context(),
		`SELECT cancel_reason FROM elitea_runtime.execution_jobs WHERE execution_id = $1`, executionID).Scan(&reason); err != nil {
		t.Fatal(err)
	}
	if reason == nil {
		return ""
	}
	return *reason
}

// A run that holds the stopped agent as a sub-agent ends with the typed
// suspended reason; a run of another agent, a run that holds another
// sub-agent and a run of another project stay.
func TestExecutionNestedAgents_StoppingAnAgentStopsTheRunsThatHoldIt(t *testing.T) {
	repo, pool := newSuspensionRepo(t)
	seedAgentRun(t, pool, "nested-holds", 1, 10)
	seedAgentRun(t, pool, "nested-holds-deep", 1, 11)
	seedAgentRun(t, pool, "nested-other-agent", 1, 12)
	seedAgentRun(t, pool, "nested-other-project", 2, 13)
	seedAgentRun(t, pool, "nested-none", 1, 14)
	nestedRows(t, repo, "nested-holds", 1, 50)
	nestedRows(t, repo, "nested-holds-deep", 1, 50)
	nestedRows(t, repo, "nested-other-agent", 1, 51)
	nestedRows(t, repo, "nested-other-project", 2, 50)

	created, err := repo.CreateSuspension(t.Context(), agentSuspension(1, 50))
	if err != nil {
		t.Fatal(err)
	}
	if created.CancelledRuns != 2 {
		t.Fatalf("cancelled = %d, want the 2 runs that hold the agent", created.CancelledRuns)
	}
	for id, want := range map[string]string{
		"nested-holds": "CANCELLED", "nested-holds-deep": "CANCELLED", "nested-other-agent": "RUNNING",
		"nested-other-project": "RUNNING", "nested-none": "RUNNING",
	} {
		if got := desiredState(t, pool, id); got != want {
			t.Errorf("%s desired = %s, want %s", id, got, want)
		}
	}
	if got := cancelReasonOf(t, repo, "nested-holds"); got != SuspensionCancelReason {
		t.Errorf("cancel reason = %q, want %q", got, SuspensionCancelReason)
	}
}

// The retirement of an agent keeps ending the runs of that agent only.
func TestExecutionNestedAgents_RetirementDoesNotStopTheRunsThatHoldTheAgent(t *testing.T) {
	repo, pool := newSuspensionRepo(t)
	seedAgentRun(t, pool, "retire-holds", 1, 10)
	nestedRows(t, repo, "retire-holds", 1, 50)
	statement, args, ok := suspensionCancelSQL(agentSuspension(1, 50).Target, cancelUntyped)
	if !ok {
		t.Fatal("no cancel for an agent")
	}
	if _, err := pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatal(err)
	}
	if got := desiredState(t, pool, "retire-holds"); got != "RUNNING" {
		t.Fatalf("desired = %s: a retirement stopped a run that holds the agent", got)
	}
}

func launchRepo(t *testing.T, repo *ExecutionSuspensionRepository) *OrchestratorCapabilitiesRepository {
	t.Helper()
	gate, err := safety.NewGate(repo, safety.GateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return (&OrchestratorCapabilitiesRepository{pool: repo.pool}).WithSuspensionGate(gate)
}

// A launch that holds the fence when the suspension is created: the
// suspension waits for the launch and then stops the run the launch joined.
func TestExecutionNestedAgents_LaunchInFlightIsStopped(t *testing.T) {
	repo, pool := newSuspensionRepo(t)
	ctx := t.Context()
	seedAgentRun(t, pool, "launch-inflight", 1, 10)
	orchestrator := launchRepo(t, repo)
	subject := safety.Subject{ProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationID: objectids.ApplicationIDFromTestNumber(50)}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if refused, err := orchestrator.fenceLaunch(ctx, pgxExecutor{queryer: tx}, subject); err != nil || refused != nil {
		t.Fatalf("fence = %+v, %v; want the launch to pass", refused, err)
	}
	if err := recordNestedAgents(ctx, pgxExecutor{queryer: tx}, "launch-inflight", 1, subject.ProjectID,
		[]objectids.ApplicationID{subject.ApplicationID}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := repo.CreateSuspension(ctx, agentSuspension(1, 50))
		done <- err
	}()
	waitForAdvisoryWaiter(t, pool)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := desiredState(t, pool, "launch-inflight"); got != "CANCELLED" {
		t.Fatalf("desired = %s: the run the launch joined escaped the suspension", got)
	}
}

// A suspension that is being written when the launch starts: the launch
// waits for it and is refused with the plain sentence, whatever the cached
// state said.
func TestExecutionNestedAgents_LaunchAfterSuspensionIsRefused(t *testing.T) {
	repo, pool := newSuspensionRepo(t)
	ctx := t.Context()
	orchestrator := launchRepo(t, repo)
	subject := safety.Subject{ProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationID: objectids.ApplicationIDFromTestNumber(50)}

	suspension, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = suspension.Rollback(ctx) }()
	if _, err := suspension.Exec(ctx, suspensionFenceLockSQL, safety.AdmissionFenceLockName); err != nil {
		t.Fatal(err)
	}
	if _, err := suspension.Exec(ctx, `INSERT INTO elitea_runtime.execution_suspensions
		(scope, project_id, scope_key, reason, actor_id)
		VALUES ('agent', $1, $2, 'incident', '00000000-0000-0000-0000-000000000007')`,
		subject.ProjectID, subject.ApplicationID.String()); err != nil {
		t.Fatal(err)
	}
	type result struct {
		refused bool
		code    string
		message string
		err     error
	}
	done := make(chan result, 1)
	go func() {
		tx, err := pool.Begin(ctx)
		if err != nil {
			done <- result{err: err}
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()
		refused, err := orchestrator.fenceLaunch(ctx, pgxExecutor{queryer: tx}, subject)
		if err != nil || refused == nil {
			done <- result{err: err}
			return
		}
		done <- result{refused: true, code: refused.RefusalCode, message: refused.RefusalMessage}
	}()
	waitForAdvisoryWaiter(t, pool)
	if err := suspension.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	got := <-done
	if got.err != nil || !got.refused {
		t.Fatalf("launch after the suspension = %+v, want a refusal", got)
	}
	if got.code != safety.ErrorCode || got.message != safety.ChildRefusalMessage {
		t.Fatalf("refusal = %q %q, want %q %q", got.code, got.message, safety.ErrorCode, safety.ChildRefusalMessage)
	}
}
