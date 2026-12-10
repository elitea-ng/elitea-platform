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

	safetyapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
)

const (
	reviewedEventID = "5b7c9d1e-2f3a-4b5c-8d6e-7f8091a2b3c4"
	reviewerUser    = "42"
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
	if review.SuspensionID > 0 {
		out.SuspensionID = &review.SuspensionID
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
	return safetyapp.Suspension{ID: 77, Target: request.Target, Reason: request.Reason}, nil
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
	return &fakeReviews{signal: ReviewedSignal{ID: 9001, EventID: reviewedEventID, ProjectID: 7, AgentID: 31, NamesPerson: true}}
}

func reviewRouter(store ReviewStore, suspender Suspender) http.Handler {
	r := chi.NewRouter()
	NewReviewHandler(store, suspender, headerHolds(safetyapp.Permission)).MountAdmin(r, gate(PermissionReview))
	return r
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
			annotation.EntityID == nil || *annotation.EntityID != 9001 ||
			!strings.Contains(annotation.EntityName, reviewedEventID) || !strings.Contains(annotation.EntityName, "state:"+state) ||
			annotation.ReasonCode != "test_traffic" || annotation.ProjectID == nil || *annotation.ProjectID != 7 {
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
		if row.ReviewerID != 42 || row.Note != note || row.Action != "" {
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
			permissions: []string{PermissionReview, safetyapp.Permission}})
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d (%s)", action, rec.Code, rec.Body)
		}
		if annotation.Action != AuditActionPrefix+action || annotation.EntityID == nil || *annotation.EntityID != 9001 ||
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
	if byAction[ActionSuspendAgent].SuspensionID != 77 {
		t.Fatalf("suspend_agent row %+v, want the suspension id", byAction[ActionSuspendAgent])
	}
	if len(suspender.created) != 1 {
		t.Fatalf("%d suspensions, want 1", len(suspender.created))
	}
	got := suspender.created[0]
	if got.Target != (safetyapp.Target{Scope: safetyapp.ScopeAgent, ProjectID: 7, ApplicationID: 31}) ||
		!strings.Contains(got.Reason, reviewedEventID) {
		t.Fatalf("suspension %+v, want agent 31 of project 7 naming the signal", got)
	}
	if actor := suspender.actors[0]; actor.UserID != 42 || !actor.PlatformAdmin {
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
	store.signal.AgentID, store.signal.NamesPerson = 0, false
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
	store.signal.AgentID = 31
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
	suspender.err = &safetyapp.AlreadySuspendedError{Existing: safetyapp.Suspension{ID: 77, Reason: suspender.created[0].Reason}}
	rec, annotation := serveRule(t, h, call)
	if rec.Code != http.StatusOK || len(store.rows) != 1 || store.rows[0].SuspensionID != 77 {
		t.Fatalf("retry: status %d (%s), rows %+v", rec.Code, rec.Body, store.rows)
	}
	if annotation.Action != AuditActionPrefix+ActionSuspendAgent {
		t.Fatalf("retry annotated %+v", annotation)
	}
	// Another suspension of the agent (not this signal's) still answers 409.
	suspender.err = &safetyapp.AlreadySuspendedError{Existing: safetyapp.Suspension{ID: 78, Reason: "manual"}}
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
