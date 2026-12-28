package repos

// The runtime safety signals against a REAL migrated database (ADR-0058
// section 3, stories E3.7a #2377, E3.7b #2378, E3.7c #2379): a rejected
// approval, each cap stop, each breaker rule, each suspension start and end
// gives one signal in the transaction that records the fact; a replay, a
// second pass, a duplicate start and a second resume give none; a signal
// that cannot be stored never fails the fact; no planted marker reaches a
// signal. Requires ELITEA_TEST_DATABASE_URL; every test skips without it.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/breaker"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

// safetyMarker is planted in every free string a fact carries (an interrupt
// id, a response id, a suspension reason, a trip detail). No signal may
// hold it.
const safetyMarker = "nc-safety-7f3a91c2e4b5d6a8"

// installRuntimeSafetySignals applies the signal ledger to pool and
// installs both producers of these stories (the audit observer and the
// safety hook) with one keyed ingester.
func installRuntimeSafetySignals(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	signaltest.ApplyLedger(t, pool)
	installRuntimeSafetyIngester(t, securitysignal.NewIngester(securitysignal.IngesterConfig{Keys: signaltest.Keys()}))
}

func installRuntimeSafetyIngester(t *testing.T, ingester *securitysignal.Ingester) {
	t.Helper()
	signaltest.InstallWith(t, ingester)
	t.Cleanup(safety.InstallSignalHook(securitysignal.SafetySignals(ingester)))
}

// storedSignals answers the canonical form of every stored signal of the
// types, in ledger order.
func storedSignals(t *testing.T, pool *pgxpool.Pool, types ...string) []securitysignal.Canonical {
	t.Helper()
	rows, err := pool.Query(t.Context(), `
SELECT canonical FROM elitea_runtime.security_signals WHERE signal_type = ANY($1) ORDER BY id`, types)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatal(err)
	}
	out := make([]securitysignal.Canonical, 0, len(raw))
	for _, b := range raw {
		var c securitysignal.Canonical
		if err := json.Unmarshal(b, &c); err != nil {
			t.Fatal(err)
		}
		out = append(out, c)
	}
	return out
}

func label(c securitysignal.Canonical, prefix string) string {
	for _, l := range c.Signal.Labels {
		if v, ok := strings.CutPrefix(l, prefix); ok {
			return v
		}
	}
	return ""
}

// assertNoSafetyMarker searches every row of every security_signal* table
// for the marker.
func assertNoSafetyMarker(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	rows, err := pool.Query(t.Context(), `
SELECT table_name FROM information_schema.tables
WHERE table_schema = 'elitea_runtime' AND table_name LIKE 'security_signal%'`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		var dump []byte
		if err := pool.QueryRow(t.Context(), fmt.Sprintf(
			`SELECT convert_to(COALESCE(jsonb_agg(to_jsonb(r))::text, ''), 'UTF8') FROM elitea_runtime.%s AS r`, pgx.Identifier{table}.Sanitize()),
		).Scan(&dump); err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(dump, []byte(safetyMarker)) {
			t.Fatalf("the planted marker reached %s", table)
		}
	}
}

// approvalEntryFor is one ledger row of a call whose arguments held the
// marker (the ledger keeps their digest only).
func approvalEntryFor(interrupt, path, phase, outcome, action string, actor objectids.UserID) approvalEntry {
	return approvalEntry{
		ProjectID: objectids.V4FromTestNumber[objectids.ProjectID](1), ExecutionID: "exec-2377", ResponseMessageID: "resp-" + safetyMarker,
		InterruptID: interrupt + "-" + safetyMarker, Path: path, Phase: phase, Outcome: outcome, Action: action,
		ActorUserID: actor, TriggerOrigin: "manual",
		Call: approvalCall{
			GuardrailType: "sensitive_tool", ToolName: "delete_rows", ToolkitName: "crm",
			ArgumentDigest: "sha256:" + strings.Repeat("ab", 32),
		},
	}
}

func recordApprovalTx(t *testing.T, pool *pgxpool.Pool, entry approvalEntry) bool {
	t.Helper()
	var inserted bool
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		var err error
		inserted, err = recordApproval(t.Context(), pgxExecutor{queryer: tx}, entry)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return inserted
}

