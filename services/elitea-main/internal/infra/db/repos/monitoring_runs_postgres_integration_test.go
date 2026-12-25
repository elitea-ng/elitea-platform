package repos

// The monitoring run over a real migrated database (ADR-0040 Amendment 1,
// issue 4131): the real turn reader, the real consent record and the real run
// store. Requires ELITEA_TEST_DATABASE_URL; every test skips without it.

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agentmonitoring"
)

type promptJudge struct {
	prompts []string
	billing []agentmonitoring.Billing
}

func (j *promptJudge) Complete(ctx context.Context, prompt string) (string, error) {
	j.prompts = append(j.prompts, prompt)
	billing, _ := agentmonitoring.BillingFrom(ctx)
	j.billing = append(j.billing, billing)
	return `{"score": 85, "reason": "Fine. The user wrote to ana.k@acme-corp.io."}`, nil
}

func runnerOverDatabase(t *testing.T, f *monitoringFixture, judge agentmonitoring.Judge, maxDaily int) (*agentmonitoring.Runner, *MonitoringWatch, *MonitoringRunStore) {
	t.Helper()
	watch := newWatchStore(t, f)
	runs, err := NewMonitoringRunStore(f.pool, watch)
	if err != nil {
		t.Fatal(err)
	}
	caps := agentmonitoring.DefaultCaps()
	caps.MinTurns = 3
	caps.MaxJudgedTurnsPerProjectPerDay = maxDaily
	gate, err := agentmonitoring.NewGate(&fixedSettings{settings: agentmonitoring.PlatformSettings{
		Enabled: true, EnabledSince: time.Now().Add(-48 * time.Hour), Caps: caps, ReevaluateDays: 1,
	}}, watch)
	if err != nil {
		t.Fatal(err)
	}
	evidence, err := NewMonitoringEvidence(f.pool)
	if err != nil {
		t.Fatal(err)
	}
	runner, err := agentmonitoring.NewRunner(gate, runs, judge, evidence,
		func(context.Context, objectids.ProjectID, objectids.UserID) (bool, error) { return true, nil })
	if err != nil {
		t.Fatal(err)
	}
	return runner, watch, runs
}

func monitoringRunRequest(trigger string) agentmonitoring.RunRequest {
	return agentmonitoring.RunRequest{
		ProjectID: objectids.V4FromTestNumber[objectids.ProjectID](1), ApplicationID: objectids.ApplicationIDFromTestNumber(3), VersionID: objectids.ApplicationVersionIDFromTestNumber(9), Mode: agentmonitoring.ModeHistory, Trigger: trigger, Actor: objectids.UserIDFromTestNumber(7),
		Dimensions: []agentmonitoring.RunDimension{{Dimension: agentmonitoring.Dimension{ID: objectids.ObjectIDFromTestNumber(5), Name: "Helpful", Rubric: "r"}, Target: 70}},
	}
}

// Without the project's consent a run reads nothing and writes no run, whatever
// started it; with it the judge sees masked text, the project is billed, and
// neither the run rows nor the results hold a value the masker removes.
func TestMonitoringRunReadsOnlyUnderConsentAndStoresNoRawValue(t *testing.T) {
	f := newMonitoringFixture(t)
	f.legacyTables()
	f.exec(`INSERT INTO p_00000000000040008000000000000001.applications (id, name, owner_id, created_at, updated_at) VALUES ('00000000-0000-0000-0000-000000000003', 'Triage', '00000000-0000-4000-8000-000000000001', (now() AT TIME ZONE 'utc'), (now() AT TIME ZONE 'utc')) ON CONFLICT (id) DO NOTHING`)
	f.seedEligible(func(i int) string {
		return fmt.Sprintf("Write to maria.s%d@acme-corp.io or call +1 415 555 01%02d. Key ghp_abcdefghijklmnopqrstuvwxyz012345678%d", i, i, i)
	})
	judge := &promptJudge{}
	runner, watch, _ := runnerOverDatabase(t, f, judge, 500)
	if _, _, err := watch.SaveAgent(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), objectids.ApplicationIDFromTestNumber(3), agentmonitoring.ModeHistory, objectids.UserIDFromTestNumber(7), 25); err != nil {
		t.Fatal(err)
	}

	count := func(table string) int {
		var n int
		f.scan(&n, `SELECT count(*) FROM p_00000000000040008000000000000001.`+table)
		return n
	}
	for _, trigger := range []string{agentmonitoring.TriggerScheduled, agentmonitoring.TriggerOnDemand} {
		result, err := runner.Run(t.Context(), monitoringRunRequest(trigger))
		if err != nil || result.NotEvaluated != agentmonitoring.ReasonConsentMissing {
			t.Fatalf("%s without consent: %+v err = %v", trigger, result, err)
		}
	}
	if len(judge.prompts) != 0 || count("monitoring_runs") != 0 || count("monitoring_turn_results") != 0 {
		t.Fatalf("without consent: %d judge calls, %d runs, %d results", len(judge.prompts), count("monitoring_runs"), count("monitoring_turn_results"))
	}
	var reason string
	f.scan(&reason, `SELECT not_evaluated_reason FROM elitea_lifecycle.monitored_agents WHERE tenant_project_id = '00000000-0000-4000-8000-000000000001' AND application_id = '00000000-0000-0000-0000-000000000003'`)
	if reason != agentmonitoring.ReasonConsentMissing {
		t.Fatalf("the reason recorded on the watch row = %q", reason)
	}

	grantedBeforeTheTurns(f)
	result, err := runner.Run(t.Context(), monitoringRunRequest(agentmonitoring.TriggerScheduled))
	if err != nil || result.Status != agentmonitoring.RunFinished || result.Outcome != agentmonitoring.OutcomePassed || result.Judged != 4 {
		t.Fatalf("with consent: %+v err = %v", result, err)
	}
	if len(judge.prompts) != 4 {
		t.Fatalf("the judge was called %d times for four turns", len(judge.prompts))
	}
	for i, prompt := range judge.prompts {
		if strings.Contains(prompt, "acme-corp.io") || strings.Contains(prompt, "555 01") || strings.Contains(prompt, "ghp_") {
			t.Fatalf("the judge saw a value that masking removes: %q", prompt)
		}
		if judge.billing[i] != (agentmonitoring.Billing{ProjectID: objectids.V4FromTestNumber[objectids.ProjectID](1), Actor: objectids.UserIDFromTestNumber(7)}) {
			t.Fatalf("call %d billed %+v", i, judge.billing[i])
		}
	}
	var dump string
	f.scan(&dump, `SELECT coalesce(string_agg(row_to_json(r)::text, ' '), '') FROM p_00000000000040008000000000000001.monitoring_runs r`)
	var results string
	f.scan(&results, `SELECT coalesce(string_agg(row_to_json(r)::text, ' '), '') FROM p_00000000000040008000000000000001.monitoring_turn_results r`)
	for _, text := range []string{dump, results} {
		for _, seed := range []string{"acme-corp.io", "555 01", "ghp_", "Write to", "abcdefghijkl"} {
			if strings.Contains(text, seed) {
				t.Fatalf("a stored row holds %q: %s", seed, text)
			}
		}
	}
	var status, outcome string
	var judgedCount int
	f.scan(&status, `SELECT status FROM p_00000000000040008000000000000001.monitoring_runs`)
	f.scan(&outcome, `SELECT outcome FROM p_00000000000040008000000000000001.monitoring_runs`)
	f.scan(&judgedCount, `SELECT judged_count FROM p_00000000000040008000000000000001.monitoring_runs`)
	if status != "finished" || outcome != "passed" || judgedCount != 4 || count("monitoring_turn_results") != 4 {
		t.Fatalf("run row: %s %s judged %d, results %d", status, outcome, judgedCount, count("monitoring_turn_results"))
	}

	// The scored run makes the agent evaluated: the reason of the refused
	// attempts before it is gone, so the list shows its outcome.
	listed, err := watch.ListWatched(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1))
	if err != nil || len(listed) != 1 || listed[0].NotEvaluatedReason != "" {
		t.Fatalf("after a scored run the watch row still holds a reason: %+v err = %v", listed, err)
	}

	// Withdrawn: the next run reads nothing, on either path, and writes no row.
	if _, _, err := watch.AppendConsent(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), "revoked", objectids.UserIDFromTestNumber(7), "", time.Time{}); err != nil {
		t.Fatal(err)
	}
	calls := len(judge.prompts)
	for _, trigger := range []string{agentmonitoring.TriggerScheduled, agentmonitoring.TriggerOnDemand} {
		result, err := runner.Run(t.Context(), monitoringRunRequest(trigger))
		if err != nil || result.NotEvaluated != agentmonitoring.ReasonConsentMissing {
			t.Fatalf("after withdrawal, %s: %+v err = %v", trigger, result, err)
		}
	}
	if len(judge.prompts) != calls || count("monitoring_runs") != 1 {
		t.Fatalf("a run after the withdrawal read: %d judge calls (was %d), %d runs", len(judge.prompts), calls, count("monitoring_runs"))
	}
}

