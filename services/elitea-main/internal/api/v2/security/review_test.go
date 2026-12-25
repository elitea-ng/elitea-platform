package security

// The triage routes (ADR-0058 E5.5a, issue 2407) over fakes: the review
// gate, the bounds of a note and a reason code, the audit annotation (the
// signal id, the state and the reason code; never the note), each action's
// row and annotation, and the extra safety.suspend of suspend_agent.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	safetyapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/response"
)

const (
	reviewedEventID = "5b7c9d1e-2f3a-4b5c-8d6e-7f8091a2b3c4"
	reviewerUser    = "00000000-0000-0000-0000-000000000042"
)

// fakeReviews holds one signal and the rows appended to it.
type fakeReviews struct {
	mu      sync.Mutex
	signal  ReviewedSignal
	rows    []NewReview
	failing error
}

func (f *fakeReviews) ReviewedSignal(_ context.Context, eventID string) (ReviewedSignal, error) {
	if eventID != f.signal.EventID {
		return ReviewedSignal{}, ErrNotFound
	}
	return f.signal, nil
}

func (f *fakeReviews) AppendReview(_ context.Context, review NewReview) (Review, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failing != nil {
		return Review{}, f.failing
	}
	f.rows = append(f.rows, review)
	state := review.State
	if state == "" {
		state = TriageAcknowledged
		for _, r := range f.rows[:len(f.rows)-1] {
			if r.State != "" {
				state = r.State
			}
		}
	}
	out := Review{SignalID: review.Signal.EventID, State: state, CreatedAt: time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)}
	if review.ReasonCode != "" {
		out.ReasonCode = &review.ReasonCode
	}
	if review.Note != "" {
		out.Note = &review.Note
	}
	if review.Action != "" {
		out.Action = &review.Action
	}
	if review.SuspensionID.Valid() {
		out.SuspensionID = &review.SuspensionID
	}
	if review.ResponseID.Valid() {
		out.ResponseID = &review.ResponseID
	}
	return out, nil
}

// fakeSuspender records the suspensions it was asked for.
type fakeSuspender struct {
	created []safetyapp.CreateRequest
	actors  []safetyapp.Actor
	err     error
}

func (f *fakeSuspender) Create(_ context.Context, actor safetyapp.Actor, request safetyapp.CreateRequest) (safetyapp.Suspension, error) {
	if f.err != nil {
		return safetyapp.Suspension{}, f.err
	}
	f.created = append(f.created, request)
	f.actors = append(f.actors, actor)
	return safetyapp.Suspension{ID: objectids.V4FromTestNumber[objectids.ObjectID](77), Target: request.Target, Reason: request.Reason}, nil
}

// headerHolds answers the safety.suspend check from the test's permission
// header, as the gate does.
func headerHolds(permission string) HoldsCentral {
	return func(r *http.Request, _ string) (bool, error) {
		for _, p := range strings.Split(r.Header.Get("X-Test-Permissions"), ",") {
			if p == permission {
				return true, nil
			}
		}
		return false, nil
	}
}

func newFakeReviews() *fakeReviews {
	return &fakeReviews{signal: ReviewedSignal{ID: 9001, EventID: reviewedEventID, ProjectID: objectids.ProjectIDFromTestNumber(uint64(7)), AgentID: objectids.ApplicationIDFromTestNumber(uint64(31)), NamesPerson: true}}
}

func reviewRouter(store ReviewStore, suspender Suspender) http.Handler {
	return reviewRouterWith(store, suspender, &fakeThrottler{})
}

func reviewRouterWith(store ReviewStore, suspender Suspender, throttler Throttler) http.Handler {
	r := chi.NewRouter()
	NewReviewHandler(store, suspender, headerHolds(safetyapp.Permission)).
		WithThrottle(throttler, headerHolds(adminaccess.LLMPolicyManage)).
		MountAdmin(r, gate(PermissionReview))
	return r
}

// fakeThrottler records the manual starts it was asked for.
type fakeThrottler struct {
	started []response.ManualStart
	err     error
}

func (f *fakeThrottler) StartManual(_ context.Context, m response.ManualStart) (response.Response, error) {
	if f.err != nil {
		return response.Response{}, f.err
	}
	f.started = append(f.started, m)
	return response.Response{ID: objectids.V4FromTestNumber[objectids.ObjectID](55), Kind: m.Kind}, nil
}

func reviewPath() string { return "/security_signals/" + reviewedEventID + "/review" }

func actionPath(action string) string {
	return "/security_signals/" + reviewedEventID + "/actions/" + action
}

