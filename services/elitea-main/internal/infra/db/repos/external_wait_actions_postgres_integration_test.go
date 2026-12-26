package repos

// Check now, Continue now, the waiting card's list, the live event of a poll,
// the resume line and the webhook re-check, against a real PostgreSQL (ADR-0045
// Amendment 1, A1.7 and A1.8; issues 4122 and 4123). Requires
// ELITEA_TEST_DATABASE_URL; every test skips without it.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/conditionwait"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/externalwait"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/githubci"
)

// stubToolkits resolves one GitHub toolkit with a token; stubGitHub answers the
// fake CI the test sets.
type stubToolkits struct{ source githubci.Source }

func (s stubToolkits) Toolkit(context.Context, objectids.ProjectID, objectids.UserID, objectids.ToolkitID) (conditionwait.Toolkit, error) {
	return conditionwait.Toolkit{ID: objectids.ToolkitIDFromTestNumber(5), Type: "github", Source: s.source}, nil
}

type stubGitHub struct {
	mu    sync.Mutex
	runs  []externalwait.CheckRun
	opens int
}

func (g *stubGitHub) set(runs ...externalwait.CheckRun) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runs = runs
}

func (g *stubGitHub) Open(context.Context, objectids.ProjectID, githubci.Source, string) (conditionwait.Session, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.opens++
	return &stubSession{g}, nil
}

func (g *stubGitHub) OpenWithToken(context.Context, objectids.ProjectID, *url.URL, string, string, time.Time, bool) (conditionwait.Session, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.opens++
	return &stubSession{g}, nil
}

func (g *stubGitHub) RevokeToken(context.Context, *url.URL, string, time.Time) {}

type stubSession struct{ g *stubGitHub }

func (s *stubSession) PullRequest(context.Context, int64, string) (githubci.PullHead, githubci.Answer, error) {
	return githubci.PullHead{SHA: waitSHA, BaseBranch: "main"}, githubci.Answer{}, nil
}
func (s *stubSession) Commit(context.Context, string) (string, githubci.Answer, error) {
	return waitSHA, githubci.Answer{}, nil
}
func (s *stubSession) RequiredChecks(context.Context, string) ([]string, githubci.Answer, error) {
	return nil, githubci.Answer{}, nil
}
func (s *stubSession) Snapshot(_ context.Context, sha string, _ githubci.ETags, _ *externalwait.Snapshot) (externalwait.Snapshot, githubci.ETags, githubci.Answer, error) {
	s.g.mu.Lock()
	defer s.g.mu.Unlock()
	return externalwait.Snapshot{SHA: sha, CheckRuns: append([]externalwait.CheckRun(nil), s.g.runs...)}, githubci.ETags{}, githubci.Answer{}, nil
}
func (s *stubSession) Close() {}

type stubSettings struct{}

func (stubSettings) Get(context.Context) (externalwait.Settings, error) {
	return externalwait.DefaultSettings(), nil
}

type stubSuspensions struct{ on bool }

func (s *stubSuspensions) Check(context.Context, safety.Subject) error {
	if s.on {
		return &safety.SuspendedError{}
	}
	return nil
}

type countKicks struct{ n int }

func (k *countKicks) Kick() { k.n++ }

type actionHarness struct {
	*waitHarness
	service     *conditionwait.Service
	github      *stubGitHub
	suspensions *stubSuspensions
	kicks       *countKicks
}