// The daily cap counts what the project's runs judged today, across agents.
func TestMonitoringRunStopsAtTheProjectsDailyCap(t *testing.T) {
	f := newMonitoringFixture(t)
	f.legacyTables()
	f.exec(`INSERT INTO p_00000000000040008000000000000001.applications (id, name, owner_id, created_at, updated_at) VALUES ('00000000-0000-0000-0000-000000000003', 'Triage', '00000000-0000-4000-8000-000000000001', (now() AT TIME ZONE 'utc'), (now() AT TIME ZONE 'utc')) ON CONFLICT (id) DO NOTHING`)
	f.seedEligible(func(i int) string { return fmt.Sprintf("A%d", i) })
	judge := &promptJudge{}
	runner, watch, runs := runnerOverDatabase(t, f, judge, 50)
	if _, _, err := watch.SaveAgent(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), objectids.ApplicationIDFromTestNumber(3), agentmonitoring.ModeHistory, objectids.UserIDFromTestNumber(7), 25); err != nil {
		t.Fatal(err)
	}
	grantedBeforeTheTurns(f)
	// The project already judged 47 turns today, in another agent's run.
	f.exec(`INSERT INTO p_00000000000040008000000000000001.monitoring_runs (application_id, application_version_id, mode, status, judged_count, finished_at)
VALUES ('00000000-0000-0000-0000-000000000004', '00000000-0000-0000-0000-000000000009', 'history', 'finished', 47, now())`)
	second, err := runner.Run(t.Context(), monitoringRunRequest(agentmonitoring.TriggerScheduled))
	if err != nil || second.Judged != 3 || second.Status != agentmonitoring.RunFinished || len(judge.prompts) != 3 {
		t.Fatalf("three turns of room: %+v err = %v judge calls = %d", second, err, len(judge.prompts))
	}
	third, err := runner.Run(t.Context(), monitoringRunRequest(agentmonitoring.TriggerScheduled))
	if err != nil || third.NotEvaluated != agentmonitoring.ReasonDailyCap || len(judge.prompts) != 3 {
		t.Fatalf("at the cap: %+v err = %v judge calls = %d", third, err, len(judge.prompts))
	}
	judged, err := runs.JudgedSince(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), time.Now().UTC().Truncate(24*time.Hour))
	if err != nil || judged != 50 {
		t.Fatalf("judged today = %d err = %v", judged, err)
	}
}

// A project that does not have the run tables yet reads as nothing judged and
// nothing to compare, never as an error that opens a run.
func TestMonitoringRunStoreReadsMissingTablesAsEmpty(t *testing.T) {
	f := newMonitoringFixture(t)
	f.legacyTables()
	runs, err := NewMonitoringRunStore(f.pool, newWatchStore(t, f))
	if err != nil {
		t.Fatal(err)
	}
	f.exec(`DROP TABLE p_00000000000040008000000000000001.monitoring_runs CASCADE`)
	n, err := runs.JudgedSince(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), time.Now())
	if err != nil || n != 0 {
		t.Fatalf("judged = %d err = %v", n, err)
	}
	previous, err := runs.PreviousHeadline(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), objectids.ApplicationIDFromTestNumber(3), "history")
	if err != nil || previous != nil {
		t.Fatalf("previous = %v err = %v", previous, err)
	}
}

