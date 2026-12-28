package repos

// Erasure of the chat-derived text of monitoring results over a real migrated
// database (ADR-0040 Amendment 1, A1.7; issue 4131). Requires
// ELITEA_TEST_DATABASE_URL; every test skips without it.

import (
	"context"
	"errors"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/jackc/pgx/v5"

	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agentmonitoring"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/retention"
)

// resultOf writes a run and one result with a rationale for the response of
// turn, and returns the result id.
func (f *monitoringFixture) resultOf(conversation objectids.ConversationID, question, response objectids.MessageID) objectids.ObjectID {
	var run objectids.ObjectID
	// A run is made under the consent that is the newest when it starts.
	f.scan(&run, `INSERT INTO p_00000000000040008000000000000001.monitoring_runs (application_id, application_version_id, mode, status, judged_count, consent_id)
VALUES ('00000000-0000-0000-0000-000000000003', '00000000-0000-0000-0000-000000000009', 'history', 'finished', 1,
        (SELECT id FROM elitea_lifecycle.monitoring_consents WHERE tenant_project_id = '00000000-0000-4000-8000-000000000001' ORDER BY seq DESC LIMIT 1)) RETURNING id`)
	var id objectids.ObjectID
	f.scan(&id, `INSERT INTO p_00000000000040008000000000000001.monitoring_turn_results
 (run_id, conversation_id, conversation_uuid, question_group_uuid, response_group_uuid, text_digest,
  answering_version_id, label, status, score, rationale)
VALUES ($1, $2, $2::uuid,
        (SELECT id FROM p_00000000000040008000000000000001.chat_message_group WHERE id = $3), (SELECT id FROM p_00000000000040008000000000000001.chat_message_group WHERE id = $4),
        decode(repeat('ab', 32), 'hex'), '00000000-0000-0000-0000-000000000009', 'User 1', 'ok', 80, 'The answer was on topic.') RETURNING id`, run, conversation, question, response)
	return id
}

func (f *monitoringFixture) rationaleOf(id objectids.ObjectID) (text *string, erasedAt *time.Time, score float64) {
	f.t.Helper()
	if err := f.pool.QueryRow(f.t.Context(), `SELECT rationale, rationale_erased_at, score FROM p_00000000000040008000000000000001.monitoring_turn_results WHERE id = $1`, id).
		Scan(&text, &erasedAt, &score); err != nil {
		f.t.Fatal(err)
	}
	return
}

func evidenceFixture(t *testing.T) (*monitoringFixture, *MonitoringEvidence, *ConversationsRepo) {
	t.Helper()
	f := newMonitoringFixture(t)
	f.legacyTables()
	store, err := NewMonitoringEvidence(f.pool)
	if err != nil {
		t.Fatal(err)
	}
	return f, store, NewConversationsRepo(f.pool)
}