func TestReviewRoutesNeedTheReviewPermissionAndAUser(t *testing.T) {
	h := reviewRouter(newFakeReviews(), &fakeSuspender{})
	body := `{"state":"acknowledged","reason_code":"other"}`
	for _, tc := range []struct {
		name string
		call ruleCall
		want int
	}{
		{"no permission", ruleCall{method: http.MethodPut, path: reviewPath(), body: body, user: reviewerUser,
			permissions: []string{PermissionView}}, http.StatusForbidden},
		{"no user", ruleCall{method: http.MethodPut, path: reviewPath(), body: body,
			permissions: []string{PermissionReview}}, http.StatusUnauthorized},
		{"unknown signal", ruleCall{method: http.MethodPut, path: "/security_signals/" + "0b0c2d4e-6f70-4182-93a4-b5c6d7e8f901" + "/review",
			body: body, user: reviewerUser, permissions: []string{PermissionReview}}, http.StatusNotFound},
		{"not a signal id", ruleCall{method: http.MethodPut, path: "/security_signals/not-a-uuid/review",
			body: body, user: reviewerUser, permissions: []string{PermissionReview}}, http.StatusNotFound},
		{"unknown action", ruleCall{method: http.MethodPost, path: actionPath("delete_signal"),
			user: reviewerUser, permissions: []string{PermissionReview}}, http.StatusNotFound},
	} {
		if rec, _ := serveRule(t, h, tc.call); rec.Code != tc.want {
			t.Fatalf("%s: status %d, want %d (%s)", tc.name, rec.Code, tc.want, rec.Body)
		}
	}
}

func TestAReviewRefusesALongNoteAReasonOutsideTheListAndControlCharacters(t *testing.T) {
	store := newFakeReviews()
	h := reviewRouter(store, &fakeSuspender{})
	for name, body := range map[string]string{
		"note over 500":     `{"state":"resolved","reason_code":"other","note":"` + strings.Repeat("a", MaxNoteLength+1) + `"}`,
		"reason code":       `{"state":"resolved","reason_code":"bored"}`,
		"no reason code":    `{"state":"resolved"}`,
		"state":             `{"state":"closed","reason_code":"other"}`,
		"control character": `{"state":"resolved","reason_code":"other","note":"line one\u0007"}`,
		"trailing object":   `{"state":"resolved","reason_code":"other"}{"x":1}`,
		"trailing garbage":  `{"state":"resolved","reason_code":"other"} x`,
		"unknown field":     `{"state":"resolved","reason_code":"other","reviewer":"someone"}`,
		"empty body":        ``,
	} {
		rec, _ := serveRule(t, h, ruleCall{method: http.MethodPut, path: reviewPath(), body: body,
			user: reviewerUser, permissions: []string{PermissionReview}})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status %d, want 400 (%s)", name, rec.Code, rec.Body)
		}
	}
	// A note of exactly 500 characters, multi-byte ones included, is taken.
	note := strings.Repeat("é", MaxNoteLength)
	rec, _ := serveRule(t, h, ruleCall{method: http.MethodPut, path: reviewPath(),
		body: `{"state":"resolved","reason_code":"other","note":"` + note + `"}`, user: reviewerUser, permissions: []string{PermissionReview}})
	if rec.Code != http.StatusOK {
		t.Fatalf("a 500-character note: status %d (%s)", rec.Code, rec.Body)
	}
	for _, action := range []string{ActionOpenUser, ActionFalsePositive} {
		rec, _ := serveRule(t, h, ruleCall{method: http.MethodPost, path: actionPath(action),
			body: `{"reason_code":"bored"}`, user: reviewerUser, permissions: []string{PermissionReview}})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s with a reason outside the list: status %d", action, rec.Code)
		}
	}
	if len(store.rows) != 1 {
		t.Fatalf("%d rows written, want only the valid review's", len(store.rows))
	}
}