func newActionHarness(t *testing.T) *actionHarness {
	t.Helper()
	h := &actionHarness{waitHarness: newWaitHarness(t), github: &stubGitHub{}, suspensions: &stubSuspensions{}, kicks: &countKicks{}}
	source, err := githubci.SourceFromSettings(map[string]any{"repository": "owner/name",
		"github_configuration": map[string]any{"base_url": "https://api.github.com", "access_token": "t"}})
	if err != nil {
		t.Fatal(err)
	}
	h.service, err = conditionwait.NewService(conditionwait.Config{Store: h.waits, Actions: h.waits, Poller: h.waits,
		Toolkits: stubToolkits{source: source}, GitHub: h.github, Suspensions: h.suspensions, Settings: stubSettings{},
		Resumes: h.kicks, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func (h *actionHarness) selector(actor objectids.UserID, response string) conditionwait.Selector {
	return conditionwait.Selector{ProjectID: h.project, ActorUserID: actor, ResponseMessageID: response}
}

// parked inserts and arms one wait on a fresh response.
func (h *actionHarness) parked() (response, waitID string) {
	h.t.Helper()
	response = h.newResponse()
	waitID, refusal := h.insert(response, "toolkit:1:5", 25)
	if refusal != "" {
		h.t.Fatalf("refused %q", refusal)
	}
	h.arm(response, waitID)
	return response, waitID
}

func (h *actionHarness) addParticipant(user objectids.UserID) {
	h.exec(h.sql(`
WITH participant AS (
  INSERT INTO p_00000000000000000000000000000001.chat_participants (id, entity_name, entity_meta)
  VALUES (gen_random_uuid(), 'user', jsonb_build_object('id', $2::uuid, 'user_name', 'Pat Participant')) RETURNING id)
INSERT INTO p_00000000000000000000000000000001.chat_participant_mapping (conversation_id, participant_id, created_at)
SELECT $1, id, now() AT TIME ZONE 'UTC' FROM participant`), h.conversationID, user)
}

// TestPostgresWaitActionsAuthorizeLikeTheLedger: Check now and the list are for
// a user participant, Continue now for the people who may answer the run's
// cards; a project member outside the conversation can do neither.
func TestPostgresWaitActionsAuthorizeLikeTheLedger(t *testing.T) {
	h := newActionHarness(t)
	ctx := t.Context()
	response, waitID := h.parked()
	// 9 is a project member with both permissions and is not in the
	// conversation (the project administrator of the issue).
	if _, err := h.service.Waits(ctx, h.selector(objectids.UserIDFromTestNumber(9), response)); !errors.Is(err, conditionwait.ErrNotAllowed) {
		t.Fatalf("list by a non-participant = %v", err)
	}
	if _, err := h.service.CheckNow(ctx, h.selector(objectids.UserIDFromTestNumber(9), response), waitID); !errors.Is(err, conditionwait.ErrNotAllowed) {
		t.Fatalf("check now by a non-participant = %v", err)
	}
	if _, err := h.service.ContinueNow(ctx, h.selector(objectids.UserIDFromTestNumber(9), response), waitID); !errors.Is(err, conditionwait.ErrNotAllowed) {
		t.Fatalf("continue now by a non-participant = %v", err)
	}
	// A participant who is neither the conversation's nor the question's
	// author may look and check, and may not continue.
	h.addParticipant(objectids.UserIDFromTestNumber(9))
	waits, err := h.service.Waits(ctx, h.selector(objectids.UserIDFromTestNumber(9), response))
	if err != nil || len(waits) != 1 || waits[0].CanContinue || waits[0].WaitID != waitID {
		t.Fatalf("participant list = %+v %v", waits, err)
	}
	if _, err := h.service.ContinueNow(ctx, h.selector(objectids.UserIDFromTestNumber(9), response), waitID); !errors.Is(err, conditionwait.ErrNotAllowed) {
		t.Fatalf("continue now by a non-author participant = %v", err)
	}
	// The question's author may continue; so may the conversation's author.
	for _, author := range []objectids.UserID{objectids.UserIDFromTestNumber(8), objectids.UserIDFromTestNumber(7)} {
		listed, err := h.service.Waits(ctx, h.selector(author, response))
		if err != nil || len(listed) != 1 || !listed[0].CanContinue {
			t.Fatalf("author %s list = %+v %v", author, listed, err)
		}
	}
	// Another response's wait id is not found, not forbidden.
	other := h.newResponse()
	if _, err := h.service.CheckNow(ctx, h.selector(objectids.UserIDFromTestNumber(8), other), waitID); !errors.Is(err, conditionwait.ErrWaitNotFound) {
		t.Fatalf("a wait of another response = %v", err)
	}
	if n := h.count(`SELECT count(*) FROM elitea_runtime.external_waits WHERE state = 'WAITING' AND check_requested_at IS NOT NULL`); n != 0 {
		t.Fatalf("a refused call took the check slot: %d", n)
	}
}

// TestPostgresCheckNowPollsOncePerMinuteAndIsAudited: one poll at once, the
// target's next poll counted from now, a second click inside the minute is a
// 429's TooSoonError with the time left, and the audit event names the person.
func TestPostgresCheckNowPollsOncePerMinuteAndIsAudited(t *testing.T) {
	h := newActionHarness(t)
	ctx := t.Context()
	response, waitID := h.parked()
	h.github.set(externalwait.CheckRun{ID: 1, Name: "lint", Status: "completed", Conclusion: "success"},
		externalwait.CheckRun{ID: 2, Name: "go-test", Status: "in_progress"})
	// The target is far from due: Check now does not wait for it.
	h.exec(`UPDATE elitea_runtime.external_condition_targets SET next_poll_at = clock_timestamp() + interval '4 minutes'`)
	result, err := h.service.CheckNow(ctx, h.selector(objectids.UserIDFromTestNumber(7), response), waitID)
	if err != nil || result.Decided || result.Progress == nil || result.Progress.Total != 2 || result.Progress.Running != 1 ||
		result.LastCheckedAt.IsZero() {
		t.Fatalf("check now = %+v %v", result, err)
	}
	if h.github.opens != 1 {
		t.Fatalf("%d outbound polls", h.github.opens)
	}
	var next time.Time
	if err := h.pool.QueryRow(ctx, `SELECT next_poll_at FROM elitea_runtime.external_condition_targets`).Scan(&next); err != nil ||
		!next.After(time.Now().Add(30*time.Second)) {
		t.Fatalf("the next poll is not counted from now: %v %v", next, err)
	}
	_, err = h.service.CheckNow(ctx, h.selector(objectids.UserIDFromTestNumber(7), response), waitID)
	var soon *conditionwait.TooSoonError
	if !errors.As(err, &soon) || soon.RetryAfter <= 0 || soon.RetryAfter > time.Minute || h.github.opens != 1 {
		t.Fatalf("second check now = %v (polls %d)", err, h.github.opens)
	}
	if n := h.count(`SELECT count(*) FROM elitea_runtime.security_audit_outbox WHERE event::text LIKE '%run.external_wait.check_requested%'
AND event::text LIKE '%person:00000000-0000-0000-0000-000000000007%'`); n != 1 {
		t.Fatalf("%d check_requested audit events", n)
	}
	// Done CI: the next minute's Check now resumes the run, exactly once.
	h.exec(`UPDATE elitea_runtime.external_waits SET check_requested_at = clock_timestamp() - interval '2 minutes'`)
	h.github.set(externalwait.CheckRun{ID: 1, Name: "lint", Status: "completed", Conclusion: "success"},
		externalwait.CheckRun{ID: 2, Name: "go-test", Status: "completed", Conclusion: "failure"})
	result, err = h.service.CheckNow(ctx, h.selector(objectids.UserIDFromTestNumber(8), response), waitID)
	if err != nil || !result.Decided || h.kicks.n != 1 {
		t.Fatalf("check now on a finished CI = %+v %v kicks %d", result, err, h.kicks.n)
	}
	if state, _ := h.waitState(waitID); state != "DECIDED" {
		t.Fatalf("wait %s", state)
	}
	var by string
	if err := h.pool.QueryRow(ctx, `SELECT resumed_by FROM elitea_runtime.external_waits WHERE wait_id = $1::uuid`, waitID).Scan(&by); err != nil ||
		by != "condition" {
		t.Fatalf("resumed_by = %q %v", by, err)
	}
	if n := h.count(`SELECT count(*) FROM elitea_runtime.execution_interrupt_wakes WHERE wait_id = $1::uuid`, waitID); n != 1 {
		t.Fatalf("%d wakes", n)
	}
	if _, err := h.service.CheckNow(ctx, h.selector(objectids.UserIDFromTestNumber(8), response), waitID); !errors.Is(err, conditionwait.ErrWaitNotOpen) {
		t.Fatalf("check now on a decided wait = %v", err)
	}
}

// TestPostgresContinueNowDecidesOnceAsThePerson: one DECIDED row with the
// person as actor, one wake, a double click is a replay, the resumed run
// leaves the resume line and does not count against max_continuations, and a
// suspension ends the wait instead.
func TestPostgresContinueNowDecidesOnceAsThePerson(t *testing.T) {
	h := newActionHarness(t)
	ctx := t.Context()
	response, waitID := h.parked()
	h.github.set(externalwait.CheckRun{ID: 1, Name: "lint", Status: "completed", Conclusion: "success"},
		externalwait.CheckRun{ID: 2, Name: "go-test", Status: "in_progress"})
	if _, err := h.service.CheckNow(ctx, h.selector(objectids.UserIDFromTestNumber(8), response), waitID); err != nil {
		t.Fatal(err)
	}
	first, err := h.service.ContinueNow(ctx, h.selector(objectids.UserIDFromTestNumber(8), response), waitID)
	if err != nil || first.Replay || h.kicks.n != 1 {
		t.Fatalf("continue now = %+v %v kicks %d", first, err, h.kicks.n)
	}
	again, err := h.service.ContinueNow(ctx, h.selector(objectids.UserIDFromTestNumber(8), response), waitID)
	if err != nil || !again.Replay || h.kicks.n != 1 {
		t.Fatalf("double click = %+v %v kicks %d", again, err, h.kicks.n)
	}
	if n := h.count(`SELECT count(*) FROM elitea_runtime.execution_interrupt_wakes WHERE wait_id = $1::uuid`, waitID); n != 1 {
		t.Fatalf("%d wakes after a double click", n)
	}
	key, state, system := h.cardOf(response)
	if state != "DECIDED" || system {
		t.Fatalf("card %s system %v", state, system)
	}
	if audit := h.audit(response, key); len(audit) != 2 || audit[1] != "DECIDED:2:00000000-0000-0000-0000-000000000008" {
		t.Fatalf("ledger audit = %v", audit)
	}
	if n := h.count(`SELECT count(*) FROM elitea_runtime.security_audit_outbox WHERE event::text LIKE '%run.external_wait.resumed%'
AND event::text LIKE '%resumed_by:person%' AND event::text LIKE '%person:00000000-0000-0000-0000-000000000008%'`); n != 1 {
		t.Fatalf("%d resumed audit events with the person", n)
	}
	// The wake the admitter claims: a person's resume, uncounted, with the
	// checks as they were, pending ones marked pending.
	targets, err := h.waits.ClaimConditionWakes(ctx, 16, time.Minute, 20)
	if err != nil || len(targets) != 1 || targets[0].Turn.ResumedBy != "person" || targets[0].Turn.Counted() {
		t.Fatalf("claim = %+v %v", targets, err)
	}
	var result struct {
		Status    string `json:"status"`
		ResumedBy string `json:"resumed_by"`
		Counts    struct {
			Pending int `json:"pending"`
		} `json:"counts"`
		Checks []struct {
			Name       string `json:"name"`
			Conclusion string `json:"conclusion"`
		} `json:"checks"`
	}
	if err := json.Unmarshal([]byte(targets[0].Result), &result); err != nil || result.Status != "resumed_early" ||
		result.ResumedBy != "person" || result.Counts.Pending != 1 {
		t.Fatalf("result = %s", targets[0].Result)
	}
	// The admission transaction writes the resume line onto the response.
	resumed := h.newResponse()
	h.bindLiveClaim(resumed)
	turn := agentexecutionapp.CurrentContinueTurn{ProjectID: h.project, ActorUserID: objectids.UserIDFromTestNumber(8), ResponseMessageID: response,
		ConditionResume: &agentexecutionapp.ConditionResumeTurn{WaitID: waitID, DecisionRevision: 2, ResumedBy: "person"}}
	if err := h.repo.projects.WithinProjectTx(ctx, h.project, interruptWriteTx, func(tx sqlExecutor) error {
		return admitConditionResumeRows(ctx, tx, h.executions[resumed], turn)
	}); err != nil {
		t.Fatal(err)
	}
	var meta string
	if err := h.pool.QueryRow(ctx, h.sql(`SELECT meta::text FROM p_00000000000000000000000000000001.chat_message_group WHERE id = $1::uuid`), response).Scan(&meta); err != nil {
		t.Fatal(err)
	}
	var line struct {
		Resumes []struct {
			WaitID                 string           `json:"wait_id"`
			Status                 string           `json:"status"`
			ResumedBy              string           `json:"resumed_by"`
			PersonID               objectids.UserID `json:"person_id"`
			ContinuedAutomatically bool             `json:"continued_automatically"`
			Counts                 struct {
				Pending int `json:"pending"`
			} `json:"counts"`
		} `json:"external_wait_resumes"`
	}
	if err := json.Unmarshal([]byte(meta), &line); err != nil || len(line.Resumes) != 1 || line.Resumes[0].WaitID != waitID ||
		line.Resumes[0].Status != "resumed_early" || line.Resumes[0].ResumedBy != "person" || line.Resumes[0].PersonID != objectids.UserIDFromTestNumber(8) ||
		line.Resumes[0].ContinuedAutomatically || line.Resumes[0].Counts.Pending != 1 {
		t.Fatalf("meta = %s (%v)", meta, err)
	}
	if strings.Contains(meta, "go-test") {
		t.Fatalf("a check name reached the response meta: %s", meta)
	}

	// Under a suspension the wait ends for good, and nothing resumes.
	suspended, suspendedWait := h.parked()
	h.suspensions.on = true
	if _, err := h.service.ContinueNow(ctx, h.selector(objectids.UserIDFromTestNumber(8), suspended), suspendedWait); !errors.Is(err, conditionwait.ErrWaitNotOpen) {
		t.Fatalf("continue now under a suspension = %v", err)
	}
	if state, reason := h.waitState(suspendedWait); state != "CANCELLED" || reason != externalwait.EndSuspended {
		t.Fatalf("suspended wait %s %s", state, reason)
	}
	if n := h.count(`SELECT count(*) FROM elitea_runtime.execution_interrupt_wakes WHERE wait_id = $1::uuid`, suspendedWait); n != 0 {
		t.Fatalf("a suspended wait queued %d wakes", n)
	}
}

// recordingLive collects the project-plane events a commit owes.
type recordingLive struct {
	mu     sync.Mutex
	events []map[string]any
	types  []string
}

func (r *recordingLive) PublishInterruptEvent(_ context.Context, _ objectids.ProjectID, eventType string, payload map[string]any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events, r.types = append(r.events, payload), append(r.types, eventType)
}

// TestPostgresAPollWritesOneLiveEventPerWait: after the commit, once per poll,
// to the conversation's readers, with counts only.
func TestPostgresAPollWritesOneLiveEventPerWait(t *testing.T) {
	h := newActionHarness(t)
	ctx := t.Context()
	live := &recordingLive{}
	h.repo.SetSignals(&ExecutionInterruptSignals{Live: live})
	response, waitID := h.parked()
	h.github.set(externalwait.CheckRun{ID: 1, Name: "lint", Status: "completed", Conclusion: "success"},
		externalwait.CheckRun{ID: 2, Name: "go-test", Status: "in_progress"},
		externalwait.CheckRun{ID: 3, Name: "e2e", Status: "queued"})
	h.exec(`UPDATE elitea_runtime.external_condition_targets SET next_poll_at = clock_timestamp() - interval '1 second'`)
	passed, err := h.service.Pass(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if passed.Polled != 1 {
		t.Fatalf("pass = %+v", passed)
	}
	live.mu.Lock()
	defer live.mu.Unlock()
	if len(live.events) != 1 || live.types[0] != ExternalWaitUpdatedEventType {
		t.Fatalf("events = %v %v", live.types, live.events)
	}
	event := live.events[0]
	checks, _ := event["checks"].(map[string]any)
	audience, _ := event["audience"].([]objectids.UserID)
	if event["wait_id"] != waitID || event["root_response_id"] != response || event["conversation_id"] != h.conversation ||
		checks["total"] != 3 || checks["running"] != 2 || checks["passed"] != 1 || checks["failed"] != 0 ||
		event["last_checked_at"] == nil || len(audience) < 2 {
		t.Fatalf("event = %v", event)
	}
	if encoded, _ := json.Marshal(event); strings.Contains(string(encoded), "go-test") {
		t.Fatalf("a check name is in the live event: %s", encoded)
	}
}

// TestPostgresRecheckMovesOnlyMatchingTargetsOncePerInterval: the webhook's
// effect moves the next poll of the project's waiting target for the
// repository (any case) and commit, at most once per 30 seconds, and touches
// nothing else.
func TestPostgresRecheckMovesOnlyMatchingTargetsOncePerInterval(t *testing.T) {
	h := newActionHarness(t)
	ctx := t.Context()
	_, waitID := h.parked()
	h.exec(`UPDATE elitea_runtime.external_condition_targets SET next_poll_at = clock_timestamp() + interval '5 minutes'`)
	recheck, err := NewRecheckPool(h.pool)
	if err != nil {
		t.Fatal(err)
	}
	other := "ffffffffffffffffffffffffffffffffffffffff"
	for name, tc := range map[string]struct {
		project int64
		repo    string
		sha     string
	}{
		"another project":    {2, "owner/name", waitSHA},
		"another repository": {1, "owner/other", waitSHA},
		"another commit":     {1, "owner/name", other},
		"a malformed commit": {1, "owner/name", "abc"},
	} {
		if moved, err := recheck.Recheck(ctx, auditedProjectOf(uint64(tc.project)), tc.repo, tc.sha); err != nil || moved != 0 {
			t.Fatalf("%s moved %d %v", name, moved, err)
		}
	}
	var next time.Time
	if err := h.pool.QueryRow(ctx, `SELECT next_poll_at FROM elitea_runtime.external_condition_targets`).Scan(&next); err != nil ||
		!next.After(time.Now().Add(4*time.Minute)) {
		t.Fatalf("a non-matching event moved the poll: %v %v", next, err)
	}
	if moved, err := recheck.Recheck(ctx, h.project, "Owner/Name", waitSHA); err != nil || moved != 1 {
		t.Fatalf("matching event moved %d %v", moved, err)
	}
	if err := h.pool.QueryRow(ctx, `SELECT next_poll_at FROM elitea_runtime.external_condition_targets`).Scan(&next); err != nil ||
		next.After(time.Now().Add(time.Second)) {
		t.Fatalf("the next poll is not now: %v %v", next, err)
	}
	// 100 events in a burst: no second move inside the interval.
	moves := 0
	for range 100 {
		moved, err := recheck.Recheck(ctx, h.project, "owner/name", waitSHA)
		if err != nil {
			t.Fatal(err)
		}
		moves += moved
	}
	if moves != 0 {
		t.Fatalf("%d re-checks inside 30 s", moves)
	}
	// The interval passes: one more is allowed. Nothing decided the wait.
	h.exec(`UPDATE elitea_runtime.external_condition_targets SET recheck_requested_at = clock_timestamp() - interval '31 seconds'`)
	if moved, err := recheck.Recheck(ctx, h.project, "owner/name", waitSHA); err != nil || moved != 1 {
		t.Fatalf("after the interval moved %d %v", moved, err)
	}
	if state, _ := h.waitState(waitID); state != "WAITING" {
		t.Fatalf("a re-check decided the wait: %s", state)
	}
}

// recordingContinuer captures the continuation the admitter asks for.
type recordingContinuer struct {
	mu       sync.Mutex
	requests []agentexecutionapp.CurrentContinuationRequest
}

func (c *recordingContinuer) ContinueCurrentAgent(_ context.Context, request agentexecutionapp.CurrentContinuationRequest) (agentexecutionapp.CurrentApplicationStartOutcome, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests = append(c.requests, request)
	return agentexecutionapp.CurrentApplicationStartOutcome{Created: true}, nil
}

// TestPostgresANestedChildsWaitParksTheRunAndResumesThroughTheParent: the end
// to end of ADR-0045 A1.6 for a NESTED agent, on the Main side. A child of the
// Reviewer calls wait_for_ci; the pause is raised as ONE card naming the agent
// hierarchy; the root is parked; the poller (a real pass against the fake CI)
// finds CI done and decides the card as the system; the admitter admits ONE
// continuation of the same response, as a HITL continuation answering the
// CHILD's paused call with the tool result; and the resumed run's claim
// consumes the card.
func TestPostgresANestedChildsWaitParksTheRunAndResumesThroughTheParent(t *testing.T) {
	h := newActionHarness(t)
	ctx := t.Context()
	response := h.newResponse()
	waitID := uuid.NewString()
	run := h.run(response)
	refusal, err := h.waits.InsertWait(ctx, conditionwait.NewWait{
		WaitID: waitID, Run: run, ToolkitID: objectids.ToolkitIDFromTestNumber(5), ToolkitType: "github", ToolCallID: "call-child-wait",
		ConditionType: externalwait.ConditionCIChecksCompleted, Spec: externalwait.Spec{Repository: "owner/name", PRNumber: 7},
		WaitUntil: time.Now().Add(3 * time.Hour), MaxPerProject: 25,
		Target: conditionwait.NewTarget{Provider: "github", Host: "api.github.com", Repository: "owner/name", SHA: waitSHA,
			CredentialKey: "toolkit:1:5", NextPollAt: time.Now().Add(-time.Second)},
	})
	if err != nil || refusal != "" {
		t.Fatalf("insert = %q %v", refusal, err)
	}
	// The child's pause reaches Main with the hierarchy of the call chain.
	parentName, parentCall := "Factory Reviewer", "call-parent"
	pause := externalConditionPause{WaitID: waitID, InterruptID: "hitl_nested:child", ToolCallID: "call-child-wait",
		ToolName: "wait_for_ci", ToolkitName: "GitHub", ToolkitID: objectids.ToolkitIDFromTestNumber(5), Guardrail: "external_condition",
		ParentAgentName: &parentName, ParentAgentCallID: &parentCall,
		ParentAgentPath: []json.RawMessage{json.RawMessage(`{"name":"Factory Reviewer","call_id":"call-parent"}`)}}
	h.bindLiveClaim(response)
	if err := h.repo.projects.WithinProjectTx(ctx, h.project, interruptWriteTx, func(tx sqlExecutor) error {
		return armExternalWait(ctx, tx, executionIdentity{ExecutionID: h.executions[response], Generation: 1,
			ResponseMessageID: response}, "thread-1", pause, []byte(`{"tool_calls":3,"model_turns":2,"records_read":5}`))
	}); err != nil {
		t.Fatal(err)
	}
	key, state, _ := h.cardOf(response)
	var hierarchy string
	if err := h.pool.QueryRow(ctx, `SELECT convert_from(card_json, 'UTF8')::jsonb ->> 'parent_agent_name' FROM elitea_runtime.execution_interrupts
WHERE root_response_id = $1::uuid AND interrupt_key = $2`, response, key).Scan(&hierarchy); err != nil ||
		state != "PENDING" || hierarchy != "Factory Reviewer" {
		t.Fatalf("card %s hierarchy %q %v", state, hierarchy, err)
	}
	if n := h.count(`SELECT count(*) FROM elitea_runtime.execution_interrupt_responses
WHERE root_response_id = $1::uuid AND parked_execution_id IS NOT NULL`, response); n != 1 {
		t.Fatalf("the root is not parked: %d", n)
	}
	// The card reads its place from the list: the child sits under its parent.
	listed, err := h.service.Waits(ctx, h.selector(objectids.UserIDFromTestNumber(8), response))
	if err != nil || len(listed) != 1 || listed[0].InterruptKey != key || listed[0].ToolCallID != "call-child-wait" ||
		len(listed[0].AgentPath) != 1 || listed[0].AgentPath[0] != "Factory Reviewer" {
		t.Fatalf("list = %+v %v", listed, err)
	}
	// While it waits the card is a person's to stop or continue, not to answer.
	if _, err := h.decide(interruptOwner, response, key, "r1", "continue", `{"status":"completed"}`); err == nil {
		t.Fatal("a person answered the condition card through the decision route")
	}
	// The poller finds CI done.
	h.github.set(externalwait.CheckRun{ID: 1, Name: "lint", Status: "completed", Conclusion: "success"},
		externalwait.CheckRun{ID: 2, Name: "go-test", Status: "completed", Conclusion: "success"})
	if result, err := h.service.Pass(ctx); err != nil || result.Decided != 1 || h.kicks.n != 1 {
		t.Fatalf("poller pass = %+v %v kicks %d", result, err, h.kicks.n)
	}
	if _, state, system := h.cardOf(response); state != "DECIDED" || !system {
		t.Fatalf("card %s system %v", state, system)
	}
	// The admitter admits ONE continuation of the same response.
	continuer := &recordingContinuer{}
	admitter, err := agentexecutionapp.NewConditionResumeAdmitter(h.waits, continuer, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if created, err := admitter.Sweep(ctx); err != nil || created != 1 {
		t.Fatalf("admitter sweep = %d %v", created, err)
	}
	if created, err := admitter.Sweep(ctx); err != nil || created != 0 {
		t.Fatalf("a second sweep admitted %d %v", created, err)
	}
	continuer.mu.Lock()
	defer continuer.mu.Unlock()
	if len(continuer.requests) != 1 {
		t.Fatalf("%d continuations", len(continuer.requests))
	}
	request := continuer.requests[0]
	if request.ResponseMessageID != response || request.Kind != agentexecutionapp.CurrentContinuationHITL ||
		request.ActorUserID != objectids.UserIDFromTestNumber(8) || len(request.HITLDecisions) != 1 {
		t.Fatalf("continuation = %+v", request)
	}
	decision := request.HITLDecisions[0]
	// The child's paused call, not the root's, is what the result answers.
	if decision.InterruptID != "hitl_nested:child" || decision.ToolCallID != "call-child-wait" ||
		decision.Action != agentexecutionapp.ConditionResumeAction ||
		!strings.Contains(decision.Value, `"status":"completed"`) || !strings.Contains(decision.Value, `"outcome":"success"`) {
		t.Fatalf("decision = %+v", decision)
	}
	if request.ConditionResume == nil || request.ConditionResume.WaitID != waitID || !request.ConditionResume.Counted() ||
		request.ConditionResume.RunCaps.GetToolCalls() != 3 {
		t.Fatalf("condition resume = %+v", request.ConditionResume)
	}
}
