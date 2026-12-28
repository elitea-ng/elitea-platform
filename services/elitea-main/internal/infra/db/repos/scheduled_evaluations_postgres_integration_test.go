package repos

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/routines"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/evaluation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/releasegate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/scheduledeval"
)

// Shared 0401 (issue 4162): the scheduled evaluation of default versions over
// a real migrated database, with the real run starter. CI-only: skipped
// without the integration database.

// scheduledEvaluationFixture has agent 3 of project 1: published from
// `released`, with a draft default version that differs. Agent 4 was never
// published.
type scheduledEvaluationFixture struct {
	releaseGateFixture
	scheduled *ScheduledEvaluations
	starter   *evaluation.RunStarter
	clock     time.Time
	newAgent  objectids.ApplicationVersionID // the version of agent 4
	dataset4  objectids.ObjectID
}

func newScheduledEvaluationFixture(t *testing.T) *scheduledEvaluationFixture {
	t.Helper()
	fixture := &scheduledEvaluationFixture{releaseGateFixture: newReleaseGateFixture(t), clock: time.Now().Truncate(time.Microsecond)}
	ctx := t.Context()
	if _, err := fixture.pool.Exec(ctx, `
		ALTER TABLE p_00000000000000000000000000000001.application_versions ADD COLUMN IF NOT EXISTS name TEXT NOT NULL DEFAULT 'base';
		CREATE TABLE IF NOT EXISTS p_00000000000000000000000000000001.applications (id serial PRIMARY KEY);
		ALTER TABLE p_00000000000000000000000000000001.applications ADD COLUMN IF NOT EXISTS meta JSONB`); err != nil {
		t.Fatalf("widen the tenant tables: %v", err)
	}
	if _, err := fixture.pool.Exec(ctx, `
		INSERT INTO p_00000000000000000000000000000001.applications (id, name, owner_id, meta, created_at, updated_at) VALUES ('00000000-0000-0000-0000-000000000003', 'Agent 3', '00000000-0000-0000-0000-000000000001', jsonb_build_object('default_version_id', $1::text), (now() AT TIME ZONE 'utc'), (now() AT TIME ZONE 'utc')), ('00000000-0000-0000-0000-000000000004', 'Agent 4', '00000000-0000-0000-0000-000000000001', NULL, (now() AT TIME ZONE 'utc'), (now() AT TIME ZONE 'utc'))
		ON CONFLICT (id) DO UPDATE SET meta = EXCLUDED.meta`,
		fixture.draft.String()); err != nil {
		t.Fatalf("seed applications: %v", err)
	}
	if err := fixture.pool.QueryRow(ctx, `
		INSERT INTO p_00000000000000000000000000000001.application_versions (application_id, name, author_id, instructions, llm_settings, created_at)
		VALUES ('00000000-0000-0000-0000-000000000004', 'base', '00000000-0000-0000-0000-000000000001', 'never published', '{"model_name":"qwen"}', (now() AT TIME ZONE 'utc')) RETURNING id`).Scan(&fixture.newAgent); err != nil {
		t.Fatalf("seed version: %v", err)
	}
	if err := fixture.pool.QueryRow(ctx, `
		INSERT INTO p_00000000000000000000000000000001.eval_datasets (name, application_id) VALUES ('Four', '00000000-0000-0000-0000-000000000004') RETURNING id`).Scan(&fixture.dataset4); err != nil {
		t.Fatalf("seed dataset: %v", err)
	}
	if _, err := fixture.pool.Exec(ctx, `
		INSERT INTO p_00000000000000000000000000000001.eval_dataset_cases (dataset_id, input) VALUES ($1, 'Hello')`, fixture.dataset4); err != nil {
		t.Fatalf("seed case: %v", err)
	}
	var err error
	if fixture.scheduled, err = NewScheduledEvaluations(fixture.pool); err != nil {
		t.Fatal(err)
	}
	fixture.starter = evaluation.NewRunStarter(fixture.runs, NewEvalDimensionsRepo(fixture.pool), noopEnqueuer{})
	return fixture
}