// Deleting a message erases the text derived from its group and keeps the
// score; clearing a chat and deleting a conversation erase the text of the
// whole conversation, and a result of another conversation keeps its text.
func TestTheTextFollowsItsSourceWhenTheSourceIsDeleted(t *testing.T) {
	f, _, conversations := evidenceFixture(t)
	mk := func(user int) (conversation objectids.ConversationID, question, response objectids.MessageID, result objectids.ObjectID) {
		conversation = f.conversation(user, "elitea")
		question, response = f.turn(monitoringTurn{conversation: conversation, user: user, version: 9, agoMinutes: 5, question: "Q", answer: "A"})
		return conversation, question, response, f.resultOf(conversation, question, response)
	}
	var responseUUID string

	// One message: erased, score kept.
	c1, _, r1, res1 := mk(7)
	_, _, _, other := mk(8)
	f.scan(&responseUUID, `SELECT id::text FROM p_00000000000040008000000000000001.chat_message_group WHERE id = $1`, r1)
	if _, err := conversations.DeleteMessage(t.Context(), projectOneV4Text, responseUUID, "00000000-0000-0000-0000-000000000007"); err != nil {
		t.Fatal(err)
	}
	if text, erased, score := f.rationaleOf(res1); text != nil || erased == nil || score != 80 {
		t.Fatalf("message delete: text %v erased %v score %v", text, erased, score)
	}
	if text, _, _ := f.rationaleOf(other); text == nil {
		t.Fatal("another conversation's text was erased")
	}
	_ = c1

	// Clear the chat.
	c2, _, _, res2 := mk(9)
	if err := conversations.DeleteMessages(t.Context(), projectOneV4Text, fmt.Sprint(c2)); err != nil {
		t.Fatal(err)
	}
	if text, erased, _ := f.rationaleOf(res2); text != nil || erased == nil {
		t.Fatalf("clear chat: text %v erased %v", text, erased)
	}

	// Delete the conversation.
	c3, _, _, res3 := mk(10)
	if _, err := conversations.Delete(t.Context(), projectOneV4Text, fmt.Sprint(c3)); err != nil {
		t.Fatal(err)
	}
	if text, erased, _ := f.rationaleOf(res3); text != nil || erased == nil {
		t.Fatalf("delete conversation: text %v erased %v", text, erased)
	}
	if text, _, _ := f.rationaleOf(other); text == nil {
		t.Fatal("another conversation's text was erased")
	}
}

func sweeperOverDatabase(t *testing.T, f *monitoringFixture, store *MonitoringEvidence) *agentmonitoring.EvidenceSweeper {
	t.Helper()
	watch := newWatchStore(t, f)
	gate, err := agentmonitoring.NewGate(&fixedSettings{settings: agentmonitoring.PlatformSettings{
		Enabled: true, EnabledSince: time.Now().Add(-48 * time.Hour), Caps: agentmonitoring.DefaultCaps(), ReevaluateDays: 1,
	}}, watch)
	if err != nil {
		t.Fatal(err)
	}
	policies := NewRetentionPolicyRepo(f.pool)
	sweeper, err := agentmonitoring.NewEvidenceSweeper(gate, store, policies, nil)
	if err != nil {
		t.Fatal(err)
	}
	return sweeper
}

// A withdrawn consent erases the text on the next pass, except for a
// conversation under a legal hold; the pass after the hold is released erases
// that too. The scores stay throughout.
func TestAWithdrawnConsentErasesTheTextExceptUnderALegalHold(t *testing.T) {
	f, store, _ := evidenceFixture(t)
	grantedBeforeTheTurns(f)
	free := f.conversation(7, "elitea")
	q1, r1 := f.turn(monitoringTurn{conversation: free, user: 7, version: 9, agoMinutes: 5, question: "Q", answer: "A"})
	held := f.conversation(8, "elitea")
	q2, r2 := f.turn(monitoringTurn{conversation: held, user: 8, version: 9, agoMinutes: 5, question: "Q", answer: "A"})
	resFree, resHeld := f.resultOf(free, q1, r1), f.resultOf(held, q2, r2)
	f.exec(`INSERT INTO elitea_runtime.legal_holds (scope, user_guid, reason, created_by) VALUES ('user', '00000000-0000-0000-0000-000000000008', 'case', '00000000-0000-0000-0000-000000000001')`)
	sweeper := sweeperOverDatabase(t, f, store)

	// Consent active: nothing is erased.
	if _, err := sweeper.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if text, _, _ := f.rationaleOf(resFree); text == nil {
		t.Fatal("text erased under an active consent")
	}

	// Withdrawn.
	f.exec(`INSERT INTO elitea_lifecycle.monitoring_consents (tenant_project_id, state, decided_by) VALUES ('00000000-0000-4000-8000-000000000001', 'revoked', '00000000-0000-0000-0000-000000000007')`)
	if _, err := sweeper.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if text, erased, score := f.rationaleOf(resFree); text != nil || erased == nil || score != 80 {
		t.Fatalf("free: text %v erased %v score %v", text, erased, score)
	}
	if text, _, _ := f.rationaleOf(resHeld); text == nil {
		t.Fatal("text under a legal hold was erased")
	}

	// Hold released: the next pass erases it.
	f.exec(`UPDATE elitea_runtime.legal_holds SET released_at = now(), released_by = '00000000-0000-0000-0000-000000000001'`)
	if _, err := sweeper.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if text, erased, score := f.rationaleOf(resHeld); text != nil || erased == nil || score != 80 {
		t.Fatalf("released: text %v erased %v score %v", text, erased, score)
	}
}