// grantedBeforeTheTurns records a consent given an hour ago: a turn written
// before the consent is never read, so a fixture whose turns are minutes old
// needs a consent older than them.
func grantedBeforeTheTurns(f *monitoringFixture) {
	f.exec(`INSERT INTO elitea_lifecycle.monitoring_consents (tenant_project_id, state, decided_by, decided_at)
VALUES ('00000000-0000-4000-8000-000000000001', 'granted', '00000000-0000-0000-0000-000000000007', now() - interval '1 hour')`)
}

// hookJudge scores every turn and calls hook with the number of the call.
type hookJudge struct {
	calls int
	hook  func(call int)
}

func (j *hookJudge) Complete(context.Context, string) (string, error) {
	j.calls++
	j.hook(j.calls)
	return `{"score": 85, "reason": "Fine."}`, nil
}

// A reason that another attempt records while a run is judging is newer than
// the run: finishing it does not clear the reason, also when the same reason
// was already there before the run began.
func TestAFinishedRunKeepsAReasonRecordedSinceItStarted(t *testing.T) {
	f := newMonitoringFixture(t)
	f.legacyTables()
	f.exec(`INSERT INTO p_00000000000040008000000000000001.applications (id, name, owner_id, created_at, updated_at) VALUES ('00000000-0000-0000-0000-000000000003', 'Triage', '00000000-0000-4000-8000-000000000001', (now() AT TIME ZONE 'utc'), (now() AT TIME ZONE 'utc')) ON CONFLICT (id) DO NOTHING`)
	f.seedEligible(func(i int) string { return fmt.Sprintf("Answer %d", i) })
	judge := &hookJudge{}
	runner, watch, _ := runnerOverDatabase(t, f, judge, 500)
	if _, _, err := watch.SaveAgent(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), objectids.ApplicationIDFromTestNumber(3), agentmonitoring.ModeHistory, objectids.UserIDFromTestNumber(7), 25); err != nil {
		t.Fatal(err)
	}
	grantedBeforeTheTurns(f)
	record := func() {
		if err := watch.SetNotEvaluatedReason(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), objectids.ApplicationIDFromTestNumber(3), agentmonitoring.ReasonConsentMissing); err != nil {
			t.Fatal(err)
		}
	}
	record()
	judge.hook = func(call int) {
		if call == 4 {
			record()
		}
	}
	result, err := runner.Run(t.Context(), monitoringRunRequest(agentmonitoring.TriggerScheduled))
	if err != nil || result.Status != agentmonitoring.RunFinished || result.Judged != 4 {
		t.Fatalf("result = %+v err = %v", result, err)
	}
	listed, err := watch.ListWatched(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1))
	if err != nil || len(listed) != 1 || listed[0].NotEvaluatedReason != agentmonitoring.ReasonConsentMissing {
		t.Fatalf("the newer reason was cleared: %+v err = %v", listed, err)
	}
}

// Several starts at the same time (two servers, a second click) take the day's
// cap once between them: the reservations never add up to more than the cap,
// and an agent never has two running runs.
func TestStartsAtTheSameTimeSpendTheCapOnceAndRunAnAgentOnce(t *testing.T) {
	f := newMonitoringFixture(t)
	f.legacyTables()
	f.exec(`INSERT INTO p_00000000000040008000000000000001.applications (id, name, owner_id, created_at, updated_at) VALUES ('00000000-0000-0000-0000-000000000003', 'A', '00000000-0000-4000-8000-000000000001', (now() AT TIME ZONE 'utc'), (now() AT TIME ZONE 'utc')), ('00000000-0000-0000-0000-000000000004', 'B', '00000000-0000-4000-8000-000000000001', (now() AT TIME ZONE 'utc'), (now() AT TIME ZONE 'utc')), ('00000000-0000-0000-0000-000000000005', 'C', '00000000-0000-4000-8000-000000000001', (now() AT TIME ZONE 'utc'), (now() AT TIME ZONE 'utc')), ('00000000-0000-0000-0000-000000000006', 'D', '00000000-0000-4000-8000-000000000001', (now() AT TIME ZONE 'utc'), (now() AT TIME ZONE 'utc')) ON CONFLICT (id) DO NOTHING`)
	runs, err := NewMonitoringRunStore(f.pool, newWatchStore(t, f))
	if err != nil {
		t.Fatal(err)
	}
	day := time.Now().UTC().Truncate(24 * time.Hour)
	start := func(application int64) (agentmonitoring.StartedRun, error) {
		return runs.StartRun(t.Context(), agentmonitoring.NewRun{
			ProjectID: objectids.V4FromTestNumber[objectids.ProjectID](1), ApplicationID: objectids.ApplicationIDFromTestNumber(uint64(application)), VersionID: objectids.ApplicationVersionIDFromTestNumber(9), Mode: "history", Trigger: "scheduled", Actor: objectids.UserIDFromTestNumber(7),
			Want: 40, DailyCap: 100, Day: day,
		})
	}
	// Four agents start at once, 40 turns each, a cap of 100: 40 + 40 + 20.
	// Repeated, because a missing lock shows only when the starts overlap.
	for round := range 25 {
		f.exec(`DELETE FROM p_00000000000040008000000000000001.monitoring_runs`)
		type outcome struct {
			run agentmonitoring.StartedRun
			err error
		}
		results := make(chan outcome, 4)
		gate := make(chan struct{})
		for _, application := range []int64{3, 4, 5, 6} {
			go func() {
				<-gate
				run, err := start(application)
				results <- outcome{run, err}
			}()
		}
		close(gate)
		reserved, capped := 0, 0
		for range 4 {
			o := <-results
			switch {
			case o.err == nil:
				reserved += o.run.Reserved
			case errors.Is(o.err, agentmonitoring.ErrDailyCap):
				capped++
			default:
				t.Fatal(o.err)
			}
		}
		if reserved != 100 || capped != 1 {
			t.Fatalf("round %d: reserved %d turns (cap 100), %d refused", round, reserved, capped)
		}

	}

	// The same agent twice at once: one run.
	f.exec(`DELETE FROM p_00000000000040008000000000000001.monitoring_runs`)
	same := make(chan error, 3)
	gate := make(chan struct{})
	for range 3 {
		go func() {
			<-gate
			_, err := start(3)
			same <- err
		}()
	}
	close(gate)
	started, running := 0, 0
	for range 3 {
		switch err := <-same; {
		case err == nil:
			started++
		case errors.Is(err, agentmonitoring.ErrRunInProgress):
			running++
		default:
			t.Fatal(err)
		}
	}
	if started != 1 || running != 2 {
		t.Fatalf("started %d, refused as running %d", started, running)
	}
}

