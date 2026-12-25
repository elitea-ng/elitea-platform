package repos

// A run in flight that a new suspension cancels ends with the terminal
// failure frame EXECUTION_SUSPENDED and the `suspended` blocked notice
// (shared 0384, ADR-0058 E6.9, issue 2681), against a REAL migrated
// database. Requires ELITEA_TEST_DATABASE_URL; every test skips without it.

import (
	"encoding/json"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
)

func cancelReason(t *testing.T, pool *pgxpool.Pool, executionID string) string {
	t.Helper()
	var reason *string
	if err := pool.QueryRow(t.Context(),
		`SELECT cancel_reason FROM elitea_runtime.execution_jobs WHERE execution_id = $1`, executionID).Scan(&reason); err != nil {
		t.Fatalf("read cancel reason: %v", err)
	}
	if reason == nil {
		return ""
	}
	return *reason
}

func suspendedInTx(t *testing.T, pool *pgxpool.Pool, executionID string) (bool, []byte) {
	t.Helper()
	var suspended bool
	var browser []byte
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		executor := pgxExecutor{queryer: tx}
		cancel, err := readMainCancel(t.Context(), executor, executionID, 1)
		if err != nil || !cancel.suspended {
			return err
		}
		suspended = true
		browser, err = suspendedBrowserData(t.Context(), executor)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return suspended, browser
}

// AC (E6.9): a suspension that cancels a running run records why, and the
// run's terminal frame carries the suspended notice, which names no scope,
// no suspension and no reason.
func TestSuspendedPresentation_ASuspensionCancelEndsWithTheSuspendedNotice(t *testing.T) {
	repo, pool := newSuspensionRepo(t)
	seedAgentRun(t, pool, "susp-notice-a", 1, 41)
	seedAgentRun(t, pool, "susp-notice-capped", 1, 41)
	// Another stop got there first: it keeps its own reason.
	if _, err := pool.Exec(t.Context(), `UPDATE elitea_runtime.execution_jobs
SET desired_state = 'CANCELLED', cancel_reason = 'cap_reached' WHERE execution_id = 'susp-notice-capped'`); err != nil {
		t.Fatal(err)
	}

	const planted = "planted-reason-6c0d"
	created, err := repo.CreateSuspension(t.Context(), safety.NewSuspension{
		Target: safety.Target{Scope: safety.ScopeAgent, ProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationID: objectids.ApplicationIDFromTestNumber(41)},
		Reason: planted, ActorID: objectids.UserIDFromTestNumber(7), Source: safety.SourceManual, ResumeRequires: safety.ResumeAnyAdmin,
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.CancelledRuns != 1 || desiredState(t, pool, "susp-notice-a") != "CANCELLED" {
		t.Fatalf("cancelled = %d", created.CancelledRuns)
	}
	if got := cancelReason(t, pool, "susp-notice-a"); got != SuspensionCancelReason {
		t.Fatalf("cancel_reason = %q, want %q", got, SuspensionCancelReason)
	}
	if got := cancelReason(t, pool, "susp-notice-capped"); got != "cap_reached" {
		t.Fatalf("an earlier stop's reason was overwritten: %q", got)
	}

	suspended, browser := suspendedInTx(t, pool, "susp-notice-a")
	if !suspended {
		t.Fatal("the suspension's cancel was not read as one")
	}
	var event struct {
		Code             string `json:"code"`
		SafeMessage      string `json:"safe_message"`
		ResponseMetadata struct {
			BlockedNotice map[string]any `json:"blocked_notice"`
		} `json:"response_metadata"`
	}
	if err := json.Unmarshal(browser, &event); err != nil || event.Code != SuspendedRunCode {
		t.Fatalf("browser data = %s, %v", browser, err)
	}
	if notice := event.ResponseMetadata.BlockedNotice; len(notice) != 2 || notice["kind"] != "suspended" || notice["reported"] != true {
		t.Fatalf("blocked notice = %v", notice)
	}
	for _, leaked := range []string{planted, "agent", "41", "suspension_id", "scope"} {
		if strings.Contains(string(browser), leaked) {
			t.Fatalf("the frame names %q: %s", leaked, browser)
		}
	}
	if capped, _ := suspendedInTx(t, pool, "susp-notice-capped"); capped {
		t.Fatal("a run another stop cancelled was read as suspended")
	}
}

// An agent's retirement reuses the agent scope's cancel, but it is not a
// suspension: its runs keep no reason and end as a plain cancel.
func TestSuspendedPresentation_ARetirementCancelIsNotASuspension(t *testing.T) {
	_, pool := newSuspensionRepo(t)
	seedAgentRun(t, pool, "retire-notice-a", 1, 42)
	statement, args, ok := suspensionCancelSQL(safety.Target{Scope: safety.ScopeAgent, ProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationID: objectids.ApplicationIDFromTestNumber(42)}, cancelUntyped)
	if !ok {
		t.Fatal("no statement")
	}
	if _, err := pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatal(err)
	}
	if desiredState(t, pool, "retire-notice-a") != "CANCELLED" || cancelReason(t, pool, "retire-notice-a") != "" {
		t.Fatalf("desired = %s, reason = %q", desiredState(t, pool, "retire-notice-a"), cancelReason(t, pool, "retire-notice-a"))
	}
	if suspended, _ := suspendedInTx(t, pool, "retire-notice-a"); suspended {
		t.Fatal("a retirement was read as a suspension")
	}
}