// The age sweep deletes results past the class maximum, skips what a hold
// covers, and never touches the run's own figures.
func TestTheAgeSweepDeletesPastTheMaximumAndSkipsHeldConversations(t *testing.T) {
	f, store, _ := evidenceFixture(t)
	old := f.conversation(7, "elitea")
	q1, r1 := f.turn(monitoringTurn{conversation: old, user: 7, version: 9, agoMinutes: 5, question: "Q", answer: "A"})
	held := f.conversation(8, "elitea")
	q2, r2 := f.turn(monitoringTurn{conversation: held, user: 8, version: 9, agoMinutes: 5, question: "Q", answer: "A"})
	fresh := f.conversation(9, "elitea")
	q3, r3 := f.turn(monitoringTurn{conversation: fresh, user: 9, version: 9, agoMinutes: 5, question: "Q", answer: "A"})
	a, b, c := f.resultOf(old, q1, r1), f.resultOf(held, q2, r2), f.resultOf(fresh, q3, r3)
	f.exec(`UPDATE p_00000000000040008000000000000001.monitoring_turn_results SET created_at = now() - interval '200 days' WHERE id IN ($1, $2)`, a, b)
	f.exec(`INSERT INTO elitea_runtime.legal_holds (scope, user_guid, reason, created_by) VALUES ('user', '00000000-0000-0000-0000-000000000008', 'case', '00000000-0000-0000-0000-000000000001')`)
	grantedBeforeTheTurns(f)

	if _, err := sweeperOverDatabase(t, f, store).Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	exists := func(id objectids.ObjectID) bool {
		var n int
		f.scan(&n, `SELECT count(*) FROM p_00000000000040008000000000000001.monitoring_turn_results WHERE id = $1`, id)
		return n == 1
	}
	if exists(a) || !exists(b) || !exists(c) {
		t.Fatalf("past the maximum kept %v, held deleted %v, fresh deleted %v", exists(a), !exists(b), !exists(c))
	}
	var runs int
	f.scan(&runs, `SELECT count(*) FROM p_00000000000040008000000000000001.monitoring_runs WHERE judged_count = 1`)
	if runs != 3 {
		t.Fatalf("the runs' figures were touched: %d", runs)
	}
	var days int
	f.scan(&days, `SELECT max_age_days FROM elitea_runtime.retention_policy WHERE data_class = $1 AND scope = 'platform'`, string(retention.ClassMonitoringEvidence))
	if days != 180 {
		t.Fatalf("the seeded platform maximum = %d", days)
	}
}