// Two servers (two runners over one database) starting the same agent at the
// same moment make one run between them, judge each turn once, and the roster
// and the last run read back what they made.
func TestTwoServersStartingTheSameAgentRunItOnce(t *testing.T) {
	f := newMonitoringFixture(t)
	f.legacyTables()
	f.exec(`INSERT INTO p_00000000000040008000000000000001.applications (id, name, owner_id, created_at, updated_at) VALUES ('00000000-0000-0000-0000-000000000003', 'Triage', '00000000-0000-4000-8000-000000000001', (now() AT TIME ZONE 'utc'), (now() AT TIME ZONE 'utc')) ON CONFLICT (id) DO NOTHING`)
	f.seedEligible(func(i int) string { return fmt.Sprintf("A%d", i) })
	judge := &promptJudge{}
	first, watch, runs := runnerOverDatabase(t, f, judge, 500)
	second, _, _ := runnerOverDatabase(t, f, judge, 500)
	if _, _, err := watch.SaveAgent(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), objectids.ApplicationIDFromTestNumber(3), agentmonitoring.ModeHistory, objectids.UserIDFromTestNumber(7), 25); err != nil {
		t.Fatal(err)
	}
	grantedBeforeTheTurns(f)

	// Both servers decided from the same state (no run yet), and the first one
	// finishes its whole run before the second one gets to start: the second
	// must still not start another.
	var none objectids.ObjectID
	request := monitoringRunRequest(agentmonitoring.TriggerScheduled)
	request.AfterRunID = &none
	one, err := first.Run(t.Context(), request)
	if err != nil || one.Status != agentmonitoring.RunFinished {
		t.Fatalf("first: %+v err = %v", one, err)
	}
	two, err := second.Run(t.Context(), request)
	var rows int
	f.scan(&rows, `SELECT count(*) FROM p_00000000000040008000000000000001.monitoring_runs`)
	if err != nil || two.Status != agentmonitoring.RunRunning || rows != 1 || len(judge.prompts) != 4 {
		t.Fatalf("second: %+v err = %v, %d runs, %d judge calls", two, err, rows, len(judge.prompts))
	}
	// A person's start is not held back by it (the five minutes since the last
	// run of the agent are a rule of their own, tested below).
	f.exec(`UPDATE p_00000000000040008000000000000001.monitoring_runs SET created_at = now() - interval '10 minutes'`)
	manual, err := second.Run(t.Context(), monitoringRunRequest(agentmonitoring.TriggerOnDemand))
	if err != nil || manual.Status != agentmonitoring.RunFinished {
		t.Fatalf("manual: %+v err = %v", manual, err)
	}
	f.exec(`DELETE FROM p_00000000000040008000000000000001.monitoring_runs WHERE trigger = 'on_demand'`)

	// The list's last saver is the actor of every agent of the project.
	f.exec(`INSERT INTO p_00000000000040008000000000000001.applications (id, name, owner_id, created_at, updated_at) VALUES ('00000000-0000-0000-0000-000000000004', 'Other', '00000000-0000-4000-8000-000000000001', (now() AT TIME ZONE 'utc'), (now() AT TIME ZONE 'utc')) ON CONFLICT (id) DO NOTHING`)
	if _, _, err := watch.SaveAgent(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), objectids.ApplicationIDFromTestNumber(4), agentmonitoring.ModeHistory, objectids.UserIDFromTestNumber(8), 25); err != nil {
		t.Fatal(err)
	}
	both, err := watch.Targets(t.Context())
	if err != nil || len(both) != 2 || both[0].Actor != objectids.UserIDFromTestNumber(8) || both[1].Actor != objectids.UserIDFromTestNumber(8) {
		t.Fatalf("targets = %+v err = %v", both, err)
	}
	// A watch row of a deleted agent is on no list anyone sees, and its saver
	// is not the actor of the agents that are.
	f.exec(`DELETE FROM p_00000000000040008000000000000001.applications WHERE id = '00000000-0000-0000-0000-000000000004'`)
	ghost, err := watch.Targets(t.Context())
	if err != nil || len(ghost) != 1 || !reflect.DeepEqual(ghost[0], agentmonitoring.Target{ProjectID: objectids.V4FromTestNumber[objectids.ProjectID](1), ApplicationID: objectids.ApplicationIDFromTestNumber(3), Mode: "history", Actor: objectids.UserIDFromTestNumber(7)}) {
		t.Fatalf("targets with a deleted agent's row = %+v err = %v", ghost, err)
	}
	f.exec(`DELETE FROM elitea_lifecycle.monitored_agents WHERE application_id = '00000000-0000-0000-0000-000000000004'`)
	targets, err := watch.Targets(t.Context())
	if err != nil || len(targets) != 1 || !reflect.DeepEqual(targets[0], agentmonitoring.Target{ProjectID: objectids.V4FromTestNumber[objectids.ProjectID](1), ApplicationID: objectids.ApplicationIDFromTestNumber(3), Mode: "history", Actor: objectids.UserIDFromTestNumber(7)}) {
		t.Fatalf("targets = %+v err = %v", targets, err)
	}
	last, err := runs.LastRun(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), objectids.ApplicationIDFromTestNumber(3), "history")
	if err != nil || last == nil || last.VersionID != objectids.ApplicationVersionIDFromTestNumber(9) {
		t.Fatalf("last run = %+v err = %v", last, err)
	}
	if none, err := runs.LastRun(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), objectids.ApplicationIDFromTestNumber(3), "hybrid"); err != nil || none != nil {
		t.Fatalf("a run of another mode: %+v err = %v", none, err)
	}
}