func TestAReviewWritesItsRowAndAnnotatesWithoutTheNote(t *testing.T) {
	store := newFakeReviews()
	h := reviewRouter(store, &fakeSuspender{})
	const note = "Checked with the agent owner: a planned load test"
	for _, state := range reviewStates {
		rec, annotation := serveRule(t, h, ruleCall{method: http.MethodPut, path: reviewPath(),
			body:        `{"state":"` + state + `","reason_code":"test_traffic","note":"` + note + `"}`,
			user:        reviewerUser,
			permissions: []string{PermissionReview}})
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d (%s)", state, rec.Code, rec.Body)
		}
		var got Review
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.State != state || got.SignalID != reviewedEventID || got.ReasonCode == nil || *got.ReasonCode != "test_traffic" {
			t.Fatalf("%s: answer %+v", state, got)
		}
		if annotation.Action != AuditActionReviewed || annotation.EntityType != "security_signal" ||
			annotation.EntityGUID == nil || annotation.EntityGUID.String() != reviewedEventID ||
			!strings.Contains(annotation.EntityName, reviewedEventID) || !strings.Contains(annotation.EntityName, "state:"+state) ||
			annotation.ReasonCode != "test_traffic" || annotation.ProjectID == nil || *annotation.ProjectID != objectids.ProjectIDFromTestNumber(uint64(7)) {
			t.Fatalf("%s: annotation %+v", state, annotation)
		}
		if raw, _ := json.Marshal(annotation); strings.Contains(string(raw), "load test") {
			t.Fatalf("%s: the annotation carries the note: %s", state, raw)
		}
	}
	if len(store.rows) != len(reviewStates) {
		t.Fatalf("%d rows, want one per review", len(store.rows))
	}
	for _, row := range store.rows {
		if row.ReviewerID != objectids.UserIDFromTestNumber(42) || row.Note != note || row.Action != "" {
			t.Fatalf("row %+v", row)
		}
	}
}

func TestEachActionWritesARowAndAnAuditAnnotationWithTheSignalID(t *testing.T) {
	store := newFakeReviews()
	suspender := &fakeSuspender{}
	h := reviewRouter(store, suspender)
	for _, action := range Actions {
		rec, annotation := serveRule(t, h, ruleCall{method: http.MethodPost, path: actionPath(action), user: reviewerUser,
			permissions: []string{PermissionReview, safetyapp.Permission, adminaccess.LLMPolicyManage}})
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d (%s)", action, rec.Code, rec.Body)
		}
		if annotation.Action != AuditActionPrefix+action || annotation.EntityGUID == nil || annotation.EntityGUID.String() != reviewedEventID ||
			!strings.Contains(annotation.EntityName, reviewedEventID) {
			t.Fatalf("%s: annotation %+v", action, annotation)
		}
	}
	if len(store.rows) != len(Actions) {
		t.Fatalf("%d rows, want one per action", len(store.rows))
	}
	byAction := map[string]NewReview{}
	for _, row := range store.rows {
		byAction[row.Action] = row
	}
	if byAction[ActionFalsePositive].State != TriageFalsePositive {
		t.Fatalf("false_positive row %+v", byAction[ActionFalsePositive])
	}
	if byAction[ActionOpenUser].State != "" || byAction[ActionSuspendAgent].State != "" {
		t.Fatal("an action that is not a state change set a state")
	}
	if byAction[ActionThrottleUser].ResponseID != objectids.V4FromTestNumber[objectids.ObjectID](55) || byAction[ActionThrottleUser].State != "" {
		t.Fatalf("throttle_user row %+v, want the response id", byAction[ActionThrottleUser])
	}
	if byAction[ActionSuspendAgent].SuspensionID != objectids.V4FromTestNumber[objectids.ObjectID](77) {
		t.Fatalf("suspend_agent row %+v, want the suspension id", byAction[ActionSuspendAgent])
	}
	if len(suspender.created) != 1 {
		t.Fatalf("%d suspensions, want 1", len(suspender.created))
	}
	got := suspender.created[0]
	if got.Target != (safetyapp.Target{Scope: safetyapp.ScopeAgent, ProjectID: objectids.ProjectIDFromTestNumber(uint64(7)), ApplicationID: objectids.ApplicationIDFromTestNumber(uint64(31))}) ||
		!strings.Contains(got.Reason, reviewedEventID) {
		t.Fatalf("suspension %+v, want agent 31 of project 7 naming the signal", got)
	}
	if actor := suspender.actors[0]; actor.UserID != objectids.UserIDFromTestNumber(42) || !actor.PlatformAdmin {
		t.Fatalf("suspension actor %+v", actor)
	}
}

func TestSuspendAgentWithoutSafetySuspendIsRefusedAndSuspendsNothing(t *testing.T) {
	store := newFakeReviews()
	suspender := &fakeSuspender{}
	h := reviewRouter(store, suspender)
	rec, annotation := serveRule(t, h, ruleCall{method: http.MethodPost, path: actionPath(ActionSuspendAgent),
		user: reviewerUser, permissions: []string{PermissionReview}})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status %d, want 403 (%s)", rec.Code, rec.Body)
	}
	if len(suspender.created) != 0 || len(store.rows) != 0 {
		t.Fatalf("a refused suspend wrote %d suspensions and %d rows", len(suspender.created), len(store.rows))
	}
	if annotation.Action != "" {
		t.Fatalf("a refused suspend annotated %+v", annotation)
	}
}

