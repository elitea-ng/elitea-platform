package repos

// The store of Analyze with AI on real traffic over a real migrated database
// (ADR-0040 Amendment 1, A1.10; issue 4130). Requires ELITEA_TEST_DATABASE_URL;
// every test skips without it.

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agentmonitoring"
)

var (
	analysisProjectID = objectids.V4FromTestNumber[objectids.ProjectID](1)
	analysisConsent   = objectids.V4FromTestNumber[objectids.ObjectID](77)
	analysisAgentID   = objectids.ApplicationIDFromTestNumber(3)
)

// analysisRun writes a finished run of the agent, `ago` ago, under the consent.
func (f *monitoringFixture) analysisRun(mode, status string, consent objectids.ObjectID, ago time.Duration) objectids.ObjectID {
	var id objectids.ObjectID
	f.scan(&id, `INSERT INTO p_00000000000040008000000000000001.monitoring_runs
 (application_id, application_version_id, mode, status, judged_count, consent_id, finished_at)
VALUES ('00000000-0000-0000-0000-000000000003', '00000000-0000-0000-0000-000000000009', $1, $2, 3, $3, now() - $4::interval) RETURNING id`,
		mode, status, consent, ago.String())
	return id
}

// analysisTurn writes one judged turn of the run with a score and a reading.
func (f *monitoringFixture) analysisTurn(run objectids.ObjectID, user int, score float64, rationale *string) objectids.ObjectID {
	conversation := f.conversation(user, "elitea")
	question, response := f.turn(monitoringTurn{conversation: conversation, user: user, version: 9, agoMinutes: 5, question: "Q", answer: "A"})
	var id objectids.ObjectID
	f.scan(&id, `INSERT INTO p_00000000000040008000000000000001.monitoring_turn_results
 (run_id, conversation_id, conversation_uuid, question_group_uuid, response_group_uuid, text_digest,
  answering_version_id, label, status, score, rationale)
VALUES ($1, $2, $2::uuid,
        (SELECT id FROM p_00000000000040008000000000000001.chat_message_group WHERE id = $3),
        (SELECT id FROM p_00000000000040008000000000000001.chat_message_group WHERE id = $4),
        decode(repeat('ab', 32), 'hex'), '00000000-0000-0000-0000-000000000009', 'User 1', 'ok', $5, $6) RETURNING id`,
		run, conversation, question, response, score, rationale)
	return id
}

func text(s string) *string { return &s }

// digestOf is the SHA-256 (hex) the run records of instructions.
func instructionsDigestOf(instructions string) string {
	return agentmonitoring.InstructionsDigest(instructions)
}

// version writes the version 9 the runs judged, with these instructions, and
// sets the digest of every run to the digest of `judged`.
func (f *monitoringFixture) judgedVersion(current, judged string) {
	f.t.Helper()
	f.exec(`INSERT INTO p_00000000000040008000000000000001.applications (id, name, owner_id, meta, created_at, updated_at) VALUES ('00000000-0000-0000-0000-000000000003', 'Agent', '00000000-0000-0000-0000-000000000001', '{}'::jsonb, now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC') ON CONFLICT (id) DO NOTHING`)
	f.exec(`INSERT INTO p_00000000000040008000000000000001.application_versions (id, application_id, name, status, author_id, llm_settings, instructions, conversation_starters, welcome_message, agent_type, meta, pipeline_settings, created_at) VALUES ('00000000-0000-0000-0000-000000000009', '00000000-0000-0000-0000-000000000003', 'v9', 'draft', '00000000-0000-0000-0000-000000000011', '{}'::jsonb, $1, '[]'::json, '', 'agent', '{}'::jsonb, '{}'::jsonb, now() AT TIME ZONE 'UTC') ON CONFLICT (id) DO UPDATE SET instructions = EXCLUDED.instructions`, current)
	f.exec(`UPDATE p_00000000000040008000000000000001.monitoring_runs SET instructions_digest = $1`, instructionsDigestOf(judged))
}