// A pipeline cannot be watched: the server refuses it as it refuses an id that
// is no agent, whatever the picker offers.
func TestAPipelineCannotBeWatched(t *testing.T) {
	f := newMonitoringFixture(t)
	watch := newWatchStore(t, f)
	f.exec(`INSERT INTO p_00000000000040008000000000000001.applications (id, name, owner_id, created_at, updated_at) VALUES ('00000000-0000-0000-0000-000000000003', 'Agent', '00000000-0000-4000-8000-000000000001', (now() AT TIME ZONE 'utc'), (now() AT TIME ZONE 'utc')), ('00000000-0000-0000-0000-000000000006', 'Flow', '00000000-0000-4000-8000-000000000001', (now() AT TIME ZONE 'utc'), (now() AT TIME ZONE 'utc')) ON CONFLICT (id) DO NOTHING`)
	f.exec(`INSERT INTO p_00000000000040008000000000000001.application_versions (application_id, name, author_id, agent_type, created_at) VALUES ('00000000-0000-0000-0000-000000000003', 'base', '00000000-0000-0000-0000-000000000007', 'openai', (now() AT TIME ZONE 'utc')), ('00000000-0000-0000-0000-000000000006', 'base', '00000000-0000-0000-0000-000000000007', 'pipeline', (now() AT TIME ZONE 'utc'))`)
	if _, _, err := watch.SaveAgent(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), objectids.ApplicationIDFromTestNumber(3), agentmonitoring.ModeHistory, objectids.UserIDFromTestNumber(7), 25); err != nil {
		t.Fatalf("an agent: %v", err)
	}
	if _, _, err := watch.SaveAgent(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), objectids.ApplicationIDFromTestNumber(6), agentmonitoring.ModeHistory, objectids.UserIDFromTestNumber(7), 25); !errors.Is(err, agentmonitoring.ErrAgentNotFound) {
		t.Fatalf("a pipeline: err = %v", err)
	}
	var n int
	f.scan(&n, `SELECT count(*) FROM elitea_lifecycle.monitored_agents WHERE application_id = '00000000-0000-0000-0000-000000000006'`)
	if n != 0 {
		t.Fatalf("a pipeline row was written")
	}
}

// A Live run is a monitoring run: one per agent at a time, linked to its
// evaluation run, pending until settled, and a settle keeps the fallback and its
// reason the start recorded.
func TestALiveMonitoringRunIsStartedLinkedAndSettled(t *testing.T) {
	f := newMonitoringFixture(t)
	f.legacyTables()
	runs, err := NewMonitoringRunStore(f.pool, newWatchStore(t, f))
	if err != nil {
		t.Fatal(err)
	}
	row, err := runs.StartLive(t.Context(), agentmonitoring.NewLiveRun{
		ProjectID: objectids.V4FromTestNumber[objectids.ProjectID](1), ApplicationID: objectids.ApplicationIDFromTestNumber(3), VersionID: objectids.ApplicationVersionIDFromTestNumber(9), Mode: "hybrid", Trigger: "scheduled", Actor: objectids.UserIDFromTestNumber(7),
		Fallback: "live", Reason: agentmonitoring.ReasonConsentMissing,
	})
	if err != nil || !row.Valid() {
		t.Fatalf("row = %+v err = %v", row, err)
	}
	if _, err := runs.StartLive(t.Context(), agentmonitoring.NewLiveRun{ProjectID: objectids.V4FromTestNumber[objectids.ProjectID](1), ApplicationID: objectids.ApplicationIDFromTestNumber(3), VersionID: objectids.ApplicationVersionIDFromTestNumber(9), Mode: "hybrid", Trigger: "scheduled"}); !errors.Is(err, agentmonitoring.ErrRunInProgress) {
		t.Fatalf("a second running run: err = %v", err)
	}
	if err := runs.Link(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), row, evalID(55)); err != nil {
		t.Fatal(err)
	}
	pending, err := runs.Pending(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1))
	if err != nil || len(pending) != 1 || pending[0].EvalRunID != evalID(55) || pending[0].Mode != "hybrid" || pending[0].VersionID != objectids.ApplicationVersionIDFromTestNumber(9) {
		t.Fatalf("pending = %+v err = %v", pending, err)
	}
	headline := 82.5
	if err := runs.FinishRun(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), row, agentmonitoring.RunEnd{Status: "finished", Outcome: "passed", Headline: &headline}); err != nil {
		t.Fatal(err)
	}
	var fallback, reason, outcome string
	f.scan(&fallback, `SELECT fallback FROM p_00000000000040008000000000000001.monitoring_runs WHERE id = $1`, row)
	f.scan(&reason, `SELECT reason FROM p_00000000000040008000000000000001.monitoring_runs WHERE id = $1`, row)
	f.scan(&outcome, `SELECT outcome FROM p_00000000000040008000000000000001.monitoring_runs WHERE id = $1`, row)
	if fallback != "live" || reason != agentmonitoring.ReasonConsentMissing || outcome != "passed" {
		t.Fatalf("fallback %q reason %q outcome %q", fallback, reason, outcome)
	}
	if pending, _ := runs.Pending(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1)); len(pending) != 0 {
		t.Fatalf("a settled run is still pending: %+v", pending)
	}
	// The list reads it as the agent's newest scored run.
	f.exec(`UPDATE p_00000000000040008000000000000001.monitoring_runs SET created_at = now() - interval '10 minutes'`)
	if _, err := runs.StartLive(t.Context(), agentmonitoring.NewLiveRun{ProjectID: objectids.V4FromTestNumber[objectids.ProjectID](1), ApplicationID: objectids.ApplicationIDFromTestNumber(3), VersionID: objectids.ApplicationVersionIDFromTestNumber(9), Mode: "live", Trigger: "on_demand"}); err != nil {
		t.Fatalf("a Live agent's own run: %v", err)
	}
}