func TestActionsOnASignalWithoutAnAgentOrAPerson(t *testing.T) {
	store := newFakeReviews()
	store.signal.AgentID, store.signal.NamesPerson = objectids.ApplicationIDFromTestNumber(uint64(0)), false
	suspender := &fakeSuspender{}
	h := reviewRouter(store, suspender)
	for _, action := range []string{ActionSuspendAgent, ActionOpenUser} {
		rec, _ := serveRule(t, h, ruleCall{method: http.MethodPost, path: actionPath(action), user: reviewerUser,
			permissions: []string{PermissionReview, safetyapp.Permission}})
		if rec.Code != http.StatusConflict {
			t.Fatalf("%s: status %d, want 409", action, rec.Code)
		}
	}
	if len(suspender.created) != 0 || len(store.rows) != 0 {
		t.Fatal("an action on a signal that names nothing wrote something")
	}
	// An agent already suspended answers 409 and writes no row.
	store.signal.AgentID = objectids.ApplicationIDFromTestNumber(uint64(31))
	suspender.err = &safetyapp.AlreadySuspendedError{}
	rec, _ := serveRule(t, h, ruleCall{method: http.MethodPost, path: actionPath(ActionSuspendAgent), user: reviewerUser,
		permissions: []string{PermissionReview, safetyapp.Permission}})
	if rec.Code != http.StatusConflict || len(store.rows) != 0 {
		t.Fatalf("already suspended: status %d, rows %d", rec.Code, len(store.rows))
	}
}

// A suspend whose review row could not be stored leaves the suspension in
// place; the retry finds that suspension (made from this signal) and
// records the row against it instead of answering 409.
func TestASuspendRetryAfterAFailedWriteRecordsTheRow(t *testing.T) {
	store := newFakeReviews()
	store.failing = errors.New("database is gone")
	suspender := &fakeSuspender{}
	h := reviewRouter(store, suspender)
	call := ruleCall{method: http.MethodPost, path: actionPath(ActionSuspendAgent), user: reviewerUser,
		permissions: []string{PermissionReview, safetyapp.Permission}}
	if rec, _ := serveRule(t, h, call); rec.Code != http.StatusInternalServerError || len(suspender.created) != 1 {
		t.Fatalf("first try: status %d, suspensions %d", rec.Code, len(suspender.created))
	}
	store.failing = nil
	suspender.err = &safetyapp.AlreadySuspendedError{Existing: safetyapp.Suspension{ID: objectids.V4FromTestNumber[objectids.ObjectID](77), Reason: suspender.created[0].Reason}}
	rec, annotation := serveRule(t, h, call)
	if rec.Code != http.StatusOK || len(store.rows) != 1 || store.rows[0].SuspensionID != objectids.V4FromTestNumber[objectids.ObjectID](77) {
		t.Fatalf("retry: status %d (%s), rows %+v", rec.Code, rec.Body, store.rows)
	}
	if annotation.Action != AuditActionPrefix+ActionSuspendAgent {
		t.Fatalf("retry annotated %+v", annotation)
	}
	// Another suspension of the agent (not this signal's) still answers 409.
	suspender.err = &safetyapp.AlreadySuspendedError{Existing: safetyapp.Suspension{ID: objectids.V4FromTestNumber[objectids.ObjectID](78), Reason: "manual"}}
	if rec, _ := serveRule(t, h, call); rec.Code != http.StatusConflict || len(store.rows) != 1 {
		t.Fatalf("someone else's suspension: status %d, rows %d", rec.Code, len(store.rows))
	}
}

func TestAReviewThatCannotBeStoredAnswers500AndAnnotatesNothing(t *testing.T) {
	store := newFakeReviews()
	store.failing = errors.New("database is gone")
	h := reviewRouter(store, &fakeSuspender{})
	rec, annotation := serveRule(t, h, ruleCall{method: http.MethodPut, path: reviewPath(),
		body: `{"state":"resolved","reason_code":"other"}`, user: reviewerUser, permissions: []string{PermissionReview}})
	if rec.Code != http.StatusInternalServerError || annotation.Action != "" {
		t.Fatalf("status %d, annotation %+v", rec.Code, annotation)
	}
}

