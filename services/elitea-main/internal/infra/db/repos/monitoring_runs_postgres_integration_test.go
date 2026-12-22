package repos

// The monitoring run over a real migrated database (ADR-0040 Amendment 1,
// issue 4131): the real turn reader, the real consent record and the real run
// store. Requires ELITEA_TEST_DATABASE_URL; every test skips without it.

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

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
	runner, err := agentmonitoring.NewRunner(gate, runs, judge)
	if err != nil {
		t.Fatal(err)
	}
	return runner, watch, runs
}

func monitoringRunRequest(trigger string) agentmonitoring.RunRequest {
	return agentmonitoring.RunRequest{
		ProjectID: 1, ApplicationID: 3, VersionID: 9, Mode: agentmonitoring.ModeHistory, Trigger: trigger, Actor: 7,
		Dimensions: []agentmonitoring.RunDimension{{Dimension: agentmonitoring.Dimension{ID: 5, Name: "Helpful", Rubric: "r"}, Target: 70}},
	}
}

// Without the project's consent a run reads nothing and writes no run, whatever
// started it; with it the judge sees masked text, the project is billed, and
// neither the run rows nor the results hold a value the masker removes.
func TestMonitoringRunReadsOnlyUnderConsentAndStoresNoRawValue(t *testing.T) {
	f := newMonitoringFixture(t)
	f.legacyTables()
	f.exec(`INSERT INTO p_1.applications (id, name) VALUES (3, 'Triage') ON CONFLICT (id) DO NOTHING`)
	f.seedEligible(func(i int) string {
		return fmt.Sprintf("Write to maria.s%d@acme-corp.io or call +1 415 555 01%02d. Key ghp_abcdefghijklmnopqrstuvwxyz012345678%d", i, i, i)
	})
	judge := &promptJudge{}
	runner, watch, _ := runnerOverDatabase(t, f, judge, 500)
	if _, _, err := watch.SaveAgent(t.Context(), 1, 3, agentmonitoring.ModeHistory, 7, 25); err != nil {
		t.Fatal(err)
	}

	count := func(table string) int {
		var n int
		f.scan(&n, `SELECT count(*) FROM p_1.`+table)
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
	f.scan(&reason, `SELECT not_evaluated_reason FROM elitea_lifecycle.monitored_agents WHERE tenant_project_id = 1 AND application_id = 3`)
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
		if judge.billing[i] != (agentmonitoring.Billing{ProjectID: 1, Actor: 7}) {
			t.Fatalf("call %d billed %+v", i, judge.billing[i])
		}
	}
	var dump string
	f.scan(&dump, `SELECT coalesce(string_agg(row_to_json(r)::text, ' '), '') FROM p_1.monitoring_runs r`)
	var results string
	f.scan(&results, `SELECT coalesce(string_agg(row_to_json(r)::text, ' '), '') FROM p_1.monitoring_turn_results r`)
	for _, text := range []string{dump, results} {
		for _, seed := range []string{"acme-corp.io", "555 01", "ghp_", "Write to", "abcdefghijkl"} {
			if strings.Contains(text, seed) {
				t.Fatalf("a stored row holds %q: %s", seed, text)
			}
		}
	}
	var status, outcome string
	var judgedCount int
	f.scan(&status, `SELECT status FROM p_1.monitoring_runs`)
	f.scan(&outcome, `SELECT outcome FROM p_1.monitoring_runs`)
	f.scan(&judgedCount, `SELECT judged_count FROM p_1.monitoring_runs`)
	if status != "finished" || outcome != "passed" || judgedCount != 4 || count("monitoring_turn_results") != 4 {
		t.Fatalf("run row: %s %s judged %d, results %d", status, outcome, judgedCount, count("monitoring_turn_results"))
	}

	// Withdrawn: the next run reads nothing, on either path, and writes no row.
	if _, _, err := watch.AppendConsent(t.Context(), 1, "revoked", 7, ""); err != nil {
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
	f.exec(`INSERT INTO p_1.applications (id, name) VALUES (3, 'Triage') ON CONFLICT (id) DO NOTHING`)
	f.seedEligible(func(i int) string { return fmt.Sprintf("A%d", i) })
	judge := &promptJudge{}
	runner, watch, runs := runnerOverDatabase(t, f, judge, 50)
	if _, _, err := watch.SaveAgent(t.Context(), 1, 3, agentmonitoring.ModeHistory, 7, 25); err != nil {
		t.Fatal(err)
	}
	grantedBeforeTheTurns(f)
	// The project already judged 47 turns today, in another agent's run.
	f.exec(`INSERT INTO p_1.monitoring_runs (application_id, application_version_id, mode, status, judged_count, finished_at)
VALUES (4, 9, 'history', 'finished', 47, now())`)
	second, err := runner.Run(t.Context(), monitoringRunRequest(agentmonitoring.TriggerScheduled))
	if err != nil || second.Judged != 3 || second.Status != agentmonitoring.RunFinished || len(judge.prompts) != 3 {
		t.Fatalf("three turns of room: %+v err = %v judge calls = %d", second, err, len(judge.prompts))
	}
	third, err := runner.Run(t.Context(), monitoringRunRequest(agentmonitoring.TriggerScheduled))
	if err != nil || third.NotEvaluated != agentmonitoring.ReasonDailyCap || len(judge.prompts) != 3 {
		t.Fatalf("at the cap: %+v err = %v judge calls = %d", third, err, len(judge.prompts))
	}
	judged, err := runs.JudgedSince(t.Context(), 1, time.Now().UTC().Truncate(24*time.Hour))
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
	f.exec(`DROP TABLE p_1.monitoring_runs CASCADE`)
	n, err := runs.JudgedSince(t.Context(), 1, time.Now())
	if err != nil || n != 0 {
		t.Fatalf("judged = %d err = %v", n, err)
	}
	previous, err := runs.PreviousHeadline(t.Context(), 1, 3, "history")
	if err != nil || previous != nil {
		t.Fatalf("previous = %v err = %v", previous, err)
	}
}

// grantedBeforeTheTurns records a consent given an hour ago: a turn written
// before the consent is never read, so a fixture whose turns are minutes old
// needs a consent older than them.
func grantedBeforeTheTurns(f *monitoringFixture) {
	f.exec(`INSERT INTO elitea_lifecycle.monitoring_consents (tenant_project_id, state, decided_by, decided_at)
VALUES (1, 'granted', 7, now() - interval '1 hour')`)
}