// The run read has figures and never the rationale; the text read is by the
// agent's own run and turn in the project's own schema.
func TestRunFiguresCarryNoTextAndTheTextIsReadOnlyThroughItsOwnAgent(t *testing.T) {
	f := newMonitoringFixture(t)
	f.legacyTables()
	watch := newWatchStore(t, f)
	runs, err := NewMonitoringRunStore(f.pool, watch)
	if err != nil {
		t.Fatal(err)
	}
	row, err := runs.StartLive(t.Context(), agentmonitoring.NewLiveRun{ProjectID: objectids.V4FromTestNumber[objectids.ProjectID](1), ApplicationID: objectids.ApplicationIDFromTestNumber(3), VersionID: objectids.ApplicationVersionIDFromTestNumber(9), Mode: "live", Trigger: "on_demand"})
	if err != nil {
		t.Fatal(err)
	}
	const text = "masked reading of one turn"
	// The run was made under consent 3; that is the consent that counts below.
	f.exec(`UPDATE p_00000000000040008000000000000001.monitoring_runs SET consent_id = $2::uuid WHERE id = $1`, row, objectids.V4FromTestNumber[objectids.ObjectID](3))
	var turnID objectids.ObjectID
	f.scan(&turnID, `INSERT INTO p_00000000000040008000000000000001.monitoring_turn_results (run_id, conversation_id, conversation_uuid, question_group_uuid,
  response_group_uuid, text_digest, answering_version_id, label, status, score, rationale)
VALUES ($1, '00000000-0000-0000-0000-000000000001', gen_random_uuid(), gen_random_uuid(), gen_random_uuid(), decode(repeat('ab', 32), 'hex'), '00000000-0000-0000-0000-000000000009', 'User 1', 'ok', 80, $2) RETURNING id`, row, text)

	detail, err := watch.RunDetail(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), objectids.ApplicationIDFromTestNumber(3), row)
	if err != nil || len(detail.Turns) != 1 || !detail.Turns[0].HasText || detail.Turns[0].Label != "User 1" {
		t.Fatalf("detail = %+v err = %v", detail, err)
	}
	if fmt.Sprintf("%+v", detail) != strings.ReplaceAll(fmt.Sprintf("%+v", detail), text, "") {
		t.Fatalf("the figures carry the text: %+v", detail)
	}
	got, err := watch.TurnText(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), objectids.ApplicationIDFromTestNumber(3), row, turnID, objectids.V4FromTestNumber[objectids.ObjectID](3))
	if err != nil || got.Rationale != text {
		t.Fatalf("text = %+v err = %v", got, err)
	}
	for name, call := range map[string]func() error{
		"another agent's run": func() error {
			_, err := watch.RunDetail(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), objectids.ApplicationIDFromTestNumber(4), row)
			return err
		},
		"another agent's turn": func() error {
			_, err := watch.TurnText(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), objectids.ApplicationIDFromTestNumber(4), row, turnID, objectids.V4FromTestNumber[objectids.ObjectID](3))
			return err
		},
		"another project": func() error {
			_, err := watch.RunDetail(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](2), objectids.ApplicationIDFromTestNumber(3), row)
			return err
		},
		"another project's turn": func() error {
			_, err := watch.TurnText(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](2), objectids.ApplicationIDFromTestNumber(3), row, turnID, objectids.V4FromTestNumber[objectids.ObjectID](3))
			return err
		},
		"a turn of another run": func() error {
			_, err := watch.TurnText(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), objectids.ApplicationIDFromTestNumber(3), objectids.ObjectIDFromTestNumber(99), turnID, objectids.V4FromTestNumber[objectids.ObjectID](3))
			return err
		},
	} {
		if err := call(); !errors.Is(err, agentmonitoring.ErrRunNotFound) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	// A consent that was withdrawn and granted again is a new consent: the text
	// of a run made under the old one is not served, whatever the sweeper has
	// done yet.
	if _, err := watch.TurnText(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), objectids.ApplicationIDFromTestNumber(3), row, turnID, objectids.V4FromTestNumber[objectids.ObjectID](4)); !errors.Is(err, agentmonitoring.ErrRunNotFound) {
		t.Fatalf("the text of a run under an earlier consent was served: err = %v", err)
	}
	// Erased text reads as nothing.
	f.exec(`UPDATE p_00000000000040008000000000000001.monitoring_turn_results SET rationale = NULL, rationale_erased_at = now()`)
	if got, err := watch.TurnText(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), objectids.ApplicationIDFromTestNumber(3), row, turnID, objectids.V4FromTestNumber[objectids.ObjectID](3)); err != nil || got.Rationale != "" {
		t.Fatalf("erased text = %+v err = %v", got, err)
	}
	if detail, _ := watch.RunDetail(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), objectids.ApplicationIDFromTestNumber(3), row); detail.Turns[0].HasText {
		t.Fatal("an erased turn still says it has text")
	}
}