// E3.7a: a rejection gives one tool.approval_rejected with the path, the
// trigger origin, the guardrail, the tool and the person's surrogate; an
// approved, edited or answered decision gives none; a replay adds none.
func TestPostgresApprovalRejectionGivesOneSignal(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	installRuntimeSafetySignals(t, pool)

	if !recordApprovalTx(t, pool, approvalEntryFor("int-1", approvalPathInterrupt, approvalPhaseDecision, ApprovalOutcomeRejected, "reject", objectids.UserIDFromTestNumber(42))) {
		t.Fatal("the rejection was not recorded")
	}
	// The same wait replayed: no row, no signal.
	if recordApprovalTx(t, pool, approvalEntryFor("int-1", approvalPathInterrupt, approvalPhaseDecision, ApprovalOutcomeRejected, "reject", objectids.UserIDFromTestNumber(42))) {
		t.Fatal("a replayed decision wrote a second row")
	}
	for i, outcome := range []string{ApprovalOutcomeApproved, ApprovalOutcomeEdited, ApprovalOutcomeAnswered} {
		recordApprovalTx(t, pool, approvalEntryFor(fmt.Sprintf("int-ok-%d", i), approvalPathInterrupt, approvalPhaseDecision, outcome, "approve", objectids.UserIDFromTestNumber(42)))
	}
	signals := storedSignals(t, pool, securitysignal.TypeApprovalRejected)
	if len(signals) != 1 {
		t.Fatalf("signals = %+v, want one (the rejection, once)", signals)
	}
	s := signals[0]
	if s.ProjectGUID != objectids.V4FromTestNumber[objectids.ProjectID](1).String() || s.Signal.Disposition != securitysignal.DispositionRejected || s.Signal.Origin != securitysignal.OriginServer {
		t.Fatalf("signal = %+v", s)
	}
	if s.Actor.Type != "user" || s.Actor.ID == "" || s.Actor.ID == "00000000-0000-0000-0000-000000000042" || s.Actor.Role != "subject" {
		t.Fatalf("actor %+v: want the person's surrogate", s.Actor)
	}
	for prefix, want := range map[string]string{
		securitysignal.LabelPath: "interrupt", securitysignal.LabelTriggerOrigin: "manual",
		securitysignal.LabelGuardrail: "sensitive_tool", securitysignal.LabelTool: "delete_rows", securitysignal.LabelToolkit: "crm",
	} {
		if got := label(s, prefix); got != want {
			t.Errorf("label %s%q, want %q", prefix, got, want)
		}
	}
	if s.Signal.Evidence == nil || s.Signal.Evidence.Digest != "sha256:"+strings.Repeat("ab", 32) {
		t.Fatalf("evidence %+v: want the ledger's argument digest", s.Signal.Evidence)
	}
	if s.Correlation == nil || s.Correlation.CorrelationID != "exec-2377" {
		t.Fatalf("correlation %+v", s.Correlation)
	}
	assertNoSafetyMarker(t, pool)
}

// E3.7a: a rejection from the interrupt route, end to end.
func TestPostgresApprovalRejectionFromTheInterruptRoute(t *testing.T) {
	h := newInterruptHarness(t)
	installRuntimeSafetySignals(t, h.pool)
	response := h.newResponse()
	key, _ := h.raiseLedgered(response)
	if _, err := h.decide(interruptOwner, response, key, "reject", "reject", ""); err != nil {
		t.Fatal(err)
	}
	signals := storedSignals(t, h.pool, securitysignal.TypeApprovalRejected)
	if len(signals) != 1 || label(signals[0], securitysignal.LabelPath) != "interrupt" {
		t.Fatalf("signals = %+v, want one on path interrupt", signals)
	}
}

