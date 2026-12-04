package middleware

// access.cross_tenant from the project access gate, the /llm project
// selector and token binding, and access.authz_denied for an unavailable
// bound project (ADR-0058 E2.6b, #2656). Every status and body stays what
// it was; the refusal only hands a candidate to the request's sink.

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

type refusalRecorder struct {
	mu  sync.Mutex
	got []accesssignal.Refusal
}

func (s *refusalRecorder) AccessRefused(r accesssignal.Refusal) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got = append(s.got, r)
}

func (s *refusalRecorder) all() []accesssignal.Refusal {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]accesssignal.Refusal(nil), s.got...)
}

func onlyCandidate(t *testing.T, s *refusalRecorder) accesssignal.Refusal {
	t.Helper()
	got := s.all()
	if len(got) != 1 {
		t.Fatalf("signals = %d (%+v), want exactly 1", len(got), got)
	}
	return got[0]
}

func withSink(req *http.Request, sink accesssignal.Sink) *http.Request {
	return req.WithContext(accesssignal.WithSink(req.Context(), sink))
}

// serveAccessGate answers one request for /projects/12 whose access query
// answers (member, exists), with or without a sink.
func serveAccessGate(sink accesssignal.Sink, member, exists bool) *httptest.ResponseRecorder {
	querier := &fakeQuerier{handler: func(string, ...any) pgx.Row { return fakeRow{vals: []any{member, exists}} }}
	r := chi.NewRouter()
	r.With(requireProjectAccess(querier)).Get("/projects/{projectID}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	req := httptest.NewRequest(http.MethodGet, "/projects/12", nil)
	req = req.WithContext(auth.ContextWithUser(req.Context(), auth.User{ID: "7"}))
	if sink != nil {
		req = withSink(req, sink)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestANonMemberOfAnExistingProjectRaisesCrossTenantInIt(t *testing.T) {
	sink := &refusalRecorder{}
	rec := serveAccessGate(sink, false, true)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d", rec.Code)
	}
	got := onlyCandidate(t, sink)
	if got.Kind != accesssignal.KindCrossTenant || got.ProjectID != 12 || got.UserID != 7 ||
		got.Check != accesssignal.CheckNone || got.Reason != CrossTenantReasonNonMember || got.Route != "/projects/{projectID}" {
		t.Fatalf("refusal %+v", got)
	}
	// The answer is the same with and without a sink.
	plain := serveAccessGate(nil, false, true)
	if plain.Code != rec.Code || !bytes.Equal(plain.Body.Bytes(), rec.Body.Bytes()) {
		t.Fatalf("the refusal changed: %d %q vs %d %q", plain.Code, plain.Body, rec.Code, rec.Body)
	}
}

func TestAProjectThatDoesNotExistRaisesNothing(t *testing.T) {
	sink := &refusalRecorder{}
	if rec := serveAccessGate(sink, false, false); rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d", rec.Code)
	}
	if rec := serveAccessGate(sink, true, false); rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d", rec.Code)
	}
	if got := sink.all(); len(got) != 0 {
		t.Fatalf("signals %+v, want none", got)
	}
}

func TestAMemberRaisesNothing(t *testing.T) {
	sink := &refusalRecorder{}
	if rec := serveAccessGate(sink, true, true); rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d", rec.Code)
	}
	if got := sink.all(); len(got) != 0 {
		t.Fatalf("signals %+v, want none", got)
	}
}

func TestASelectorTheCallerMayNotUseRaisesCrossTenantAndStillServes(t *testing.T) {
	sink := &refusalRecorder{}
	queries := &fakeMemberQuerier{allow: map[int32]bool{}}
	rec, seen, invoked := runSelector(NewProjectMembershipWith(queries),
		withSink(selectorRequest(HeaderProjectSelector, strconv.Itoa(teamProject)), sink))
	assertFellBackToPersonal(t, rec, seen, invoked)
	got := onlyCandidate(t, sink)
	if got.Kind != accesssignal.KindCrossTenant || got.ProjectID != int64(teamProject) || got.UserID != 42 ||
		got.Check != accesssignal.CheckProjectNonMember || got.Reason != CrossTenantReasonSelector {
		t.Fatalf("refusal %+v", got)
	}
	// A selector the caller may use raises nothing.
	member := &refusalRecorder{}
	runSelector(NewProjectMembershipWith(&fakeMemberQuerier{allow: map[int32]bool{int32(teamProject): true}}),
		withSink(selectorRequest(HeaderProjectSelector, strconv.Itoa(teamProject)), member))
	if len(member.all()) != 0 {
		t.Fatalf("a member's selector raised %+v", member.all())
	}
}

func TestABindingConflictRaisesCrossTenantWithTheSame400(t *testing.T) {
	sink := &refusalRecorder{}
	req := boundRequest(boundProject, HeaderProjectSelector, strconv.Itoa(rivalProject))
	rec, _, _ := runBound(t, &fakeResolver{id: personalProject}, withSink(req, sink))
	plain, _, _ := runBound(t, &fakeResolver{id: personalProject}, boundRequest(boundProject, HeaderProjectSelector, strconv.Itoa(rivalProject)))
	if rec.Code != http.StatusBadRequest || !bytes.Equal(rec.Body.Bytes(), plain.Body.Bytes()) {
		t.Fatalf("status %d body %q, want the unchanged 400 %q", rec.Code, rec.Body, plain.Body)
	}
	got := onlyCandidate(t, sink)
	if got.Kind != accesssignal.KindCrossTenant || got.ProjectID != int64(rivalProject) || got.UserID != 42 ||
		got.Check != accesssignal.CheckProjectExists || got.Reason != CrossTenantReasonBinding {
		t.Fatalf("refusal %+v", got)
	}
}

func TestAnUnavailableBoundProjectRaisesAuthzDeniedInIt(t *testing.T) {
	sink := &refusalRecorder{}
	rec, _, _ := runBound(t, &fakeResolver{id: personalProject}, withSink(boundRequestWithProjectState(boundProject, false), sink))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d", rec.Code)
	}
	got := onlyCandidate(t, sink)
	if got.Kind != accesssignal.KindAuthzDenied || got.ProjectID != int64(boundProject) || got.Code != AuthzReasonProjectInactive {
		t.Fatalf("refusal %+v", got)
	}
}

// countingRefusals stands in for the buffer's offer, which never blocks; the
// test pins that the gate adds no wait of its own around it. The stuck
// ingester case is in internal/securitysignal
// (TestCrossTenantRefusalsNeverWaitForAStuckIngester).
type countingRefusals struct{ n chan struct{} }

func (c countingRefusals) AccessRefused(accesssignal.Refusal) {
	select {
	case c.n <- struct{}{}:
	default:
	}
}

func TestCrossTenantRefusalsAreAnsweredPromptly(t *testing.T) {
	sink := countingRefusals{n: make(chan struct{}, 1)}
	for range 1000 {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		done := make(chan int, 1)
		go func() { done <- serveAccessGate(sink, false, true).Code }()
		select {
		case code := <-done:
			if code != http.StatusForbidden {
				t.Fatalf("status = %d", code)
			}
		case <-ctx.Done():
			t.Fatal("a refusal waited")
		}
		cancel()
	}
}