// suite marks a dataset as a gate suite; days 0 sets no period.
func (f *scheduledEvaluationFixture) suite(t *testing.T, project, application int64, dataset objectids.ObjectID, days int) {
	t.Helper()
	actor, score := objectids.UserIDFromTestNumber(11), 50.0
	config := releasegate.SuiteConfig{ApplicationID: objectids.ApplicationIDFromTestNumber(uint64(application)), DatasetID: dataset, UpdatedBy: &actor,
		Criteria: []releasegate.Criterion{{DimensionID: f.dimension, Kind: releasegate.CriterionThreshold, MinScore: &score}}}
	if days > 0 {
		config.ReevaluateEveryDays = &days
	}
	if _, err := f.store.PutSuite(t.Context(), objectids.ProjectIDFromTestNumber(uint64(project)), config); err != nil {
		t.Fatal(err)
	}
}

func (f *scheduledEvaluationFixture) scheduler(t *testing.T, store scheduledeval.Store) *scheduledeval.Scheduler {
	t.Helper()
	scheduler, err := scheduledeval.New(clockedStore{store, f}, f.starter, f.runs,
		func(context.Context, objectids.ProjectID, objectids.UserID) (bool, error) { return true, nil },
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return scheduler
}

// clockedStore answers the fixture's time in place of the database's.
type clockedStore struct {
	scheduledeval.Store
	fixture *scheduledEvaluationFixture
}

func (s clockedStore) Now(context.Context) (time.Time, error) { return s.fixture.clock, nil }

func (f *scheduledEvaluationFixture) pass(t *testing.T, step time.Duration) scheduledeval.Result {
	t.Helper()
	f.clock = f.clock.Add(step)
	result, err := f.scheduler(t, f.scheduled).Pass(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// scheduledRuns answers the runs of an agent, oldest first.
func (f *scheduledEvaluationFixture) scheduledRuns(t *testing.T, application int) []evaluation.Run {
	t.Helper()
	runs, err := f.runs.ListRuns(t.Context(), projectOneText, evaluation.RunListFilter{ApplicationID: new(objectids.ApplicationIDFromTestNumber(uint64(int64(application)))), Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	for left, right := 0, len(runs)-1; left < right; left, right = left+1, right-1 {
		runs[left], runs[right] = runs[right], runs[left]
	}
	return runs
}

func (f *scheduledEvaluationFixture) finishRun(t *testing.T, id string) {
	t.Helper()
	run, err := objectids.ParseObjectID(id)
	if err != nil {
		t.Fatal(err)
	}
	f.finish(t, run, nil)
}

func (f *scheduledEvaluationFixture) state(t *testing.T, application int64) (attempt int64, reason, refusal string) {
	t.Helper()
	if err := f.pool.QueryRow(t.Context(), `
		SELECT attempt, COALESCE(attempt_reason, ''), COALESCE(refusal_code, '')
		FROM elitea_lifecycle.scheduled_evaluations
		WHERE tenant_project_id = '00000000-0000-0000-0000-000000000001' AND application_id = $1`, objectids.ApplicationIDFromTestNumber(uint64(application))).Scan(&attempt, &reason, &refusal); err != nil {
		t.Fatal(err)
	}
	return attempt, reason, refusal
}

func TestScheduledEvaluationScoresNewChangedAndStalePostgres(t *testing.T) {
	f := newScheduledEvaluationFixture(t)
	f.suite(t, 1, 4, f.dataset4, 7)
	// Agent 3 has a suite with no period: it takes no part.
	f.suite(t, 1, 3, f.datasetA, 0)

	f.pass(t, 0)
	if result := f.pass(t, scheduledeval.QuietPeriod); result.Started != 1 {
		t.Fatalf("new: %+v", result)
	}
	runs := f.scheduledRuns(t, 4)
	if len(runs) != 1 || runs[0].TriggerType != evaluation.RunTriggerOfflineBatch ||
		*runs[0].ApplicationVersionID != f.newAgent || runs[0].CreatedBy == nil || *runs[0].CreatedBy != objectids.UserIDFromTestNumber(11) ||
		runs[0].Snapshot.Agent == nil || runs[0].Snapshot.Agent.Instructions != "never published" {
		t.Fatalf("runs = %+v", runs)
	}
	if _, reason, _ := f.state(t, 4); reason != string(faults.EvaluationScheduleNew) {
		t.Fatalf("reason = %q", reason)
	}
	f.finishRun(t, runs[0].ID)

	if result := f.pass(t, 48*time.Hour); result.CarriedForward != 1 || result.Started != 0 {
		t.Fatalf("carried forward: %+v", result)
	}

	// The default version moves to another version.
	var next objectids.ApplicationVersionID
	if err := f.pool.QueryRow(t.Context(), `
		INSERT INTO p_00000000000000000000000000000001.application_versions (application_id, name, author_id, instructions, llm_settings, created_at)
		VALUES ('00000000-0000-0000-0000-000000000004', 'v2', '00000000-0000-0000-0000-000000000001', 'second', '{"model_name":"qwen"}', (now() AT TIME ZONE 'utc')) RETURNING id`).Scan(&next); err != nil {
		t.Fatal(err)
	}
	if result := f.pass(t, time.Minute); result.CarriedForward != 1 {
		t.Fatalf("a version that is not the default is no change: %+v", result)
	}
	if _, err := f.pool.Exec(t.Context(), `
		UPDATE p_00000000000000000000000000000001.applications SET meta = jsonb_build_object('default_version_id', $1::text) WHERE id = '00000000-0000-0000-0000-000000000004'`,
		next.String()); err != nil {
		t.Fatal(err)
	}
	f.pass(t, 0)
	if result := f.pass(t, scheduledeval.QuietPeriod); result.Started != 1 {
		t.Fatalf("changed: %+v", result)
	}
	runs = f.scheduledRuns(t, 4)
	if _, reason, _ := f.state(t, 4); reason != string(faults.EvaluationScheduleChanged) || len(runs) != 2 ||
		*runs[1].ApplicationVersionID != next {
		t.Fatalf("reason = %q, runs = %+v", reason, runs)
	}
	f.finishRun(t, runs[1].ID)

	if result := f.pass(t, 7*24*time.Hour); result.Started != 1 {
		t.Fatalf("stale: %+v", result)
	}
	if _, reason, _ := f.state(t, 4); reason != string(faults.EvaluationScheduleStale) {
		t.Fatalf("reason = %q", reason)
	}
	if other := f.scheduledRuns(t, 3); len(other) != 0 {
		t.Fatalf("an agent with no scheduled suite was scored: %+v", other)
	}
}

func TestScheduledEvaluationBudgetRefusedPostgres(t *testing.T) {
	f := newScheduledEvaluationFixture(t)
	f.suite(t, 1, 4, f.dataset4, 1)
	if _, err := f.pool.Exec(t.Context(), `
		INSERT INTO gateway.project_budget (project_id, is_unlimited, hard_limit_usd) VALUES ('00000000-0000-0000-0000-000000000001', false, 0.11)
		ON CONFLICT (project_id) DO UPDATE SET is_unlimited = false, hard_limit_usd = 0.11`); err != nil {
		t.Fatal(err)
	}
	month := time.Date(time.Now().UTC().Year(), time.Now().UTC().Month(), 1, 0, 0, 0, 0, time.UTC)
	if _, err := f.pool.Exec(t.Context(), `
		INSERT INTO gateway.llm_budget_accumulators (project_id, scope, scope_id, period_start, period_end, accumulated_cost)
		VALUES ('00000000-0000-0000-0000-000000000001', 'project', '00000000-0000-0000-0000-000000000001', $1::timestamptz, $1::timestamptz + interval '1 month', 5)
		ON CONFLICT (scope, scope_id, period_start) DO UPDATE SET accumulated_cost = 5`, month); err != nil {
		t.Fatal(err)
	}
	f.pass(t, 0)
	if result := f.pass(t, scheduledeval.QuietPeriod); result.Refused != 1 {
		t.Fatalf("pass = %+v", result)
	}
	for range 3 {
		f.pass(t, 5*time.Minute)
	}
	attempt, _, refusal := f.state(t, 4)
	if attempt != 1 || refusal != string(faults.EvaluationScheduleBudgetExhausted) || len(f.scheduledRuns(t, 4)) != 0 {
		t.Fatalf("attempt %d, refusal %q, %d runs", attempt, refusal, len(f.scheduledRuns(t, 4)))
	}
}

// The score of an unpublished version is no release evidence: it creates no
// gate, it does not count as a regression of the release, and it leaves the
// release, its head and the versions as they are.
func TestScheduledEvaluationIsNoReleaseEvidencePostgres(t *testing.T) {
	f := newScheduledEvaluationFixture(t)
	f.suite(t, 1, 3, f.datasetA, 7)
	evidence := func() (state string) {
		t.Helper()
		if err := f.pool.QueryRow(t.Context(), `
			SELECT jsonb_build_object(
				'gates', (SELECT jsonb_agg(gate) FROM elitea_lifecycle.release_gates AS gate),
				'gate_runs', (SELECT jsonb_agg(run) FROM elitea_lifecycle.release_gate_runs AS run),
				'releases', (SELECT jsonb_agg(release) FROM elitea_lifecycle.application_releases AS release),
				'heads', (SELECT jsonb_agg(head) FROM elitea_lifecycle.application_release_heads AS head),
				'versions', (SELECT jsonb_agg(version) FROM p_00000000000000000000000000000001.application_versions AS version),
				'registry', (SELECT jsonb_agg(agent) FROM elitea_lifecycle.agent_registry AS agent))::text`).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}

	// A change gate that passed, then a scheduled score of the draft in which
	// every case fails its target.
	releaseID := f.releaseID
	gateID, err := f.gate.StartGate(t.Context(), objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(3), f.draft, &releaseID)
	if err != nil {
		t.Fatal(err)
	}
	gate, err := f.gate.Result(t.Context(), objectids.ProjectIDFromTestNumber(1), gateID)
	if err != nil || len(gate.Runs) != 1 {
		t.Fatalf("gate = %+v, %v", gate, err)
	}
	f.finish(t, gate.Runs[0].EvalRunID, map[string]float64{f.cases[0]: 5, f.cases[1]: 5})
	if gate, err = f.gate.Result(t.Context(), objectids.ProjectIDFromTestNumber(1), gateID); err != nil || gate.State != releasegate.StatePassed {
		t.Fatalf("gate = %+v, %v", gate, err)
	}
	before := evidence()

	f.pass(t, 0)
	if result := f.pass(t, scheduledeval.QuietPeriod); result.Started != 1 {
		t.Fatalf("pass = %+v", result)
	}
	runs := f.scheduledRuns(t, 3)
	last := runs[len(runs)-1]
	if *last.ApplicationVersionID != f.draft || last.TriggerType != evaluation.RunTriggerOfflineBatch {
		t.Fatalf("scheduled run = %+v", last)
	}
	id, _ := objectids.ParseObjectID(last.ID)
	f.finish(t, id, map[string]float64{f.cases[0]: 1, f.cases[1]: 1})
	f.pass(t, 5*time.Minute)

	if after := evidence(); after != before {
		t.Fatalf("the score changed release evidence:\nbefore %s\nafter  %s", before, after)
	}
	if regressed, err := f.gate.RegressedSince(t.Context(), objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(3), time.Time{}); err != nil || regressed != nil {
		t.Fatalf("RegressedSince = %+v, %v", regressed, err)
	}
	if gate, err = f.gate.Result(t.Context(), objectids.ProjectIDFromTestNumber(1), gateID); err != nil || gate.Blocks() {
		t.Fatalf("the gate blocks after the score: %+v, %v", gate, err)
	}
}

// barrier makes every caller wait until n callers arrived.
func barrier(n int) func() {
	var arrived sync.WaitGroup
	arrived.Add(n)
	return func() {
		arrived.Done()
		arrived.Wait()
	}
}

// staleReader answers Candidates only when every replica has read them, so
// each replica holds the same due agent.
type staleReader struct {
	*ScheduledEvaluations
	meet func()
}

func (s staleReader) Candidates(ctx context.Context, before time.Time, limit int) ([]scheduledeval.Candidate, error) {
	candidates, err := s.ScheduledEvaluations.Candidates(ctx, before, limit)
	s.meet()
	return candidates, err
}

func TestTwoReplicasStartOneScheduledEvaluationPostgres(t *testing.T) {
	f := newScheduledEvaluationFixture(t)
	f.suite(t, 1, 4, f.dataset4, 7)
	f.pass(t, 0)
	f.clock = f.clock.Add(scheduledeval.QuietPeriod)

	const replicas = 3
	meet := barrier(replicas)
	var group sync.WaitGroup
	results, errs := make([]scheduledeval.Result, replicas), make([]error, replicas)
	for index := range replicas {
		scheduler := f.scheduler(t, staleReader{f.scheduled, meet})
		group.Go(func() { results[index], errs[index] = scheduler.Pass(t.Context()) })
	}
	group.Wait()
	started := 0
	for index := range replicas {
		if errs[index] != nil {
			t.Fatal(errs[index])
		}
		started += results[index].Started
	}
	if runs := f.scheduledRuns(t, 4); started != 1 || len(runs) != 1 {
		t.Fatalf("%d replicas started, %d runs; want one", started, len(runs))
	}
	if attempt, _, _ := f.state(t, 4); attempt != 1 {
		t.Fatalf("attempt = %d", attempt)
	}
}

// staleDueReader is staleReader for the release gate's scheduled gates.
type staleDueReader struct {
	*ReleaseGates
	meet func()
}

func (s staleDueReader) DueScheduled(ctx context.Context, now time.Time, limit int) ([]releasegate.ScheduledDue, error) {
	due, err := s.ReleaseGates.DueScheduled(ctx, now, limit)
	s.meet()
	return due, err
}

func TestTwoReplicasStartOneScheduledGatePostgres(t *testing.T) {
	f := newScheduledEvaluationFixture(t)
	f.suite(t, 1, 3, f.datasetA, 7)
	const replicas = 3
	meet := barrier(replicas)
	var group sync.WaitGroup
	errs := make([]error, replicas)
	for index := range replicas {
		gate, err := releasegate.New(staleDueReader{f.store, meet}, f.runs, f.starter, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatal(err)
		}
		group.Go(func() { _, errs[index] = gate.Pass(t.Context()) })
	}
	group.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	gates, err := f.store.ListGates(t.Context(), objectids.ProjectIDFromTestNumber(1), objectids.ApplicationIDFromTestNumber(3), 10)
	if err != nil || len(gates) != 1 || len(f.scheduledRuns(t, 3)) != 1 {
		t.Fatalf("%d gates, %d runs, %v; want one of each", len(gates), len(f.scheduledRuns(t, 3)), err)
	}
}

// A process that stops after its claim leaves an attempt with no run. The next
// process starts nothing for the agent, frees the slot later, and tries again
// after a day.
func TestScheduledEvaluationRestartInAPassPostgres(t *testing.T) {
	f := newScheduledEvaluationFixture(t)
	f.suite(t, 1, 4, f.dataset4, 7)
	f.pass(t, 0)
	candidates, err := f.scheduled.Candidates(t.Context(), f.clock, 10)
	if err != nil || len(candidates) != 1 {
		t.Fatalf("candidates = %+v, %v", candidates, err)
	}
	if _, err := f.scheduled.Claim(t.Context(), candidates[0], faults.EvaluationScheduleNew, f.clock); err != nil {
		t.Fatal(err)
	}
	f.pass(t, 5*time.Minute)
	f.pass(t, time.Hour)
	f.pass(t, time.Hour)
	if attempt, _, refusal := f.state(t, 4); attempt != 1 || refusal != string(faults.EvaluationScheduleInterrupted) {
		t.Fatalf("attempt %d, refusal %q", attempt, refusal)
	}
	if runs := f.scheduledRuns(t, 4); len(runs) != 0 {
		t.Fatalf("runs = %+v", runs)
	}
	if result := f.pass(t, 24*time.Hour); result.Started != 1 {
		t.Fatalf("after a day: %+v", result)
	}
}

// A process that stops between the insert of a run and its record leaves a run
// that the attempt does not name. The next pass finds it: the slot stays taken
// while it executes, and the version is not scored again.
func TestScheduledEvaluationFindsAnUnrecordedRunPostgres(t *testing.T) {
	f := newScheduledEvaluationFixture(t)
	f.suite(t, 1, 4, f.dataset4, 7)
	f.pass(t, 0)
	f.pass(t, scheduledeval.QuietPeriod)
	if _, err := f.pool.Exec(t.Context(), `
		UPDATE elitea_lifecycle.scheduled_evaluations
		SET run_ids = '{}', scored_version_id = NULL, scored_digest = NULL, suite_scores = '{}'`); err != nil {
		t.Fatal(err)
	}
	f.pass(t, time.Hour)
	open, err := f.scheduled.OpenAttempts(t.Context())
	if err != nil || len(open) != 1 || len(open[0].RunIDs) != 1 {
		t.Fatalf("open attempts = %+v, %v", open, err)
	}
	f.finishRun(t, f.scheduledRuns(t, 4)[0].ID)
	if result := f.pass(t, 48*time.Hour); result.CarriedForward != 1 || len(f.scheduledRuns(t, 4)) != 1 {
		t.Fatalf("pass = %+v, %d runs", result, len(f.scheduledRuns(t, 4)))
	}
}

// The scheduler takes its time from the database, so the clocks of the
// replicas do not matter.
func TestScheduledEvaluationClockIsTheDatabasePostgres(t *testing.T) {
	f := newScheduledEvaluationFixture(t)
	f.suite(t, 1, 4, f.dataset4, 7)
	scheduler, err := scheduledeval.New(f.scheduled, f.starter, f.runs,
		func(context.Context, objectids.ProjectID, objectids.UserID) (bool, error) { return true, nil },
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	var before, after, seen time.Time
	if err := f.pool.QueryRow(t.Context(), `SELECT clock_timestamp()`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if _, err := scheduler.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(t.Context(), `
		SELECT clock_timestamp(), seen_since FROM elitea_lifecycle.scheduled_evaluations`).Scan(&after, &seen); err != nil {
		t.Fatal(err)
	}
	if seen.Before(before) || seen.After(after) {
		t.Fatalf("seen at %s, outside %s to %s", seen, before, after)
	}
}

// The upgrade note tells operators to insert this row before the upgrade. The
// registration of the routine must keep it off, so no pass runs.
func TestScheduledEvaluationCanBeOffBeforeItsFirstPassPostgres(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	if _, err := pool.Exec(t.Context(), `
		INSERT INTO elitea_runtime.platform_routines (id, owner, default_schedule, enabled)
		VALUES ('main.scheduled_evaluation', 'main', '5m', false)
		ON CONFLICT (id) DO UPDATE SET enabled = false`); err != nil {
		t.Fatal(err)
	}
	loop := &routines.Loop{Backend: routines.NewStore(pool), Def: routines.Definition{
		ID: "main.scheduled_evaluation", Owner: routines.OwnerMain, DefaultSchedule: "5m", MinInterval: time.Minute}}
	passes := 0
	loop.Step(t.Context(), func(context.Context) (string, error) { passes++; return routines.OutcomeOK, nil })
	row, err := routines.NewStore(pool).Get(t.Context(), "main.scheduled_evaluation")
	if err != nil || row.Enabled || passes != 0 || row.MinInterval != time.Minute {
		t.Fatalf("row = %+v, %v, %d passes", row, err, passes)
	}
}

// One project with many due agents gets one slot at a time, and the slots of
// the deployment go to the projects in turn.
func TestScheduledEvaluationSlotsAreSharedPostgres(t *testing.T) {
	f := newScheduledEvaluationFixture(t)
	for application := int64(100); application < 130; application++ {
		f.suite(t, 1, application, objectids.ObjectIDFromTestNumber(uint64(application)), 1)
	}
	for project := int64(2); project <= 7; project++ {
		f.suite(t, project, 500, objectids.ObjectIDFromTestNumber(1), 1)
	}
	now := time.Now()
	// round claims as a pass does and ends every claim, one hour later.
	round := func() (served []objectids.ProjectID) {
		t.Helper()
		now = now.Add(time.Hour)
		candidates, err := f.scheduled.Candidates(t.Context(), now.Add(-scheduledeval.AttemptInterval), 200)
		if err != nil {
			t.Fatal(err)
		}
		var claimed []scheduledeval.Candidate
		for _, candidate := range candidates {
			if err := f.scheduled.Observe(t.Context(), candidate.Agent, nil, now, now); err != nil {
				t.Fatal(err)
			}
			_, err := f.scheduled.Claim(t.Context(), candidate, faults.EvaluationScheduleNew, now)
			switch {
			case err == nil:
				claimed = append(claimed, candidate)
				served = append(served, candidate.TenantProjectID)
			case !errors.Is(err, scheduledeval.ErrFull) && !errors.Is(err, scheduledeval.ErrProjectFull):
				t.Fatal(err)
			}
		}
		for _, candidate := range claimed {
			if err := f.scheduled.End(t.Context(), candidate.Agent, candidate.Attempt+1, "", now); err != nil {
				t.Fatal(err)
			}
		}
		return served
	}
	seen := map[objectids.ProjectID]int{}
	for range 2 {
		served := round()
		if len(served) != scheduledeval.MaxOpen {
			t.Fatalf("served %v, want %d", served, scheduledeval.MaxOpen)
		}
		for _, project := range served {
			seen[project]++
		}
	}
	// Eight slots, seven projects: every project had a turn, and the large one
	// at most two.
	if len(seen) != 7 || seen[objectids.ProjectIDFromTestNumber(1)] > 2 {
		t.Fatalf("slots per project = %v", seen)
	}

	// A look that cannot hold every agent takes one per project first.
	due, err := f.scheduled.Candidates(t.Context(), now, 3)
	if err != nil {
		t.Fatal(err)
	}
	projects := map[objectids.ProjectID]bool{}
	for _, candidate := range due {
		projects[candidate.TenantProjectID] = true
	}
	if len(projects) != len(due) {
		t.Fatalf("a bounded look holds one project twice: %+v", due)
	}
}
