package security

// The re-identification route's handler (ADR-0058 E7.3, issue 2431): a
// reason is required, every attempt is audited before it is answered, an
// attempt that cannot be audited is refused, and the answer is never cached.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

const (
	reidentifySignal    = "0b9f3c52-4c1e-4f7a-9d55-2f1c8a6e7b10"
	reidentifySurrogate = "6f1c2a9e-8b7d-4c3e-9a1f-0d2e3f4a5b6c"
)

type fakeReidentify struct {
	signal     SignalSubjects
	resolution Resolution
	auditErr   error
	resolved   []objectids.ObjectID
	records    []Reidentification
	order      []string
}

func (f *fakeReidentify) SignalSubjects(_ context.Context, eventID string) (SignalSubjects, error) {
	if eventID != f.signal.EventID {
		return SignalSubjects{}, ErrNotFound
	}
	return f.signal, nil
}

func (f *fakeReidentify) ResolveSubject(_ context.Context, surrogate string, holdID objectids.ObjectID) (Resolution, error) {
	if surrogate != reidentifySurrogate {
		return Resolution{}, errors.New("wrong surrogate")
	}
	f.order = append(f.order, "resolve")
	f.resolved = append(f.resolved, holdID)
	return f.resolution, nil
}

func (f *fakeReidentify) RecordReidentification(_ context.Context, rec Reidentification) error {
	f.order = append(f.order, "audit")
	if f.auditErr != nil {
		return f.auditErr
	}
	f.records = append(f.records, rec)
	return nil
}

func newFakeReidentify(outcome string) *fakeReidentify {
	name, email := "Ada Lovelace", "ada@example.com"
	res := Resolution{Outcome: outcome}
	if outcome == OutcomeResolved {
		res.Person = &Person{UserID: objectids.UserIDFromTestNumber(42), DisplayName: &name, Email: &email}
	}
	return &fakeReidentify{
		signal:     SignalSubjects{ID: 9, EventID: reidentifySignal, ProjectID: objectids.V4FromTestNumber[objectids.ProjectID](7), Actor: reidentifySurrogate, Author: reidentifySurrogate},
		resolution: res,
	}
}

func postReidentify(t *testing.T, h *ReidentifyHandler, body string) *httptest.ResponseRecorder {
	t.Helper()
	ctx := auth.ContextWithUser(context.Background(), auth.User{ID: "00000000-0000-0000-0000-000000000005", UserID: "00000000-0000-0000-0000-000000000005"})
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/console"+AdminReidentifyPath, strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.Reidentify(rec, req)
	return rec
}

func TestReidentifyRefusesARequestWithoutAReason(t *testing.T) {
	for name, body := range map[string]string{
		"no reason":               `{"signal_id":"` + reidentifySignal + `","role":"actor"}`,
		"empty reason":            `{"signal_id":"` + reidentifySignal + `","role":"actor","reason_code":""}`,
		"free text":               `{"signal_id":"` + reidentifySignal + `","role":"actor","reason_code":"because I want to"}`,
		"legal_hold alone":        `{"signal_id":"` + reidentifySignal + `","role":"actor","reason_code":"legal_hold"}`,
		"hold without legal_hold": `{"signal_id":"` + reidentifySignal + `","role":"actor","reason_code":"other","hold_id":"00000000-0000-0000-0000-000000000003"}`,
		"unknown role":            `{"signal_id":"` + reidentifySignal + `","role":"owner","reason_code":"other"}`,
		"unknown field":           `{"signal_id":"` + reidentifySignal + `","role":"actor","reason_code":"other","note":"x"}`,
	} {
		t.Run(name, func(t *testing.T) {
			store := newFakeReidentify(OutcomeResolved)
			rec := postReidentify(t, NewReidentifyHandler(store), body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%d %s, want 400", rec.Code, rec.Body.String())
			}
			if len(store.order) != 0 {
				t.Fatalf("a refused request reached the store: %v", store.order)
			}
			if rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("Cache-Control = %q", rec.Header().Get("Cache-Control"))
			}
		})
	}
}