// A result whose source turn was deleted while the run was judging is stored
// without its rationale: the delete that erased the text of the stored results
// could not see it. A turn that is still there keeps its text.
func TestAResultForATurnDeletedMidRunIsStoredWithoutItsText(t *testing.T) {
	f := newMonitoringFixture(t)
	f.legacyTables()
	runs, err := NewMonitoringRunStore(f.pool, newWatchStore(t, f))
	if err != nil {
		t.Fatal(err)
	}
	row, err := runs.StartLive(t.Context(), agentmonitoring.NewLiveRun{ProjectID: objectids.V4FromTestNumber[objectids.ProjectID](1), ApplicationID: objectids.ApplicationIDFromTestNumber(3), VersionID: objectids.ApplicationVersionIDFromTestNumber(9), Mode: "live", Trigger: "on_demand"})
	if err != nil {
		t.Fatal(err)
	}
	conversations := NewConversationsRepo(f.pool)
	var results []agentmonitoring.TurnResult
	var ids []objectids.ConversationID
	for i := 0; i < 2; i++ {
		conversation := f.conversation(7, "elitea")
		question, response := f.turn(monitoringTurn{conversation: conversation, user: 7, version: 9, agoMinutes: 5, question: "Q", answer: "A"})
		var cUUID, qUUID, rUUID string
		f.scan(&cUUID, `SELECT id::text FROM p_00000000000040008000000000000001.chat_conversations WHERE id = $1`, conversation)
		f.scan(&qUUID, `SELECT id::text FROM p_00000000000040008000000000000001.chat_message_group WHERE id = $1`, question)
		f.scan(&rUUID, `SELECT id::text FROM p_00000000000040008000000000000001.chat_message_group WHERE id = $1`, response)
		score := 80.0
		results = append(results, agentmonitoring.TurnResult{
			ConversationID: conversation, ConversationUUID: cUUID, QuestionGroupUUID: qUUID, ResponseGroupUUID: rUUID,
			Digest: digestsNow(t, f.pool, "p_00000000000040008000000000000001", qUUID, rUUID), AnsweringVersionID: objectids.ApplicationVersionIDFromTestNumber(9), Label: "User 1", Status: agentmonitoring.StatusOK, Score: &score,
			DimensionScores: map[string]float64{evalID(5): 80}, Rationale: "The answer named a person.",
		})
		ids = append(ids, conversation)
	}
	// The first conversation is deleted by its owner while the run judges.
	if _, err := conversations.Delete(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1).String(), ids[0].String()); err != nil {
		t.Fatal(err)
	}
	if err := runs.AddResults(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), row, results); err != nil {
		t.Fatal(err)
	}
	var kept, erased, total int
	f.scan(&kept, `SELECT count(*) FROM p_00000000000040008000000000000001.monitoring_turn_results WHERE rationale IS NOT NULL`)
	f.scan(&erased, `SELECT count(*) FROM p_00000000000040008000000000000001.monitoring_turn_results WHERE rationale IS NULL AND rationale_erased_at IS NOT NULL AND score = 80`)
	f.scan(&total, `SELECT count(*) FROM p_00000000000040008000000000000001.monitoring_turn_results`)
	if total != 2 || kept != 1 || erased != 1 {
		t.Fatalf("results %d, with text %d, erased with their score kept %d", total, kept, erased)
	}
}

// A run whose server died holds its agent's one running slot until it is ended.
// A start sees it as abandoned after the time, ends it errored with what it
// judged still counted, and leaves a younger run and a Live run alone.
func TestAnAbandonedRunIsEndedAndItsAgentCanRunAgain(t *testing.T) {
	f := newMonitoringFixture(t)
	f.legacyTables()
	runs, err := NewMonitoringRunStore(f.pool, newWatchStore(t, f))
	if err != nil {
		t.Fatal(err)
	}
	started, err := runs.StartRun(t.Context(), agentmonitoring.NewRun{
		ProjectID: objectids.V4FromTestNumber[objectids.ProjectID](1), ApplicationID: objectids.ApplicationIDFromTestNumber(3), VersionID: objectids.ApplicationVersionIDFromTestNumber(9), Mode: "history", Trigger: "on_demand", ConsentID: objectids.V4FromTestNumber[objectids.ObjectID](3), Actor: objectids.UserIDFromTestNumber(7),
		Want: 50, DailyCap: 500, Day: time.Now().UTC().Truncate(24 * time.Hour), Min: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.exec(`INSERT INTO p_00000000000040008000000000000001.monitoring_turn_results (run_id, conversation_id, conversation_uuid, question_group_uuid,
  response_group_uuid, text_digest, answering_version_id, label, status, score)
VALUES ($1, '00000000-0000-0000-0000-000000000001', gen_random_uuid(), gen_random_uuid(), gen_random_uuid(), decode(repeat('ab', 32), 'hex'), '00000000-0000-0000-0000-000000000009', 'User 1', 'ok', 80)`, started.ID)
	if _, err := runs.StartRun(t.Context(), agentmonitoring.NewRun{
		ProjectID: objectids.V4FromTestNumber[objectids.ProjectID](1), ApplicationID: objectids.ApplicationIDFromTestNumber(3), VersionID: objectids.ApplicationVersionIDFromTestNumber(9), Mode: "history", Trigger: "on_demand", Want: 50, DailyCap: 500,
		Day: time.Now().UTC().Truncate(24 * time.Hour), Min: 3,
	}); !errors.Is(err, agentmonitoring.ErrRunInProgress) {
		t.Fatalf("a second start while one runs: %v", err)
	}
	// A run that is young enough is left alone.
	if n, err := runs.SettleAbandoned(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), time.Now().Add(-agentmonitoring.AbandonedAfter)); err != nil || n != 0 {
		t.Fatalf("a run that just started was settled: %d err = %v", n, err)
	}
	f.exec(`UPDATE p_00000000000040008000000000000001.monitoring_runs SET started_at = now() - interval '4 hours' WHERE id = $1`, started.ID)
	if n, err := runs.SettleAbandoned(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), time.Now().Add(-agentmonitoring.AbandonedAfter)); err != nil || n != 1 {
		t.Fatalf("the abandoned run: %d err = %v", n, err)
	}
	var status, code string
	var judged int
	f.scan(&status, `SELECT status FROM p_00000000000040008000000000000001.monitoring_runs WHERE id = $1`, started.ID)
	f.scan(&code, `SELECT error_code FROM p_00000000000040008000000000000001.monitoring_runs WHERE id = $1`, started.ID)
	f.scan(&judged, `SELECT judged_count FROM p_00000000000040008000000000000001.monitoring_runs WHERE id = $1`, started.ID)
	if status != "errored" || code != agentmonitoring.ErrorRunAbandoned || judged != 1 {
		t.Fatalf("status %q code %q judged %d", status, code, judged)
	}
	// The five-minute interval of Run now is its own rule: age the run past it.
	f.exec(`UPDATE p_00000000000040008000000000000001.monitoring_runs SET created_at = now() - interval '4 hours' WHERE id = $1`, started.ID)
	if _, err := runs.StartRun(t.Context(), agentmonitoring.NewRun{
		ProjectID: objectids.V4FromTestNumber[objectids.ProjectID](1), ApplicationID: objectids.ApplicationIDFromTestNumber(3), VersionID: objectids.ApplicationVersionIDFromTestNumber(9), Mode: "history", Trigger: "on_demand", Want: 50, DailyCap: 500,
		Day: time.Now().UTC().Truncate(24 * time.Hour), Min: 3,
	}); err != nil {
		t.Fatalf("the agent could not run again: %v", err)
	}
}

