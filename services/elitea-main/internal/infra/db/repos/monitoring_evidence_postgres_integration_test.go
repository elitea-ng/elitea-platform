package repos

// Erasure of the chat-derived text of monitoring results over a real migrated
// database (ADR-0040 Amendment 1, A1.7; issue 4131). Requires
// ELITEA_TEST_DATABASE_URL; every test skips without it.

import (
	"context"
	"errors"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/jackc/pgx/v5"

	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agentmonitoring"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/retention"
)

// resultOf writes a run and one result with a rationale for the response of
// turn, and returns the result id.
func (f *monitoringFixture) resultOf(conversation, question, response int) int {
	var run int
	// A run is made under the consent that is the newest when it starts.
	f.scan(&run, `INSERT INTO p_1.monitoring_runs (application_id, application_version_id, mode, status, judged_count, consent_id)
VALUES (3, 9, 'history', 'finished', 1,
        (SELECT max(id) FROM elitea_lifecycle.monitoring_consents WHERE tenant_project_id = 1)) RETURNING id`)
	var id int
	f.scan(&id, `INSERT INTO p_1.monitoring_turn_results
 (run_id, conversation_id, conversation_uuid, question_group_uuid, response_group_uuid, text_digest,
  answering_version_id, label, status, score, rationale)
VALUES ($1, $2, (SELECT uuid FROM p_1.chat_conversations WHERE id = $2),
        (SELECT uuid FROM p_1.chat_message_group WHERE id = $3), (SELECT uuid FROM p_1.chat_message_group WHERE id = $4),
        decode(repeat('ab', 32), 'hex'), 9, 'User 1', 'ok', 80, 'The answer was on topic.') RETURNING id`, run, conversation, question, response)
	return id
}

func (f *monitoringFixture) rationaleOf(id int) (text *string, erasedAt *time.Time, score float64) {
	f.t.Helper()
	if err := f.pool.QueryRow(f.t.Context(), `SELECT rationale, rationale_erased_at, score FROM p_1.monitoring_turn_results WHERE id = $1`, id).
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
	mk := func(user int) (conversation, question, response, result int) {
		conversation = f.conversation(user, "elitea")
		question, response = f.turn(monitoringTurn{conversation: conversation, user: user, version: 9, agoMinutes: 5, question: "Q", answer: "A"})
		return conversation, question, response, f.resultOf(conversation, question, response)
	}
	var responseUUID string

	// One message: erased, score kept.
	c1, _, r1, res1 := mk(7)
	_, _, _, other := mk(8)
	f.scan(&responseUUID, `SELECT uuid::text FROM p_1.chat_message_group WHERE id = $1`, r1)
	if _, err := conversations.DeleteMessage(t.Context(), "1", responseUUID, "7"); err != nil {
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
	if err := conversations.DeleteMessages(t.Context(), "1", fmt.Sprint(c2)); err != nil {
		t.Fatal(err)
	}
	if text, erased, _ := f.rationaleOf(res2); text != nil || erased == nil {
		t.Fatalf("clear chat: text %v erased %v", text, erased)
	}

	// Delete the conversation.
	c3, _, _, res3 := mk(10)
	if _, err := conversations.Delete(t.Context(), "1", fmt.Sprint(c3)); err != nil {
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
	f.exec(`INSERT INTO elitea_runtime.legal_holds (scope, user_id, reason, created_by) VALUES ('user', 8, 'case', 1)`)
	sweeper := sweeperOverDatabase(t, f, store)

	// Consent active: nothing is erased.
	if _, err := sweeper.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if text, _, _ := f.rationaleOf(resFree); text == nil {
		t.Fatal("text erased under an active consent")
	}

	// Withdrawn.
	f.exec(`INSERT INTO elitea_lifecycle.monitoring_consents (tenant_project_id, state, decided_by) VALUES (1, 'revoked', 7)`)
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
	f.exec(`UPDATE elitea_runtime.legal_holds SET released_at = now(), released_by = 1`)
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
	f.exec(`UPDATE p_1.monitoring_turn_results SET created_at = now() - interval '200 days' WHERE id IN ($1, $2)`, a, b)
	f.exec(`INSERT INTO elitea_runtime.legal_holds (scope, user_id, reason, created_by) VALUES ('user', 8, 'case', 1)`)
	grantedBeforeTheTurns(f)

	if _, err := sweeperOverDatabase(t, f, store).Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	exists := func(id int) bool {
		var n int
		f.scan(&n, `SELECT count(*) FROM p_1.monitoring_turn_results WHERE id = $1`, id)
		return n == 1
	}
	if exists(a) || !exists(b) || !exists(c) {
		t.Fatalf("past the maximum kept %v, held deleted %v, fresh deleted %v", exists(a), !exists(b), !exists(c))
	}
	var runs int
	f.scan(&runs, `SELECT count(*) FROM p_1.monitoring_runs WHERE judged_count = 1`)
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
	if err := store.RunRead(t.Context(), agentmonitoring.RunReadEvent{ProjectID: 1, RunID: 12, Actor: 7, ConsentID: 3, Mode: "history"}); err != nil {
		t.Fatal(err)
	}
	if err := store.TurnViewed(t.Context(), agentmonitoring.TurnViewEvent{ProjectID: 1, RunID: 12, Viewer: 9, ConversationUUID: "00000000-0000-4000-8000-000000000001"}); err != nil {
		t.Fatal(err)
	}
	var dump string
	f.scan(&dump, `SELECT coalesce(string_agg(row_to_json(o)::text, ' '), '') FROM elitea_runtime.security_audit_outbox o`)
	for _, want := range []string{ActionHistoryRead, ActionTurnViewed, "mode:history", "consent:3", "monitoring_run:12", "user:9"} {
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

	record, changed, err := watch.AppendConsent(t.Context(), 1, "revoked", 7, "", time.Time{})
	if err != nil || !changed || record.State != "revoked" {
		t.Fatalf("withdrawal: %+v changed %v err = %v", record, changed, err)
	}
	if latest, found, err := watch.LatestConsent(t.Context(), 1); err != nil || !found || latest.State != "revoked" {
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
	if _, _, err := watch.AppendConsent(t.Context(), 1, "granted", 7, "", time.Time{}); err == nil {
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
	f.exec(`INSERT INTO elitea_lifecycle.monitoring_consents (tenant_project_id, state, decided_by) VALUES (1, 'revoked', 7)`)
	f.exec(`INSERT INTO elitea_lifecycle.monitoring_consents (tenant_project_id, state, decided_by) VALUES (1, 'granted', 7)`)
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