// E3.7a: a rejection a desktop local turn commits (path desktop, the entry
// local_turns_unattended.go records for a person's exchange) has origin
// client; E9.8b: only from a commit at the signal contract.
func TestPostgresDesktopRejectionHasOriginClient(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	installRuntimeSafetySignals(t, pool)
	old := approvalEntryFor("desk-0", approvalPathDesktop, approvalPhaseDecision, ApprovalOutcomeRejected, "reject", objectids.UserIDFromTestNumber(42))
	old.ResponseMessageID = ""
	recordApprovalTx(t, pool, old)
	entry := approvalEntryFor("desk-1", approvalPathDesktop, approvalPhaseDecision, ApprovalOutcomeRejected, "reject", objectids.UserIDFromTestNumber(42))
	entry.ResponseMessageID = ""
	entry.SignalContract = 1
	recordApprovalTx(t, pool, entry)
	signals := storedSignals(t, pool, securitysignal.TypeApprovalRejected)
	if len(signals) != 1 || signals[0].Signal.Origin != securitysignal.OriginClient || label(signals[0], securitysignal.LabelPath) != "desktop" {
		t.Fatalf("signals = %+v, want one with origin client", signals)
	}
}

// E3.7a: an ingest that refuses (no deployment key) never fails the
// approval: the row and its audit event commit.
func TestPostgresApprovalSignalFailureKeepsTheApproval(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	signaltest.ApplyLedger(t, pool)
	installRuntimeSafetyIngester(t, securitysignal.NewIngester(securitysignal.IngesterConfig{}))
	if !recordApprovalTx(t, pool, approvalEntryFor("fail-1", approvalPathRoot, approvalPhaseDecision, ApprovalOutcomeRejected, "reject", objectids.UserIDFromTestNumber(42))) {
		t.Fatal("the rejection was not recorded")
	}
	if n := countRows(t, pool, `SELECT count(*) FROM elitea_runtime.approval_ledger WHERE outcome = 'rejected'`); n != 1 {
		t.Fatalf("ledger rows = %d, want 1", n)
	}
	if got := storedSignals(t, pool, securitysignal.TypeApprovalRejected); len(got) != 0 {
		t.Fatalf("signals = %+v, want none (the ingest refused)", got)
	}
}

// failingSafetyHook fails every fact in its savepoint.
type failingSafetyHook struct{ panics bool }

func (h failingSafetyHook) fail(ctx context.Context, tx pgx.Tx) error {
	if h.panics {
		panic("hook bug")
	}
	_, err := tx.Exec(ctx, `SELECT 1/0`)
	return err
}

func (h failingSafetyHook) CapStopped(ctx context.Context, tx pgx.Tx, _ safety.CapStop) error {
	return h.fail(ctx, tx)
}

func (h failingSafetyHook) SuspensionChanged(ctx context.Context, tx pgx.Tx, _ safety.SuspensionChange) error {
	return h.fail(ctx, tx)
}

func capSignals(t *testing.T, pool *pgxpool.Pool, executionID string) []securitysignal.Canonical {
	t.Helper()
	var out []securitysignal.Canonical
	for _, s := range storedSignals(t, pool, securitysignal.TypeCapReached) {
		if s.Correlation != nil && s.Correlation.CorrelationID == executionID {
			out = append(out, s)
		}
	}
	return out
}

func assertOneCapSignal(t *testing.T, pool *pgxpool.Pool, executionID, cap, stop string) {
	t.Helper()
	signals := capSignals(t, pool, executionID)
	if len(signals) != 1 {
		t.Fatalf("%s: signals = %+v, want one", executionID, signals)
	}
	s := signals[0]
	if label(s, securitysignal.LabelCap) != cap || label(s, securitysignal.LabelStop) != stop ||
		s.Signal.Disposition != securitysignal.DispositionBlocked || s.ProjectGUID != objectids.ProjectIDFromTestNumber(1).String() {
		t.Fatalf("%s: signal = %+v", executionID, s)
	}
}