// A day with less room left than a run needs is the day's cap, not a run of too
// few turns to count.
func TestLessRoomThanMinTurnsIsTheDailyCap(t *testing.T) {
	f := newMonitoringFixture(t)
	f.legacyTables()
	runs, err := NewMonitoringRunStore(f.pool, newWatchStore(t, f))
	if err != nil {
		t.Fatal(err)
	}
	day := time.Now().UTC().Truncate(24 * time.Hour)
	if _, err := runs.StartRun(t.Context(), agentmonitoring.NewRun{ProjectID: objectids.V4FromTestNumber[objectids.ProjectID](1), ApplicationID: objectids.ApplicationIDFromTestNumber(4), VersionID: objectids.ApplicationVersionIDFromTestNumber(9), Mode: "history", Trigger: "on_demand", Want: 48, DailyCap: 50, Day: day, Min: 3}); err != nil {
		t.Fatal(err)
	}
	if _, err := runs.StartRun(t.Context(), agentmonitoring.NewRun{ProjectID: objectids.V4FromTestNumber[objectids.ProjectID](1), ApplicationID: objectids.ApplicationIDFromTestNumber(3), VersionID: objectids.ApplicationVersionIDFromTestNumber(9), Mode: "history", Trigger: "on_demand", Want: 48, DailyCap: 50, Day: day, Min: 3}); !errors.Is(err, agentmonitoring.ErrDailyCap) {
		t.Fatalf("two turns of room with min 3: err = %v", err)
	}
}

// A Run now within five minutes of any run of the agent is refused by the
// database, whatever the mode of the earlier run (history, Live, a Hybrid
// fallback), and two servers that press at the same moment make one run. A
// scheduled run is not held back by it.
func TestRunNowHasAMinimumIntervalThatTheDatabaseKeeps(t *testing.T) {
	f := newMonitoringFixture(t)
	f.legacyTables()
	runs, err := NewMonitoringRunStore(f.pool, newWatchStore(t, f))
	if err != nil {
		t.Fatal(err)
	}
	day := time.Now().UTC().Truncate(24 * time.Hour)
	history := func(trigger string) error {
		_, err := runs.StartRun(t.Context(), agentmonitoring.NewRun{
			ProjectID: objectids.V4FromTestNumber[objectids.ProjectID](1), ApplicationID: objectids.ApplicationIDFromTestNumber(3), VersionID: objectids.ApplicationVersionIDFromTestNumber(9), Mode: "history", Trigger: trigger, Actor: objectids.UserIDFromTestNumber(7), Want: 10, DailyCap: 500, Day: day,
		})
		return err
	}
	live := func(mode, trigger string) error {
		_, err := runs.StartLive(t.Context(), agentmonitoring.NewLiveRun{ProjectID: objectids.V4FromTestNumber[objectids.ProjectID](1), ApplicationID: objectids.ApplicationIDFromTestNumber(3), VersionID: objectids.ApplicationVersionIDFromTestNumber(9), Mode: mode, Trigger: trigger, Actor: objectids.UserIDFromTestNumber(7)})
		return err
	}
	finish := func() {
		f.exec(`UPDATE p_00000000000040008000000000000001.monitoring_runs SET status = 'finished', finished_at = now() WHERE status = 'running'`)
	}
	refusal := func() error {
		return runs.watch.RunNowRefusal(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), objectids.ApplicationIDFromTestNumber(3))
	}

	if err := refusal(); err != nil {
		t.Fatalf("an agent never run: %v", err)
	}
	// A scheduled history run, then a Run now straight after: too soon, in every mode.
	if err := history("scheduled"); err != nil {
		t.Fatal(err)
	}
	if err := refusal(); !errors.Is(err, agentmonitoring.ErrRunInProgress) {
		t.Fatalf("a running run: %v", err)
	}
	finish()
	for name, try := range map[string]func() error{
		"history now": func() error { return history("on_demand") },
		"live now":    func() error { return live("live", "on_demand") },
		"hybrid now":  func() error { return live("hybrid", "on_demand") },
	} {
		if err := try(); !errors.Is(err, agentmonitoring.ErrRunTooSoon) {
			t.Errorf("%s straight after a run: %v", name, err)
		}
	}
	if err := refusal(); !errors.Is(err, agentmonitoring.ErrRunTooSoon) {
		t.Fatalf("the pre-check after a run: %v", err)
	}
	// A scheduled run is not held back; a Live run counts for the next Run now.
	if err := live("live", "scheduled"); err != nil {
		t.Fatalf("a scheduled live run: %v", err)
	}
	finish()
	f.exec(`UPDATE p_00000000000040008000000000000001.monitoring_runs SET created_at = now() - interval '6 minutes'`)
	if err := refusal(); err != nil {
		t.Fatalf("six minutes on: %v", err)
	}
	// A Hybrid fallback run is a run: it holds the next Run now off.
	if err := live("hybrid", "on_demand"); err != nil {
		t.Fatalf("a run now six minutes on: %v", err)
	}
	finish()
	if err := history("on_demand"); !errors.Is(err, agentmonitoring.ErrRunTooSoon) {
		t.Fatalf("after a fallback run: %v", err)
	}
	// Two presses at the same moment, a long time after: one run.
	f.exec(`UPDATE p_00000000000040008000000000000001.monitoring_runs SET created_at = now() - interval '1 hour'`)
	for round := range 15 {
		f.exec(`UPDATE p_00000000000040008000000000000001.monitoring_runs SET created_at = now() - interval '1 hour', status = 'finished'`)
		var wg sync.WaitGroup
		var mu sync.Mutex
		made := 0
		gate := make(chan struct{})
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-gate
				if err := history("on_demand"); err == nil {
					mu.Lock()
					made++
					mu.Unlock()
				} else if !errors.Is(err, agentmonitoring.ErrRunTooSoon) && !errors.Is(err, agentmonitoring.ErrRunInProgress) {
					t.Error(err)
				}
			}()
		}
		close(gate)
		wg.Wait()
		if made != 1 {
			t.Fatalf("round %d: %d runs were made by 4 presses", round, made)
		}
	}
}