// Each run's read, and each person opening a cited turn, is one audit event
// that names ids and codes and no content.
func TestReadsAreAuditedWithIdsAndNoContent(t *testing.T) {
	f, store, _ := evidenceFixture(t)
	if err := store.RunRead(t.Context(), agentmonitoring.RunReadEvent{ProjectID: objectids.V4FromTestNumber[objectids.ProjectID](1), RunID: objectids.ObjectIDFromTestNumber(12), Actor: objectids.UserIDFromTestNumber(7), ConsentID: objectids.V4FromTestNumber[objectids.ObjectID](3), Mode: "history"}); err != nil {
		t.Fatal(err)
	}
	if err := store.TurnViewed(t.Context(), agentmonitoring.TurnViewEvent{ProjectID: objectids.V4FromTestNumber[objectids.ProjectID](1), RunID: objectids.ObjectIDFromTestNumber(12), Viewer: objectids.UserIDFromTestNumber(9), ConversationUUID: "00000000-0000-4000-8000-000000000001"}); err != nil {
		t.Fatal(err)
	}
	var dump string
	f.scan(&dump, `SELECT coalesce(string_agg(row_to_json(o)::text, ' '), '') FROM elitea_runtime.security_audit_outbox o`)
	for _, want := range []string{ActionHistoryRead, ActionTurnViewed, "mode:history", "consent:" + objectids.V4FromTestNumber[objectids.ObjectID](3).String(), "monitoring_run:00000000-0000-0000-0000-000000000012", "user:00000000-0000-0000-0000-000000000009"} {
		if !strings.Contains(dump, want) {
			t.Fatalf("the audit chain lacks %q: %s", want, dump)
		}
	}
}

type failingAudit struct{}

func (failingAudit) AppendRecord(context.Context, pgx.Tx, securityaudit.SecurityEvent) (securityaudit.Record, error) {
	return securityaudit.Record{}, errors.New("the audit chain is unavailable")
}

// Withdrawing the consent commits, and reading stops at once, even when the
// audit append fails; its event is kept and written by the next sweep. A grant
// stays fail closed.
func TestWithdrawingConsentDoesNotFailOnTheAuditAndAGrantDoes(t *testing.T) {
	f, store, _ := evidenceFixture(t)
	watch := newWatchStore(t, f)
	grantedBeforeTheTurns(f)
	real := watch.audit
	watch.audit = failingAudit{}

	record, changed, err := watch.AppendConsent(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), "revoked", objectids.UserIDFromTestNumber(7), "", time.Time{})
	if err != nil || !changed || record.State != "revoked" {
		t.Fatalf("withdrawal: %+v changed %v err = %v", record, changed, err)
	}
	if latest, found, err := watch.LatestConsent(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1)); err != nil || !found || latest.State != "revoked" {
		t.Fatalf("the newest row must be the withdrawal: %+v %v err = %v", latest, found, err)
	}
	var pending int
	f.scan(&pending, `SELECT count(*) FROM elitea_lifecycle.monitoring_audit_retries WHERE consent_id = $1`, record.ID)
	if pending != 1 {
		t.Fatalf("pending events = %d", pending)
	}

	// A grant is refused, and writes no row.
	var before int
	f.scan(&before, `SELECT count(*) FROM elitea_lifecycle.monitoring_consents`)
	if _, _, err := watch.AppendConsent(t.Context(), objectids.V4FromTestNumber[objectids.ProjectID](1), "granted", objectids.UserIDFromTestNumber(7), "", time.Time{}); err == nil {
		t.Fatal("a grant was made without its audit event")
	}
	var after int
	f.scan(&after, `SELECT count(*) FROM elitea_lifecycle.monitoring_consents`)
	if after != before {
		t.Fatalf("a refused grant left %d rows", after-before)
	}

	// The chain is back: the sweep writes the event and clears the retry.
	watch.audit = real
	if n, err := watch.DrainConsentAudit(t.Context()); err != nil || n != 1 {
		t.Fatalf("drained %d err = %v", n, err)
	}
	f.scan(&pending, `SELECT count(*) FROM elitea_lifecycle.monitoring_audit_retries`)
	var dump string
	f.scan(&dump, `SELECT coalesce(string_agg(row_to_json(o)::text, ' '), '') FROM elitea_runtime.security_audit_outbox o`)
	if pending != 0 || !strings.Contains(dump, ActionConsentRevoked) {
		t.Fatalf("pending %d, event written: %v", pending, strings.Contains(dump, ActionConsentRevoked))
	}
	_ = store
}