func TestANilReviewStoreAnswers503(t *testing.T) {
	h := reviewRouter(nil, nil)
	rec, _ := serveRule(t, h, ruleCall{method: http.MethodPut, path: reviewPath(),
		body: `{"state":"resolved","reason_code":"other"}`, user: reviewerUser, permissions: []string{PermissionReview}})
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503", rec.Code)
	}
}

// E5.14a (#2416): throttle_user also needs llm.policy.manage; without it
// nothing starts. The bounds go to the engine; a refusal of the engine (an
// affected person, a person already throttled, out of bounds) writes no row.
func TestThrottleUserNeedsThePolicyPermissionAndMapsTheEngineRefusals(t *testing.T) {
	store := newFakeReviews()
	throttler := &fakeThrottler{}
	h := reviewRouterWith(store, &fakeSuspender{}, throttler)
	call := ruleCall{method: http.MethodPost, path: actionPath(ActionThrottleUser), user: reviewerUser,
		body: `{"duration_seconds":600,"requests_per_min":3}`, permissions: []string{PermissionReview}}
	if rec, _ := serveRule(t, h, call); rec.Code != http.StatusForbidden || len(throttler.started) != 0 || len(store.rows) != 0 {
		t.Fatalf("without llm.policy.manage: status %d, starts %d, rows %d", rec.Code, len(throttler.started), len(store.rows))
	}
	call.permissions = []string{PermissionReview, adminaccess.LLMPolicyManage}
	rec, _ := serveRule(t, h, call)
	if rec.Code != http.StatusOK || len(throttler.started) != 1 {
		t.Fatalf("status %d (%s), starts %d", rec.Code, rec.Body, len(throttler.started))
	}
	got := throttler.started[0]
	if got.SignalEventID != reviewedEventID || got.Kind != response.KindThrottleUser || got.OperatorID != objectids.UserIDFromTestNumber(42) ||
		got.Binding.DurationSeconds == nil || *got.Binding.DurationSeconds != 600 ||
		got.Binding.RequestsPerMin == nil || *got.Binding.RequestsPerMin != 3 {
		t.Fatalf("manual start %+v", got)
	}
	var answer Review
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil || answer.ResponseID == nil || *answer.ResponseID != objectids.V4FromTestNumber[objectids.ObjectID](55) {
		t.Fatalf("answer %s", rec.Body)
	}
	for name, test := range map[string]struct {
		err  error
		want int
	}{
		"affected":       {response.ErrAffected, http.StatusConflict},
		"no person":      {response.ErrNoSubject, http.StatusConflict},
		"already active": {response.ErrAlreadyActive, http.StatusConflict},
		"out of bounds":  {response.ErrInvalid, http.StatusBadRequest},
		"no gateway":     {response.ErrUnavailable, http.StatusServiceUnavailable},
		"database":       {errors.New("down"), http.StatusInternalServerError},
	} {
		throttler.err = test.err
		rows := len(store.rows)
		if rec, _ := serveRule(t, h, call); rec.Code != test.want || len(store.rows) != rows {
			t.Errorf("%s: status %d, want %d; rows %d -> %d", name, rec.Code, test.want, rows, len(store.rows))
		}
	}
	// A retry of this reviewer's own start (its review row was not stored)
	// records the row against the throttle that stood.
	throttler.err = &response.AlreadyStartedError{Existing: response.Response{ID: objectids.V4FromTestNumber[objectids.ObjectID](77)}}
	rows := len(store.rows)
	rec, _ = serveRule(t, h, call)
	if rec.Code != http.StatusOK || len(store.rows) != rows+1 {
		t.Fatalf("retry: status %d (%s), rows %d -> %d", rec.Code, rec.Body, rows, len(store.rows))
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil || answer.ResponseID == nil || *answer.ResponseID != objectids.V4FromTestNumber[objectids.ObjectID](77) {
		t.Fatalf("retry answer %s", rec.Body)
	}
	// The bounds belong to throttle_user only.
	throttler.err = nil
	rec, _ = serveRule(t, h, ruleCall{method: http.MethodPost, path: actionPath(ActionOpenUser), user: reviewerUser,
		body: `{"duration_seconds":600}`, permissions: []string{PermissionReview, adminaccess.LLMPolicyManage}})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("open_user with a duration: status %d", rec.Code)
	}
	// No engine: 503.
	h = reviewRouterWith(store, &fakeSuspender{}, nil)
	if rec, _ := serveRule(t, h, call); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no engine: status %d", rec.Code)
	}
}