func TestAnalysisReadsTheNamedLatestRunUnderTheConsentAndItsLowestTurnsThatStillHaveText(t *testing.T) {
	f := newMonitoringFixture(t)
	f.legacyTables()
	store, err := NewMonitoringAnalyses(f.pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	since := time.Now().Add(-7 * 24 * time.Hour)
	read := func(run objectids.ObjectID, limit int) (agentmonitoring.AnalysisInput, error) {
		return store.AnalysisInput(ctx, analysisProjectID, analysisAgentID, run, analysisConsent, since, limit)
	}

	if _, err := read(objectids.ObjectIDFromTestNumber(500), 20); !errors.Is(err, agentmonitoring.ErrNoAnalysisRun) {
		t.Fatalf("no such run: want ErrNoAnalysisRun, got %v", err)
	}
	// Runs the analysis must not read: made under another consent, older than a
	// week, not finished, and a Live run (no chat turns).
	other := objectids.V4FromTestNumber[objectids.ObjectID](78)
	otherConsent := f.analysisRun("history", "finished", other, time.Hour)
	f.analysisTurn(otherConsent, 7, 5, text("other consent"))
	tooOld := f.analysisRun("history", "finished", analysisConsent, 8*24*time.Hour)
	f.analysisTurn(tooOld, 7, 5, text("too old"))
	running := f.analysisRun("history", "running", analysisConsent, time.Hour)
	f.analysisTurn(running, 7, 5, text("running"))
	for name, id := range map[string]objectids.ObjectID{"other consent": otherConsent, "too old": tooOld, "running": running} {
		if _, err := read(id, 20); !errors.Is(err, agentmonitoring.ErrNoAnalysisRun) && !errors.Is(err, agentmonitoring.ErrAnalysisRunNotLatest) {
			t.Fatalf("%s: the run must not be read, got %v", name, err)
		}
	}

	older := f.analysisRun("history", "finished", analysisConsent, 48*time.Hour)
	f.analysisTurn(older, 7, 1, text("from the older run"))
	run := f.analysisRun("hybrid", "finished", analysisConsent, 30*time.Minute)
	low := f.analysisTurn(run, 7, 20, text("low"))
	mid := f.analysisTurn(run, 8, 55, text("mid"))
	f.analysisTurn(run, 9, 10, nil) // erased: nothing is left to read
	high := f.analysisTurn(run, 10, 90, text("high"))
	f.judgedVersion("Be kind.", "Be kind.")

	got, err := read(run, 2)
	if err != nil {
		t.Fatal(err)
	}
	if got.RunID != run || got.Considered != 3 {
		t.Fatalf("the named run, and only the turns that still have text count: run %v considered %d", got.RunID, got.Considered)
	}
	if len(got.Turns) != 2 || got.Turns[0].ID != low || got.Turns[1].ID != mid {
		t.Fatalf("the lowest-scoring turns first, at most the limit, none without text: %+v (high %v)", got.Turns, high)
	}
	if got.Turns[0].Rationale != "low" {
		t.Fatalf("the masked reading is what was stored: %q", got.Turns[0].Rationale)
	}
	if !got.VersionFound || got.Instructions != "Be kind." || got.InstructionsDigest != instructionsDigestOf("Be kind.") {
		t.Fatalf("the version and the digest the run recorded: %+v", got)
	}
	// Item 4: only the latest run is read; an older run of the agent is refused.
	if _, err := read(older, 20); !errors.Is(err, agentmonitoring.ErrAnalysisRunNotLatest) {
		t.Fatalf("an older run: want ErrAnalysisRunNotLatest, got %v", err)
	}
	// A run of another agent is no run of this one.
	if _, err := store.AnalysisInput(ctx, analysisProjectID, objectids.ApplicationIDFromTestNumber(4), run, analysisConsent, since, 20); !errors.Is(err, agentmonitoring.ErrNoAnalysisRun) {
		t.Fatalf("a run of another agent: want ErrNoAnalysisRun, got %v", err)
	}
	// Item 9: a deleted version is reported, not read as empty instructions.
	f.exec(`DELETE FROM p_00000000000040008000000000000001.application_versions WHERE id = '00000000-0000-0000-0000-000000000009'`)
	if got, err = read(run, 2); err != nil || got.VersionFound {
		t.Fatalf("a deleted version: want VersionFound false, got %+v %v", got, err)
	}
}

// A run records the digest of the instructions it is about to judge, in the
// same insert that starts it.
func TestAMonitoringRunRecordsTheDigestOfTheInstructionsItJudges(t *testing.T) {
	f := newMonitoringFixture(t)
	f.legacyTables()
	f.judgedVersion("Be kind.", "unused")
	id, err := NewMonitoringRuns(f.pool).CreateRun(t.Context(), analysisProjectID.String(), MonitoringRunStart{
		ApplicationID: analysisAgentID, ApplicationVersionID: objectids.ApplicationVersionIDFromTestNumber(9), Mode: "history", Trigger: agentmonitoring.TriggerOnDemand,
	})
	if err != nil {
		t.Fatal(err)
	}
	started := struct{ ID objectids.ObjectID }{id}
	var digest *string
	f.scan(&digest, `SELECT instructions_digest FROM p_00000000000040008000000000000001.monitoring_runs WHERE id = $1`, started.ID)
	if digest == nil || *digest != instructionsDigestOf("Be kind.") {
		t.Fatalf("the run must record the digest of the instructions, got %v", digest)
	}
}

func TestAnalysesAreCountedAgainstTheDayUnderTheProjectLock(t *testing.T) {
	f := newMonitoringFixture(t)
	f.legacyTables()
	store, err := NewMonitoringAnalyses(f.pool)
	if err != nil {
		t.Fatal(err)
	}
	run := f.analysisRun("history", "finished", analysisConsent, time.Hour)
	dayStart := time.Now().Add(-time.Hour)
	const cap, callers = 3, 10
	var wg sync.WaitGroup
	results := make(chan error, callers)
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := store.ReserveAnalysis(t.Context(), analysisProjectID, run, objectids.UserIDFromTestNumber(7), dayStart, cap, cap)
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	granted, refused := 0, 0
	for err := range results {
		switch {
		case err == nil:
			granted++
		case errors.Is(err, agentmonitoring.ErrAnalysisCapReached):
			refused++
		default:
			t.Fatal(err)
		}
	}
	if granted != cap || refused != callers-cap {
		t.Fatalf("two servers must not both take the last slot: granted %d, refused %d", granted, refused)
	}
	// An analysis of an earlier day does not count.
	if _, err := store.ReserveAnalysis(t.Context(), analysisProjectID, run, objectids.UserIDFromTestNumber(7), time.Now().Add(time.Hour), cap, cap); err != nil {
		t.Fatalf("a new day starts empty: %v", err)
	}
}

// Item 8: a slot that delivered nothing is given back, but only so many failed
// attempts are allowed a day.
func TestAFailedAnalysisGivesItsSlotBackWithinABoundOnFailures(t *testing.T) {
	f := newMonitoringFixture(t)
	f.legacyTables()
	store, err := NewMonitoringAnalyses(f.pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	run := f.analysisRun("history", "finished", analysisConsent, time.Hour)
	actor := objectids.UserIDFromTestNumber(7)
	dayStart := time.Now().Add(-time.Hour)
	const cap, maxFailed = 2, 3
	reserve := func() (int64, error) {
		return store.ReserveAnalysis(ctx, analysisProjectID, run, actor, dayStart, cap, maxFailed)
	}
	// Two failures give their slots back: the cap is not used up by them.
	for i := range 2 {
		slot, err := reserve()
		if err != nil {
			t.Fatalf("attempt %d: %v", i, err)
		}
		if err := store.FinishAnalysis(ctx, analysisProjectID, slot, false); err != nil {
			t.Fatal(err)
		}
	}
	good, err := reserve()
	if err != nil {
		t.Fatalf("a failed attempt must not spend the day's cap: %v", err)
	}
	if err := store.FinishAnalysis(ctx, analysisProjectID, good, true); err != nil {
		t.Fatal(err)
	}
	// A delivered slot is settled once: a late failure cannot turn it back.
	if err := store.FinishAnalysis(ctx, analysisProjectID, good, false); err != nil {
		t.Fatal(err)
	}
	second, err := reserve()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reserve(); !errors.Is(err, agentmonitoring.ErrAnalysisCapReached) {
		t.Fatalf("a reserved slot counts: want the cap, got %v", err)
	}
	if err := store.FinishAnalysis(ctx, analysisProjectID, second, true); err != nil {
		t.Fatal(err)
	}
	// The third failure reaches the bound of the day.
	f.exec(`UPDATE p_00000000000040008000000000000001.monitoring_analyses SET state = 2 WHERE state = 1 AND slot = $1`, second)
	if _, err := reserve(); !errors.Is(err, agentmonitoring.ErrAnalysisAttemptsExhausted) {
		t.Fatalf("three failures today: want ErrAnalysisAttemptsExhausted, got %v", err)
	}
	// Tomorrow starts empty.
	if _, err := store.ReserveAnalysis(ctx, analysisProjectID, run, actor, time.Now().Add(time.Hour), cap, maxFailed); err != nil {
		t.Fatalf("a new day starts empty: %v", err)
	}
}

// The count holds ids and times and nothing else: no column can carry text, and
// a row goes with its run.
func TestTheAnalysisRecordHoldsNoTextAndGoesWithItsRun(t *testing.T) {
	f := newMonitoringFixture(t)
	f.legacyTables()
	store, err := NewMonitoringAnalyses(f.pool)
	if err != nil {
		t.Fatal(err)
	}
	var textColumns int
	f.scan(&textColumns, `SELECT count(*) FROM information_schema.columns
WHERE table_schema = 'p_00000000000040008000000000000001' AND table_name = 'monitoring_analyses'
  AND data_type IN ('text', 'character varying', 'jsonb', 'json')`)
	if textColumns != 0 {
		t.Fatalf("monitoring_analyses has %d column(s) that could hold text", textColumns)
	}
	run := f.analysisRun("history", "finished", analysisConsent, time.Hour)
	if _, err := store.ReserveAnalysis(t.Context(), analysisProjectID, run, objectids.UserIDFromTestNumber(7), time.Now().Add(-time.Hour), 5, 5); err != nil {
		t.Fatal(err)
	}
	f.exec(`DELETE FROM p_00000000000040008000000000000001.monitoring_runs WHERE id = $1`, run)
	var left int
	f.scan(&left, `SELECT count(*) FROM p_00000000000040008000000000000001.monitoring_analyses`)
	if left != 0 {
		t.Fatalf("%d analysis row(s) outlived their run", left)
	}
}