// A consent that is withdrawn and granted again between two passes is a new
// consent: the text kept under the old one is erased, and the text of a run made
// under the new one stays. Without this the text would outlive the withdrawal
// for as long as the age sweep lets it, and be served again.
func TestAConsentGrantedAgainDoesNotBringBackTheTextOfTheOneThatWasWithdrawn(t *testing.T) {
	f, store, _ := evidenceFixture(t)
	grantedBeforeTheTurns(f)
	c1 := f.conversation(7, "elitea")
	q1, r1 := f.turn(monitoringTurn{conversation: c1, user: 7, version: 9, agoMinutes: 5, question: "Q", answer: "A"})
	before := f.resultOf(c1, q1, r1)
	// Withdrawn and granted again, with no pass in between.
	f.exec(`INSERT INTO elitea_lifecycle.monitoring_consents (tenant_project_id, state, decided_by) VALUES ('00000000-0000-4000-8000-000000000001', 'revoked', '00000000-0000-0000-0000-000000000007')`)
	f.exec(`INSERT INTO elitea_lifecycle.monitoring_consents (tenant_project_id, state, decided_by) VALUES ('00000000-0000-4000-8000-000000000001', 'granted', '00000000-0000-0000-0000-000000000007')`)
	c2 := f.conversation(7, "elitea")
	q2, r2 := f.turn(monitoringTurn{conversation: c2, user: 7, version: 9, agoMinutes: 0, question: "Q", answer: "A"})
	after := f.resultOf(c2, q2, r2)
	if _, err := sweeperOverDatabase(t, f, store).Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if text, erased, score := f.rationaleOf(before); text != nil || erased == nil || score != 80 {
		t.Fatalf("the text of the withdrawn consent: %v erased %v score %v", text, erased, score)
	}
	if text, _, _ := f.rationaleOf(after); text == nil {
		t.Fatal("the text of a run under the current consent was erased")
	}
}

// While a run is storing results, the delete of their sources, the withdrawal of
// the consent and the sweep (a second server's pass) all run at the same moment.
// None of them deadlocks or fails, and when they have all finished no text is
// left: what the run stored after a delete or the withdrawal was erased by the
// delete's own transaction or by the next sweep, never kept.
func TestStoringResultsWhileSourcesAreDeletedConsentIsWithdrawnAndTheSweepRuns(t *testing.T) {
	for range 5 {
		storingWhileDeletingAndWithdrawing(t, true)
	}
}

// The same without a withdrawal: a result stored while its source was deleted
// keeps no text, and the results of the sources that stay keep theirs.
func TestAResultStoredWhileItsSourceIsDeletedKeepsNoText(t *testing.T) {
	for range 5 {
		storingWhileDeletingAndWithdrawing(t, false)
	}
}