// E3.7a: the wall cap gives one resource.cap_reached; the second renewal
// adds none.
func TestPostgresWallCapGivesOneSignal(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	installRuntimeSafetySignals(t, pool)
	walls, err := NewRunWallCapRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	seedAgentRun(t, pool, "sig-wall", 1, 31)
	if _, err := pool.Exec(t.Context(), `UPDATE elitea_runtime.execution_jobs
SET admitted_at = clock_timestamp() - interval '2 hours' WHERE execution_id = 'sig-wall'`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := walls.EnforceWallCap(t.Context(), "sig-wall", 1, time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	assertOneCapSignal(t, pool, "sig-wall", "max_wall_seconds", "wall_cap")
}

// E3.7a: the spend routine gives one signal per cancelled run; a second
// pass adds none.
func TestPostgresSpendCapGivesOneSignalPerRun(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	installRuntimeSafetySignals(t, pool)
	repo, err := NewRunCapsRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	seedAgentRun(t, pool, "sig-spend", 1, 31)
	if _, err := pool.Exec(t.Context(), `
UPDATE elitea_runtime.execution_jobs SET run_caps = '{"max_spend": 0.01}'::jsonb WHERE execution_id = 'sig-spend';
INSERT INTO gateway.llm_request_logs (project_id, provider, model, operation, cost_usd, execution_id)
VALUES ('00000000-0000-0000-0000-000000000001', 'search', 'web', 'tool', 0.02, 'sig-spend')`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := repo.EnforceSpendCaps(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	assertOneCapSignal(t, pool, "sig-spend", "max_spend", "spend_cap")
}

// E3.7a: a cap the worker reported gives one signal; the same frame
// projected again adds none (the event id is the run's, generation's and
// cap's).
func TestPostgresWorkerCapGivesOneSignal(t *testing.T) {
	h := newInterruptHarness(t)
	installRuntimeSafetySignals(t, h.pool)
	response := h.newResponse()
	h.bindToConversation(response)
	executionID := h.executions[response]
	record := outputRecord{ExecutionID: executionID, Generation: 1, ResourceProjectID: objectids.ProjectIDFromTestNumber(1), ProjectionProjectID: objectids.ProjectIDFromTestNumber(1)}
	for range 2 {
		if _, err := capInTx(t, h, func(tx sqlExecutor) (string, error) {
			return "", presentWorkerCapReached(t.Context(), tx, record, "max_tool_calls")
		}); err != nil {
			t.Fatal(err)
		}
	}
	assertOneCapSignal(t, h.pool, executionID, "max_tool_calls", "worker")
}

// E3.7a: a hook that fails or panics never fails the cap stop.
func TestPostgresCapSignalFailureKeepsTheStop(t *testing.T) {
	for name, hook := range map[string]failingSafetyHook{"statement fails": {}, "panics": {panics: true}} {
		t.Run(name, func(t *testing.T) {
			pool := newMigratedPostgresIntegrationPool(t)
			t.Cleanup(safety.InstallSignalHook(hook))
			walls, err := NewRunWallCapRepository(pool)
			if err != nil {
				t.Fatal(err)
			}
			seedAgentRun(t, pool, "sig-wall-fault", 1, 31)
			if _, err := pool.Exec(t.Context(), `UPDATE elitea_runtime.execution_jobs
SET admitted_at = clock_timestamp() - interval '2 hours' WHERE execution_id = 'sig-wall-fault'`); err != nil {
				t.Fatal(err)
			}
			if got, err := walls.EnforceWallCap(t.Context(), "sig-wall-fault", 1, time.Hour); err != nil || !got {
				t.Fatalf("cancelled = %t, %v", got, err)
			}
			if desiredState(t, pool, "sig-wall-fault") != "CANCELLED" {
				t.Fatal("the cap stop did not commit")
			}
		})
	}
}

// E3.7b: each rule's trip gives one resource.breaker_tripped with the rule,
// on the agent in its project; the tool streak also gives one
// tool.failure_streak with the tool and the run; a trip that finds the
// agent suspended gives none.
func TestPostgresBreakerTripGivesOneSignalPerRule(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedAgentReleaseFixture(t, pool)
	installRuntimeSafetySignals(t, pool)
	store := newBreakerTestStore(t, pool)
	trips := []breaker.Trip{
		{Rule: breaker.RuleErrorRate, Unit: breaker.UnitPercent, Observed: 62.5, Threshold: 50, WindowRuns: 8, FailedRuns: 5},
		{Rule: breaker.RuleSpendPerHour, Unit: breaker.UnitUSD, Observed: 12.346, Threshold: 10, WindowSeconds: 3600},
		{Rule: breaker.RuleToolFailureStreak, Unit: breaker.UnitConsecutiveFailures, Observed: 6, Threshold: 5,
			ToolName: "search_docs", ExecutionID: "exec-streak"},
		{Rule: breaker.RuleRunsPerHour, Unit: breaker.UnitRuns, Observed: 301, Threshold: 300, WindowSeconds: 3600},
	}
	for i, trip := range trips {
		trip.Key = breaker.AgentKey{ProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationID: objectids.ApplicationIDFromTestNumber(uint64(int64(41 + i)))}
		trip.Tier, trip.ResumeRequires = agentlifecycle.TierLow, safety.ResumeAnyAdmin
		if _, err := store.Trip(t.Context(), trip); err != nil {
			t.Fatalf("%s: %v", trip.Rule, err)
		}
		// The agent is suspended now: a second trip gives nothing.
		var already *safety.AlreadySuspendedError
		if _, err := store.Trip(t.Context(), trip); !errors.As(err, &already) {
			t.Fatalf("%s: second trip = %v, want AlreadySuspendedError", trip.Rule, err)
		}
	}
	tripped := storedSignals(t, pool, securitysignal.TypeBreakerTripped)
	if len(tripped) != len(trips) {
		t.Fatalf("breaker signals = %d, want %d", len(tripped), len(trips))
	}
	want := map[string][2]string{
		"error_rate": {"62.50", "50"}, "spend_per_hour": {"12.35", "10"},
		"tool_failure_streak": {"6", "5"}, "runs_per_hour": {"301", "300"},
	}
	for i, s := range tripped {
		rule := label(s, securitysignal.LabelRule)
		numbers, ok := want[rule]
		if !ok || label(s, securitysignal.LabelObserved) != numbers[0] || label(s, securitysignal.LabelThreshold) != numbers[1] {
			t.Errorf("signal %d labels %v", i, s.Signal.Labels)
		}
		if s.ProjectGUID != objectids.ProjectIDFromTestNumber(1).String() || s.Target == nil || s.Target.Type != "application" || s.Signal.Severity != securitysignal.SeverityHigh {
			t.Errorf("signal %d = %+v", i, s)
		}
	}
	streak := storedSignals(t, pool, securitysignal.TypeFailureStreak)
	if len(streak) != 1 || label(streak[0], securitysignal.LabelTool) != "search_docs" ||
		streak[0].Correlation == nil || streak[0].Correlation.CorrelationID != "exec-streak" {
		t.Fatalf("failure streak signals = %+v", streak)
	}
	// The suspension start of each trip is signalled too (E3.7c).
	if starts := storedSignals(t, pool, securitysignal.TypeSuspended); len(starts) != len(trips) {
		t.Fatalf("suspension signals = %d, want %d", len(starts), len(trips))
	}
}

// E3.7b: a refused ingest leaves the suspension and the trip in place.
func TestPostgresBreakerSignalFailureKeepsTheTrip(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedAgentReleaseFixture(t, pool)
	signaltest.ApplyLedger(t, pool)
	installRuntimeSafetyIngester(t, securitysignal.NewIngester(securitysignal.IngesterConfig{}))
	store := newBreakerTestStore(t, pool)
	created, err := store.Trip(t.Context(), breaker.Trip{
		Key: breaker.AgentKey{ProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationID: objectids.ApplicationIDFromTestNumber(31)}, Tier: agentlifecycle.TierLow, ResumeRequires: safety.ResumeAnyAdmin,
		Rule: breaker.RuleRunsPerHour, Unit: breaker.UnitRuns, Observed: 301, Threshold: 300, WindowSeconds: 3600,
	})
	if err != nil || !created.ID.Valid() {
		t.Fatalf("trip = %+v, %v", created, err)
	}
	if n := countRows(t, pool, `SELECT count(*) FROM elitea_runtime.execution_suspensions WHERE id = $1 AND resumed_at IS NULL`, created.ID); n != 1 {
		t.Fatal("the breaker suspension did not commit")
	}
	if got := storedSignals(t, pool, securitysignal.TypeBreakerTripped, securitysignal.TypeSuspended); len(got) != 0 {
		t.Fatalf("signals = %+v, want none", got)
	}
}

// E3.7c: a start and an end of every scope and every source each give one
// resource.suspended with the scope and the source; a project or agent
// scope lands in its project's partition, the others in the platform one;
// a duplicate start and a second resume give none.
func TestPostgresSuspensionStartAndEndGiveOneSignalEach(t *testing.T) {
	repo, pool := newSuspensionRepo(t)
	installRuntimeSafetySignals(t, pool)
	cases := []struct {
		target  safety.Target
		source  safety.Source
		actor   objectids.UserID
		project uint64
	}{
		{safety.Target{Scope: safety.ScopePlatform}, safety.SourceManual, objectids.UserIDFromTestNumber(7), 0},
		{safety.Target{Scope: safety.ScopeProject, ProjectID: objectids.ProjectIDFromTestNumber(2)}, safety.SourceManual, objectids.UserIDFromTestNumber(7), 2},
		{safety.Target{Scope: safety.ScopeAgent, ProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationID: objectids.ApplicationIDFromTestNumber(51)}, safety.SourceBreaker, objectids.UserID{}, 1},
		{safety.Target{Scope: safety.ScopeAgent, ProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationID: objectids.ApplicationIDFromTestNumber(52)}, safety.SourceCertification, objectids.UserID{}, 1},
		{safety.Target{Scope: safety.ScopeAgent, ProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationID: objectids.ApplicationIDFromTestNumber(53)}, safety.SourceDismissal, objectids.UserIDFromTestNumber(7), 1},
		{safety.Target{Scope: safety.ScopeAgent}, safety.SourceSelfTest, objectids.UserID{}, 0},
		{safety.Target{Scope: safety.ScopeToolkitType, ToolkitType: "github"}, safety.SourceManual, objectids.UserIDFromTestNumber(7), 0},
	}
	for _, c := range cases {
		created, err := repo.CreateSuspension(t.Context(), safety.NewSuspension{
			Target: c.target, Reason: "reason " + safetyMarker, ActorID: c.actor, Source: c.source,
			ResumeRequires: safety.ResumeAnyAdmin,
		})
		if err != nil {
			t.Fatalf("%s/%s: %v", c.target.Scope, c.source, err)
		}
		var already *safety.AlreadySuspendedError
		if _, err := repo.CreateSuspension(t.Context(), safety.NewSuspension{
			Target: c.target, Reason: "again", ActorID: c.actor, Source: c.source, ResumeRequires: safety.ResumeAnyAdmin,
		}); !errors.As(err, &already) {
			t.Fatalf("%s/%s: duplicate start = %v", c.target.Scope, c.source, err)
		}
		if _, err := repo.ResumeSuspension(t.Context(), safety.ResumeRecord{ID: created.ID, ResumedBy: objectids.UserIDFromTestNumber(8), Reason: "done " + safetyMarker}); err != nil {
			t.Fatalf("%s/%s resume: %v", c.target.Scope, c.source, err)
		}
		if _, err := repo.ResumeSuspension(t.Context(), safety.ResumeRecord{ID: created.ID, ResumedBy: objectids.UserIDFromTestNumber(8)}); !errors.Is(err, safety.ErrNotActive) {
			t.Fatalf("%s/%s second resume = %v", c.target.Scope, c.source, err)
		}
	}
	signals := storedSignals(t, pool, securitysignal.TypeSuspended)
	if len(signals) != 2*len(cases) {
		t.Fatalf("signals = %d, want a start and an end per case (%d)", len(signals), 2*len(cases))
	}
	for i, c := range cases {
		start, end := signals[2*i], signals[2*i+1]
		for phase, s := range map[string]securitysignal.Canonical{"start": start, "end": end} {
			if label(s, securitysignal.LabelPhase) != phase || label(s, securitysignal.LabelScope) != string(c.target.Scope) ||
				label(s, securitysignal.LabelSource) != string(c.source) || s.ProjectGUID != objectids.ProjectIDFromTestNumber(c.project).String() {
				t.Errorf("case %d %s: %+v", i, phase, s)
			}
		}
		if end.Signal.Disposition != securitysignal.DispositionObserved || end.Signal.Severity != securitysignal.SeverityInfo {
			t.Errorf("case %d end: %s/%s, want observed/info", i, end.Signal.Disposition, end.Signal.Severity)
		}
		wantStart := securitysignal.SeverityHigh
		if c.source == safety.SourceSelfTest {
			wantStart = securitysignal.SeverityInfo
		}
		if start.Signal.Disposition != securitysignal.DispositionSuspended || start.Signal.Severity != wantStart {
			t.Errorf("case %d start: %s/%s", i, start.Signal.Disposition, start.Signal.Severity)
		}
		if (c.actor.Valid()) != (start.Actor.Type == "user") || end.Actor.Type != "user" {
			t.Errorf("case %d actors: start %+v end %+v", i, start.Actor, end.Actor)
		}
		if c.target.Scope == safety.ScopeAgent && c.project > 0 && (start.Target == nil || start.Target.Type != "application") {
			t.Errorf("case %d: no agent target %+v", i, start.Target)
		}
	}
	assertNoSafetyMarker(t, pool)
}

// E3.7c: a hook that fails never fails the suspension or its resume.
func TestPostgresSuspensionSignalFailureKeepsTheSuspension(t *testing.T) {
	repo, pool := newSuspensionRepo(t)
	t.Cleanup(safety.InstallSignalHook(failingSafetyHook{}))
	created, err := repo.CreateSuspension(t.Context(), safety.NewSuspension{
		Target: safety.Target{Scope: safety.ScopeProject, ProjectID: objectids.ProjectIDFromTestNumber(2)}, Reason: "x", ActorID: objectids.UserIDFromTestNumber(7),
		Source: safety.SourceManual, ResumeRequires: safety.ResumeAnyAdmin,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ResumeSuspension(t.Context(), safety.ResumeRecord{ID: created.ID, ResumedBy: objectids.UserIDFromTestNumber(8)}); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, pool, `SELECT count(*) FROM elitea_runtime.execution_suspensions WHERE id = $1 AND resumed_at IS NOT NULL`, created.ID); n != 1 {
		t.Fatal("the suspension or its resume did not commit")
	}
}

// E3.7c: the resume writers other than ResumeSuspension (the dismissal
// ladder, the recertification pass) signal the end too, through
// signalSuspensionEnds.
func TestPostgresOtherResumeWritersSignalTheEnd(t *testing.T) {
	repo, pool := newSuspensionRepo(t)
	installRuntimeSafetySignals(t, pool)
	created, err := repo.CreateSuspension(t.Context(), safety.NewSuspension{
		Target: safety.Target{Scope: safety.ScopeAgent, ProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationID: objectids.ApplicationIDFromTestNumber(61)}, Reason: "x", ActorID: objectids.UserIDFromTestNumber(7),
		Source: safety.SourceDismissal, ResumeRequires: safety.ResumeAnyAdmin,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		ids, err := resumeDismissalSuspension(t.Context(), tx, WorkforceAgent{ProjectID: objectids.ProjectIDFromTestNumber(1), ApplicationID: objectids.ApplicationIDFromTestNumber(61)}, objectids.UserIDFromTestNumber(9), "reinstated")
		if err == nil && len(ids) != 1 {
			err = fmt.Errorf("resumed %v", ids)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var ends []securitysignal.Canonical
	for _, s := range storedSignals(t, pool, securitysignal.TypeSuspended) {
		if label(s, securitysignal.LabelPhase) == "end" {
			ends = append(ends, s)
		}
	}
	if len(ends) != 1 || label(ends[0], securitysignal.LabelSource) != "dismissal" || ends[0].ProjectGUID != objectids.ProjectIDFromTestNumber(1).String() {
		t.Fatalf("end signals = %+v (suspension %d)", ends, created.ID)
	}
}
