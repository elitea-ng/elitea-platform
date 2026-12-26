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

func TestAnalysisReadsTheNewestRunUnderTheConsentAndItsLowestTurnsThatStillHaveText(t *testing.T) {
	f := newMonitoringFixture(t)
	f.legacyTables()
	store, err := NewMonitoringAnalyses(f.pool)
	if err != nil {
		t.Fatal(err)
	}
	since := time.Now().Add(-7 * 24 * time.Hour)

	if _, err := store.AnalysisInput(t.Context(), analysisProjectID, analysisAgentID, analysisConsent, since, 20); !errors.Is(err, agentmonitoring.ErrNoAnalysisRun) {
		t.Fatalf("no run at all: want ErrNoAnalysisRun, got %v", err)
	}
	// Runs the analysis must not read: made under another consent, older than a
	// week, not finished, and a Live run (no chat turns).
	other := objectids.V4FromTestNumber[objectids.ObjectID](78)
	f.analysisTurn(f.analysisRun("history", "finished", other, time.Hour), 7, 5, text("other consent"))
	f.analysisTurn(f.analysisRun("history", "finished", analysisConsent, 8*24*time.Hour), 7, 5, text("too old"))
	f.analysisTurn(f.analysisRun("history", "running", analysisConsent, time.Hour), 7, 5, text("running"))
	if _, err := store.AnalysisInput(t.Context(), analysisProjectID, analysisAgentID, analysisConsent, since, 20); !errors.Is(err, agentmonitoring.ErrNoAnalysisRun) {
		t.Fatalf("no readable run: want ErrNoAnalysisRun, got %v", err)
	}

	older := f.analysisRun("history", "finished", analysisConsent, 48*time.Hour)
	f.analysisTurn(older, 7, 1, text("from the older run"))
	run := f.analysisRun("hybrid", "finished", analysisConsent, time.Hour)
	low := f.analysisTurn(run, 7, 20, text("low"))
	mid := f.analysisTurn(run, 8, 55, text("mid"))
	f.analysisTurn(run, 9, 10, nil) // erased: nothing is left to read
	high := f.analysisTurn(run, 10, 90, text("high"))

	got, err := store.AnalysisInput(t.Context(), analysisProjectID, analysisAgentID, analysisConsent, since, 2)
	if err != nil {
		t.Fatal(err)
	}
	if got.RunID != run || got.Considered != 3 {
		t.Fatalf("the newest run, and only the turns that still have text count: run %v considered %d", got.RunID, got.Considered)
	}
	if len(got.Turns) != 2 || got.Turns[0].ID != low || got.Turns[1].ID != mid {
		t.Fatalf("the lowest-scoring turns first, at most the limit, none without text: %+v (high %v)", got.Turns, high)
	}
	if got.Turns[0].Rationale != "low" {
		t.Fatalf("the masked reading is what was stored: %q", got.Turns[0].Rationale)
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
			results <- store.ReserveAnalysis(t.Context(), analysisProjectID, run, objectids.UserIDFromTestNumber(7), dayStart, cap)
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
	if err := store.ReserveAnalysis(t.Context(), analysisProjectID, run, objectids.UserIDFromTestNumber(7), time.Now().Add(time.Hour), cap); err != nil {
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
	if err := store.ReserveAnalysis(t.Context(), analysisProjectID, run, objectids.UserIDFromTestNumber(7), time.Now().Add(-time.Hour), 5); err != nil {
		t.Fatal(err)
	}
	f.exec(`DELETE FROM p_00000000000040008000000000000001.monitoring_runs WHERE id = $1`, run)
	var left int
	f.scan(&left, `SELECT count(*) FROM p_00000000000040008000000000000001.monitoring_analyses`)
	if left != 0 {
		t.Fatalf("%d analysis row(s) outlived their run", left)
	}
}
