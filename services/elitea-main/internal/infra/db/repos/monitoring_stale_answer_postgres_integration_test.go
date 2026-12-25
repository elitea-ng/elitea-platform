package repos

// A judge call that began before an answer was regenerated or edited and ends
// after it must not leave the old answer's text behind (ADR-0040 A1.7, D6,
// issue 4131). The result is stored with its score and without its text when
// the source is no longer what the judge read, whichever of the two commits
// first. Requires ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agentmonitoring"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
)

// digestsNow reads the digest of the masked question and answer as stored now,
// the way the reader reads them when it samples a turn.
func digestsNow(t *testing.T, pool *pgxpool.Pool, schema, question, response string) [32]byte {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), "SET LOCAL search_path TO "+schema+", public"); err != nil {
		t.Fatal(err)
	}
	got, err := agentmonitoring.CurrentDigests(t.Context(), tx, []agentmonitoring.TurnRef{{QuestionUUID: question, ResponseUUID: response}})
	if err != nil {
		t.Fatal(err)
	}
	digest, ok := got[response]
	if !ok {
		t.Fatal("the turn has no readable text to take a digest of")
	}
	return digest
}

func waitForLockWaiters(t *testing.T, pool *pgxpool.Pool, want int) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		var waiting int
		if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM pg_stat_activity
WHERE datname = current_database() AND wait_event_type = 'Lock' AND pid <> pg_backend_pid()`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting >= want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("fewer than %d sessions are waiting on a lock", want)
}

type stalenessFixture struct {
	pool                        *pgxpool.Pool
	run                         objectids.ObjectID
	conversationID              objectids.ConversationID
	conversationUUID            string
	judged                      [32]byte
	target                      agentexecutionapp.CurrentRegenerationTarget
	storeResult                 func() error
	rationaleErasedAndScoreKept func() (text *string, erased bool, score float64)
}

func newStalenessFixture(t *testing.T) *stalenessFixture {
	t.Helper()
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)
	commitAnsweredTurnForRegeneration(t, pool, "The old answer.")
	f := &stalenessFixture{pool: pool}
	if err := pool.QueryRow(t.Context(), `INSERT INTO p_00000000000000000000000000000001.monitoring_runs (application_id, application_version_id, mode, trigger, status)
VALUES ('00000000-0000-0000-0000-000000000031', '00000000-0000-0000-0000-000000000041', 'history', 'on_demand', 'running') RETURNING id`).Scan(&f.run); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(t.Context(), `SELECT id, id::text FROM p_00000000000000000000000000000001.chat_conversations WHERE id = $1::uuid`, regenCanvasConversation).
		Scan(&f.conversationID, &f.conversationUUID); err != nil {
		t.Fatal(err)
	}
	// The judge read the turn as it is now.
	f.judged = digestsNow(t, pool, "p_00000000000000000000000000000001", regenCanvasQuestion, regenCanvasResponse)
	startRepo, err := NewCurrentAgentStartRepository(pool, objectids.ProjectIDFromTestNumber(1))
	if err != nil {
		t.Fatal(err)
	}
	f.target, err = startRepo.ResolveCurrentRegeneration(t.Context(), agentexecutionapp.CurrentRegenerationResolveRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(1), ActorUserID: objectids.UserIDFromTestNumber(11), ResponseMessageID: regenCanvasResponse,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.storeResult = func() error {
		score := 80.0
		return NewMonitoringRuns(pool).RecordResults(t.Context(), projectOneText, f.run, []agentmonitoring.TurnResult{{
			ConversationID: f.conversationID, ConversationUUID: f.conversationUUID,
			QuestionGroupUUID: regenCanvasQuestion, ResponseGroupUUID: regenCanvasResponse,
			Digest: f.judged, AnsweringVersionID: objectids.ApplicationVersionIDFromTestNumber(41), Label: "User 1", Status: agentmonitoring.StatusOK,
			Score: &score, DimensionScores: map[string]float64{evalID(5): 80}, Rationale: "about the old answer",
		}})
	}
	f.rationaleErasedAndScoreKept = func() (*string, bool, float64) {
		var text *string
		var erased bool
		var score float64
		if err := pool.QueryRow(t.Context(), `SELECT rationale, rationale_erased_at IS NOT NULL, score