func TestReidentifyAuditsBeforeItAnswers(t *testing.T) {
	store := newFakeReidentify(OutcomeResolved)
	rec := postReidentify(t, NewReidentifyHandler(store),
		`{"signal_id":"`+reidentifySignal+`","role":"author","reason_code":"incident_investigation"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", rec.Header().Get("Cache-Control"))
	}
	if strings.Join(store.order, ",") != "resolve,audit" || len(store.records) != 1 {
		t.Fatalf("order %v, records %+v", store.order, store.records)
	}
	got := store.records[0]
	if got.ResolverID != objectids.UserIDFromTestNumber(5) || got.Signal.ID != 9 || got.Role != RoleAuthor || got.ReasonCode != "incident_investigation" ||
		got.HoldID.Valid() || got.Outcome != OutcomeResolved {
		t.Fatalf("audit record %+v", got)
	}
	var answer ReidentifyAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	if answer.Outcome != OutcomeResolved || answer.Person == nil || answer.Person.UserID != objectids.UserIDFromTestNumber(42) || answer.SignalID != reidentifySignal {
		t.Fatalf("answer %+v", answer)
	}
}

func TestReidentifyRefusesWhatItCannotAudit(t *testing.T) {
	for _, outcome := range []string{OutcomeResolved, OutcomeErased, OutcomeRefused} {
		store := newFakeReidentify(outcome)
		store.auditErr = errors.New("outbox down")
		rec := postReidentify(t, NewReidentifyHandler(store),
			`{"signal_id":"`+reidentifySignal+`","role":"actor","reason_code":"user_report"}`)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s: %d, want 503", outcome, rec.Code)
		}
		if strings.Contains(rec.Body.String(), "Ada") || strings.Contains(rec.Body.String(), "ada@") {
			t.Fatalf("%s: an unaudited answer names the person: %s", outcome, rec.Body.String())
		}
	}
}

func TestReidentifyAnswersErasedAndRefused(t *testing.T) {
	erased := newFakeReidentify(OutcomeErased)
	rec := postReidentify(t, NewReidentifyHandler(erased),
		`{"signal_id":"`+reidentifySignal+`","role":"actor","reason_code":"legal_hold","hold_id":"00000000-0000-0000-0000-000000000003"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"person":null`) ||
		!strings.Contains(rec.Body.String(), `"outcome":"erased"`) {
		t.Fatalf("erased: %d %s", rec.Code, rec.Body.String())
	}
	if erased.resolved[0] != objectids.ObjectIDFromTestNumber(3) || erased.records[0].HoldID != objectids.ObjectIDFromTestNumber(3) {
		t.Fatalf("the hold did not reach the store and the audit: %v %+v", erased.resolved, erased.records)
	}
	var bodies []string
	for _, reason := range []string{"incident_investigation", "other"} {
		refused := newFakeReidentify(OutcomeRefused)
		rec := postReidentify(t, NewReidentifyHandler(refused),
			`{"signal_id":"`+reidentifySignal+`","role":"actor","reason_code":"`+reason+`"}`)
		if rec.Code != http.StatusForbidden || len(refused.records) != 1 || refused.records[0].Outcome != OutcomeRefused {
			t.Fatalf("refused %s: %d %+v", reason, rec.Code, refused.records)
		}
		bodies = append(bodies, rec.Body.String())
	}
	if bodies[0] != bodies[1] {
		t.Fatalf("two refused reasons answer different bodies: %q %q", bodies[0], bodies[1])
	}
}

func TestReidentifyNoPersonInRoleIsOneAnswer(t *testing.T) {
	store := newFakeReidentify(OutcomeResolved)
	h := NewReidentifyHandler(store)
	affected := postReidentify(t, h, `{"signal_id":"`+reidentifySignal+`","role":"affected","reason_code":"other"}`)
	unknown := postReidentify(t, h, `{"signal_id":"9c1b7c52-4c1e-4f7a-9d55-2f1c8a6e7b10","role":"actor","reason_code":"other"}`)
	malformed := postReidentify(t, h, `{"signal_id":"not-a-uuid","role":"actor","reason_code":"other"}`)
	for name, rec := range map[string]*httptest.ResponseRecorder{"affected": affected, "unknown": unknown, "malformed": malformed} {
		if rec.Code != http.StatusNotFound || rec.Body.String() != affected.Body.String() {
			t.Fatalf("%s: %d %q", name, rec.Code, rec.Body.String())
		}
	}
	// Every miss is an attempt: audited as not_found, never resolved.
	if strings.Join(store.order, ",") != "audit,audit,audit" || len(store.resolved) != 0 {
		t.Fatalf("misses: order %v, resolved %v", store.order, store.resolved)
	}
	for _, rec := range store.records {
		if rec.Outcome != OutcomeNotFound || rec.ReasonCode != "other" {
			t.Fatalf("miss audited as %+v", rec)
		}
		if event := ReidentificationEvent(rec); event.Effect != securityaudit.EffectDeny {
			t.Fatalf("a miss is audited as %s, want deny", event.Effect)
		}
	}
	if store.records[1].Signal.ID != 0 || ReidentificationEvent(store.records[1]).ResourceID != "" {
		t.Fatalf("an unknown signal names a resource: %+v", store.records[1])
	}
	// A miss that cannot be audited is refused like any other attempt.
	failing := newFakeReidentify(OutcomeResolved)
	failing.auditErr = errors.New("down")
	if rec := postReidentify(t, NewReidentifyHandler(failing), `{"signal_id":"not-a-uuid","role":"actor","reason_code":"other"}`); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unaudited miss: %d", rec.Code)
	}
}

func TestReidentifyWithoutAStoreAnswers503(t *testing.T) {
	if rec := postReidentify(t, NewReidentifyHandler(nil), `{}`); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("%d", rec.Code)
	}
}

// The person goes into the answer only: no log line names the person or
// the reason as text, and the audit event holds codes only.
func TestReidentifyLogsAndAuditsNoPerson(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	store := newFakeReidentify(OutcomeResolved)
	store.auditErr = nil
	rec := postReidentify(t, NewReidentifyHandler(store),
		`{"signal_id":"`+reidentifySignal+`","role":"actor","reason_code":"legal_hold","hold_id":"00000000-0000-0000-0000-000000000011"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	failing := newFakeReidentify(OutcomeResolved)
	failing.auditErr = errors.New("down")
	postReidentify(t, NewReidentifyHandler(failing), `{"signal_id":"`+reidentifySignal+`","role":"actor","reason_code":"other"}`)
	event := ReidentificationEvent(store.records[0])
	encoded, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	for _, never := range []string{"Ada Lovelace", "ada@example.com", `"user_id":"00000000-0000-0000-0000-000000000042"`, "user:00000000-0000-0000-0000-000000000042", reidentifySurrogate} {
		if strings.Contains(logs.String(), never) {
			t.Errorf("a log line holds %q: %s", never, logs.String())
		}
		if strings.Contains(string(encoded), never) {
			t.Errorf("the audit event holds %q: %s", never, encoded)
		}
	}
	want := []string{"reason:legal_hold", "hold:00000000-0000-0000-0000-000000000011", "role:actor", "outcome:resolved"}
	if strings.Join(event.Reasons, " ") != strings.Join(want, " ") || event.Type != securityaudit.TypeSubjectReidentified ||
		event.Action != ActionReidentifyResolve || event.PrincipalRef != "user:00000000-0000-0000-0000-000000000005" || event.ResourceID != reidentifySignal || event.Project() != objectids.V4FromTestNumber[objectids.ProjectID](7) {
		t.Fatalf("event %+v", event)
	}
	event.ID, event.Source, event.Time = "0190b1a2-0000-7000-8000-000000000001", "elitea-main", time.Now()
	if err := event.Validate(); err != nil {
		t.Fatalf("the event does not validate: %v", err)
	}
}

// The stable action name ADR-0059 binds its elevation rule to.
func TestReidentifyActionName(t *testing.T) {
	if ActionReidentifyResolve != "security.signals.reidentify.resolve" {
		t.Fatalf("the action name moved: %s", ActionReidentifyResolve)
	}
	if refused := ReidentificationEvent(Reidentification{Outcome: OutcomeRefused, ReasonCode: "other", Role: RoleActor, ResolverID: objectids.UserIDFromTestNumber(1)}); refused.Effect != securityaudit.EffectDeny {
		t.Fatalf("a refused attempt is %s, want deny", refused.Effect)
	}
}