func storingWhileDeletingAndWithdrawing(t *testing.T, withdrawing bool) {
	t.Helper()
	f, store, conversations := evidenceFixture(t)
	grantedBeforeTheTurns(f)
	var run objectids.ObjectID
	f.scan(&run, `INSERT INTO p_00000000000040008000000000000001.monitoring_runs (application_id, application_version_id, mode, status, consent_id)
VALUES ('00000000-0000-0000-0000-000000000003', '00000000-0000-0000-0000-000000000009', 'history', 'running', (SELECT id FROM elitea_lifecycle.monitoring_consents WHERE tenant_project_id = '00000000-0000-4000-8000-000000000001' ORDER BY seq DESC LIMIT 1)) RETURNING id`)

	const turns = 24
	type source struct {
		conversation              objectids.ConversationID
		conversationUUID, q, resp string
		digest                    [32]byte
	}
	var sources []source
	for i := range turns {
		c := f.conversation(7+i%3, "elitea")
		q, r := f.turn(monitoringTurn{conversation: c, user: 7 + i%3, version: 9, agoMinutes: 5, question: "Q", answer: "A"})
		s := source{conversation: c}
		f.scan(&s.conversationUUID, `SELECT id::text FROM p_00000000000040008000000000000001.chat_conversations WHERE id = $1`, c)
		f.scan(&s.q, `SELECT id::text FROM p_00000000000040008000000000000001.chat_message_group WHERE id = $1`, q)
		f.scan(&s.resp, `SELECT id::text FROM p_00000000000040008000000000000001.chat_message_group WHERE id = $1`, r)
		s.digest = digestsNow(t, f.pool, "p_00000000000040008000000000000001", s.q, s.resp)
		sources = append(sources, s)
	}
	runs := NewMonitoringRuns(f.pool)
	sweeper := sweeperOverDatabase(t, f, store)
	watch := newWatchStore(t, f)

	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	errs := make(chan error, 64)
	done := make(chan struct{})
	var wg sync.WaitGroup
	start := make(chan struct{})
	spawn := func(name string, fn func() error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if err := fn(); err != nil {
				errs <- fmt.Errorf("%s: %w", name, err)
			}
		}()
	}
	spawn("store", func() error {
		for i := 0; i < turns; i += 2 {
			batch := make([]agentmonitoring.TurnResult, 0, 2)
			for _, s := range sources[i : i+2] {
				score := 80.0
				batch = append(batch, agentmonitoring.TurnResult{
					ConversationID: s.conversation, ConversationUUID: s.conversationUUID, QuestionGroupUUID: s.q,
					ResponseGroupUUID: s.resp, Digest: s.digest, AnsweringVersionID: objectids.ApplicationVersionIDFromTestNumber(9), Label: "User 1", Status: "ok", Score: &score,
					DimensionScores: map[string]float64{evalID(4): 80}, Rationale: "masked reading",
				})
			}
			if err := runs.RecordResults(ctx, projectOneV4Text, run, batch); err != nil {
				return err
			}
		}
		return nil
	})
	spawn("delete", func() error {
		for i, s := range sources {
			if i%2 == 1 {
				if _, err := conversations.Delete(ctx, projectOneV4Text, fmt.Sprint(s.conversation)); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if withdrawing {
		spawn("withdraw", func() error {
			_, _, err := watch.AppendConsent(ctx, objectids.V4FromTestNumber[objectids.ProjectID](1), "revoked", objectids.UserIDFromTestNumber(7), "", time.Time{})
			return err
		})
		spawn("sweep", func() error {
			for range 6 {
				if _, err := sweeper.Pass(ctx); err != nil {
					return err
				}
			}
			return nil
		})
	}
	close(start)
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("deadlock: the store, the delete, the withdrawal and the sweep did not finish")
	}
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if !withdrawing {
		// Deleted conversations have no text; the ones that stay have theirs.
		var deletedWithText, keptWithText int
		f.scan(&deletedWithText, `SELECT count(*) FROM p_00000000000040008000000000000001.monitoring_turn_results r
WHERE r.rationale IS NOT NULL AND NOT EXISTS (SELECT 1 FROM p_00000000000040008000000000000001.chat_conversations c WHERE c.id = r.conversation_id)`)
		f.scan(&keptWithText, `SELECT count(*) FROM p_00000000000040008000000000000001.monitoring_turn_results r WHERE r.rationale IS NOT NULL`)
		if deletedWithText != 0 || keptWithText == 0 {
			t.Fatalf("text kept for a deleted source: %d; texts kept in all: %d", deletedWithText, keptWithText)
		}
	} else {
		// One more pass after everything: nothing of the withdrawn consent is kept.
		if _, err := sweeper.Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		var kept int
		f.scan(&kept, `SELECT count(*) FROM p_00000000000040008000000000000001.monitoring_turn_results WHERE rationale IS NOT NULL`)
		if kept != 0 {
			t.Fatalf("%d texts are still stored after the withdrawal, the deletes and the sweep", kept)
		}
	}
	var scores int
	f.scan(&scores, `SELECT count(*) FROM p_00000000000040008000000000000001.monitoring_turn_results WHERE score IS NOT NULL`)
	if scores == 0 {
		t.Fatal("the run stored no result at all: the test proved nothing")
	}
}