FROM p_00000000000000000000000000000001.monitoring_turn_results WHERE run_id = $1`, f.run).Scan(&text, &erased, &score); err != nil {
			t.Fatal(err)
		}
		return text, erased, score
	}
	return f
}

func (f *stalenessFixture) wantScoreWithoutText(t *testing.T, how string) {
	t.Helper()
	text, erased, score := f.rationaleErasedAndScoreKept()
	if text != nil || !erased || score != 80 {
		t.Fatalf("%s: text %v erased %v score %v, want no text, erased, score 80", how, text, erased, score)
	}
}

// The regenerate commits FIRST and the judge call ends after it: the result is
// stored with its score and no text. The store is in the middle of the
// regenerate (the answer row is locked and replaced, not yet committed) when it
// arrives, so it waits for the commit and then sees the new answer.
func TestAResultJudgedBeforeARegenerateAndStoredAfterItKeepsNoText(t *testing.T) {
	f := newStalenessFixture(t)
	commit := beginRegeneration(t, f.pool, f.target, "The regenerated answer.")

	stored := make(chan error, 1)
	go func() { stored <- f.storeResult() }()
	waitForLockWaiters(t, f.pool, 1)
	select {
	case err := <-stored:
		t.Fatalf("the result was stored while the regenerate held the answer: %v", err)
	default:
	}
	if err := commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-stored; err != nil {
		t.Fatal(err)
	}
	f.wantScoreWithoutText(t, "regenerate committed first")
}

// The regenerate arrives AFTER the store has locked the answer: the store holds
// its lock on the answer row until it commits, the regenerate waits for it and
// then erases the text the store wrote. The store is held at its insert by a
// lock on the table, so the two are in the middle of each other.
func TestARegenerateThatWaitsForAStoringResultErasesWhatItStored(t *testing.T) {
	f := newStalenessFixture(t)
	holder, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(t.Context(), `LOCK TABLE p_00000000000000000000000000000001.monitoring_turn_results IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	stored := make(chan error, 1)
	go func() { stored <- f.storeResult() }()
	waitForLockWaiters(t, f.pool, 1)

	regenerated := make(chan error, 1)
	go func() {
		regenerated <- beginRegeneration(t, f.pool, f.target, "The regenerated answer.")()
	}()
	// The store waits for the table, the regenerate for the answer row.
	waitForLockWaiters(t, f.pool, 2)
	select {
	case err := <-regenerated:
		t.Fatalf("the regenerate went past a result that holds the answer: %v", err)
	default:
	}
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-stored; err != nil {
		t.Fatal(err)
	}
	if err := <-regenerated; err != nil {
		t.Fatal(err)
	}
	f.wantScoreWithoutText(t, "result stored first")
}

// An edit of the question after the judge read the turn, and an edit of the
// answer, leave no text either; an untouched turn keeps its text.
func TestAResultForAnEditedTurnKeepsNoTextAndAnUntouchedOneKeepsIt(t *testing.T) {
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
	type turn struct {
		result                         agentmonitoring.TurnResult
		questionGroup, responseGroup   objectids.MessageID
		editQuestion, editAnswer, kept bool
	}
	turns := []*turn{{editQuestion: true}, {editAnswer: true}, {kept: true}}
	var results []agentmonitoring.TurnResult
	for _, tn := range turns {
		conversation := f.conversation(7, "elitea")
		tn.questionGroup, tn.responseGroup = f.turn(monitoringTurn{conversation: conversation, user: 7, version: 9, agoMinutes: 5, question: "Q", answer: "A"})
		var cUUID, qUUID, rUUID string
		f.scan(&cUUID, `SELECT id::text FROM p_00000000000040008000000000000001.chat_conversations WHERE id = $1`, conversation)
		f.scan(&qUUID, `SELECT id::text FROM p_00000000000040008000000000000001.chat_message_group WHERE id = $1`, tn.questionGroup)
		f.scan(&rUUID, `SELECT id::text FROM p_00000000000040008000000000000001.chat_message_group WHERE id = $1`, tn.responseGroup)
		score := 80.0
		tn.result = agentmonitoring.TurnResult{
			ConversationID: conversation, ConversationUUID: cUUID, QuestionGroupUUID: qUUID, ResponseGroupUUID: rUUID,
			Digest: digestsNow(t, f.pool, "p_00000000000040008000000000000001", qUUID, rUUID), AnsweringVersionID: objectids.ApplicationVersionIDFromTestNumber(9), Label: "User 1", Status: agentmonitoring.StatusOK,
			Score: &score, DimensionScores: map[string]float64{evalID(5): 80}, Rationale: "masked reading",
		}
		results = append(results, tn.result)
	}
	f.exec(`UPDATE p_00000000000040008000000000000001.chat_messages_text SET content = 'Q, edited' WHERE id IN (
SELECT i.id FROM p_00000000000040008000000000000001.chat_message_items i WHERE i.message_group_id = $1 AND i.item_type = 'text_message')`, turns[0].questionGroup)
	f.exec(`UPDATE p_00000000000040008000000000000001.chat_messages_text SET content = 'A, edited' WHERE id IN (
SELECT i.id FROM p_00000000000040008000000000000001.chat_message_items i WHERE i.message_group_id = $1 AND i.item_type = 'text_message')`, turns[1].responseGroup)
	if err := runs.AddResults(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), row, results); err != nil {
		t.Fatal(err)
	}
	for _, tn := range turns {
		var text *string
		var score float64
		f.scan(&text, `SELECT rationale FROM p_00000000000040008000000000000001.monitoring_turn_results WHERE response_group_uuid = $1::uuid`, tn.result.ResponseGroupUUID)
		f.scan(&score, `SELECT score FROM p_00000000000040008000000000000001.monitoring_turn_results WHERE response_group_uuid = $1::uuid`, tn.result.ResponseGroupUUID)
		if score != 80 || (text != nil) != tn.kept {
			t.Fatalf("turn %+v: text %v score %v", tn.result.ResponseGroupUUID, text, score)
		}
	}
}
