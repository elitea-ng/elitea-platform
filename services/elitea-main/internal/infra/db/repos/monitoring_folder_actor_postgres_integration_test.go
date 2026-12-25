package repos

// A scheduled check acts for a person, and that person must still be able to
// open the agent's folder when each run starts (ADR-0040 A1.8, issue 4131).
// The folder rule is the platform's own (foldervisibility). Requires
// ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agentmonitoring"
)

type fixedPlanner struct{}

func (fixedPlanner) Plan(context.Context, objectids.ProjectID, objectids.ApplicationID) (agentmonitoring.Plan, error) {
	return agentmonitoring.Plan{VersionID: objectids.ApplicationVersionIDFromTestNumber(9), Dimensions: monitoringRunRequest(agentmonitoring.TriggerScheduled).Dimensions}, nil
}

func (fixedPlanner) LastRun(context.Context, objectids.ProjectID, objectids.ApplicationID, string) (*agentmonitoring.LastRun, error) {
	return nil, nil
}

func TestAScheduledRunActsForAPersonWhoCanStillOpenTheFolderOrEndsWithTheReason(t *testing.T) {
	f := newMonitoringFixture(t)
	f.legacyTables()
	f.exec(`INSERT INTO p_00000000000040008000000000000001.applications (id, name, owner_id, created_at, updated_at) VALUES ('00000000-0000-0000-0000-000000000003', 'Triage', '00000000-0000-4000-8000-000000000001', (now() AT TIME ZONE 'utc'), (now() AT TIME ZONE 'utc')) ON CONFLICT (id) DO NOTHING`)
	f.seedEligible(func(i int) string { return "An answer " + string(rune('a'+i)) })
	grantedBeforeTheTurns(f)
	judge := &promptJudge{}
	runner, watch, runs := runnerOverDatabase(t, f, judge, 500)
	caps := agentmonitoring.DefaultCaps()
	caps.MinTurns = 3
	gate, err := agentmonitoring.NewGate(&fixedSettings{settings: agentmonitoring.PlatformSettings{
		Enabled: true, EnabledSince: time.Now().Add(-48 * time.Hour), Caps: caps, ReevaluateDays: 1,
	}}, watch)
	if err != nil {
		t.Fatal(err)
	}
	scheduler, err := agentmonitoring.NewScheduler(gate, watch, fixedPlanner{}, runner,
		func(context.Context, objectids.ProjectID, objectids.UserID) (bool, error) { return true, nil }, watch.HiddenAgents, runs.SetReason, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Person 8 saved the list first and person 7 last: 7 is the actor of the
	// project's agents, 8 the next person by the same rule.
	f.applications("p_00000000000040008000000000000001", 4)
	for _, save := range []struct {
		app int64
		by  objectids.UserID
	}{{3, objectids.UserIDFromTestNumber(8)}, {4, objectids.UserIDFromTestNumber(7)}} {
		if _, _, err := watch.SaveAgent(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), objectids.ApplicationIDFromTestNumber(uint64(save.app)), agentmonitoring.ModeHistory, save.by, 25); err != nil {
			t.Fatal(err)
		}
	}
	targets, err := watch.Targets(t.Context())
	if err != nil || len(targets) != 2 || targets[0].Actor != objectids.UserIDFromTestNumber(7) || len(targets[0].Fallbacks) != 1 || targets[0].Fallbacks[0] != objectids.UserIDFromTestNumber(8) {
		t.Fatalf("targets = %+v err = %v", targets, err)
	}

	// A folder denies person 7 the agent after the roster was read.
	f.foldersDenying(7, 3)
	if _, err := scheduler.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	var createdBy objectids.UserID
	f.scan(&createdBy, `SELECT created_by FROM p_00000000000040008000000000000001.monitoring_runs WHERE application_id = '00000000-0000-0000-0000-000000000003' ORDER BY id DESC LIMIT 1`)
	if createdBy != objectids.UserIDFromTestNumber(8) || len(judge.billing) == 0 {
		t.Fatalf("the run acted for %s with %d judge calls, want person 8", createdBy, len(judge.billing))
	}
	for _, billing := range judge.billing {
		if billing.Actor != objectids.UserIDFromTestNumber(8) {
			t.Fatalf("a judge call was charged to %s", billing.Actor)
		}
	}

	// The folder denies person 8 too: nobody can be charged, nothing is read,
	// and the agent's row says why.
	f.exec(`INSERT INTO p_00000000000040008000000000000001.folder_access_overrides (id, folder_id, user_id, access_level) VALUES (92, 91, '00000000-0000-0000-0000-000000000008', 'no_access')`)
	runsBefore, callsBefore := 0, len(judge.prompts)
	f.scan(&runsBefore, `SELECT count(*) FROM p_00000000000040008000000000000001.monitoring_runs WHERE application_id = '00000000-0000-0000-0000-000000000003'`)
	if _, err := scheduler.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	var runsAfter int
	var reason string
	f.scan(&runsAfter, `SELECT count(*) FROM p_00000000000040008000000000000001.monitoring_runs WHERE application_id = '00000000-0000-0000-0000-000000000003'`)
	f.scan(&reason, `SELECT not_evaluated_reason FROM elitea_lifecycle.monitored_agents WHERE tenant_project_id = '00000000-0000-4000-8000-000000000001' AND application_id = '00000000-0000-0000-0000-000000000003'`)
	if runsAfter != runsBefore || len(judge.prompts) != callsBefore || reason != agentmonitoring.ReasonActorLostAccess {
		t.Fatalf("runs %d -> %d, judge calls %d -> %d, reason %q", runsBefore, runsAfter, callsBefore, len(judge.prompts), reason)
	}
}

// The folder rule is asked once for the project, whatever the number of agents.
func TestHiddenAgentsAnswersForTheWholeProjectAndOnlyWhereAFolderDenies(t *testing.T) {
	f := newMonitoringFixture(t)
	watch := newWatchStore(t, f)
	f.applications("p_00000000000040008000000000000001", 401, 402, 403)
	for _, id := range []int64{401, 402, 403} {
		if _, _, err := watch.SaveAgent(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), objectids.ApplicationIDFromTestNumber(uint64(id)), agentmonitoring.ModeLive, objectids.UserIDFromTestNumber(7), 25); err != nil {
			t.Fatal(err)
		}
	}
	// No folder tables: nothing is hidden.
	if hidden, err := watch.HiddenAgents(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), objectids.UserIDFromTestNumber(8)); err != nil || len(hidden) != 0 {
		t.Fatalf("without a folder projection: %v err = %v", hidden, err)
	}
	f.foldersDenying(8, 402)
	hidden, err := watch.HiddenAgents(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), objectids.UserIDFromTestNumber(8))
	if err != nil || len(hidden) != 1 || !hidden[objectids.ApplicationIDFromTestNumber(402)] {
		t.Fatalf("person 8: %v err = %v", hidden, err)
	}
	if other, err := watch.HiddenAgents(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), objectids.UserIDFromTestNumber(7)); err != nil || len(other) != 0 {
		t.Fatalf("person 7 is denied nothing: %v err = %v", other, err)
	}
}
