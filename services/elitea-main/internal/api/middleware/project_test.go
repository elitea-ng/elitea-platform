package middleware

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/publicproject"
)

// fakeResolver is a stub PersonalProjectResolver for middleware tests.
type fakeResolver struct {
	id     objectids.ProjectID
	err    error
	called bool
	gotUID string
}

func (f *fakeResolver) PersonalProjectID(_ context.Context, userID string) (objectids.ProjectID, error) {
	f.called = true
	f.gotUID = userID
	return f.id, f.err
}

// captureHandler records whether next was invoked and what project context it saw.
func captureHandler(seen *ProjectContext, invoked *bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*invoked = true
		if pc, ok := ProjectFromContext(r.Context()); ok {
			*seen = pc
		}
		w.WriteHeader(http.StatusOK)
	})
}

// withTokenProvenance records the provenance the Auth middleware records for a
// bearer token, and returns the request.
//
// Every /llm test uses it. Project refuses an identity that no authentication
// path recorded (issue #461), so a test that calls auth.ContextWithUser gets
// HTTP 401 and proves nothing about the project rules. See
// project_provenance_test.go.
func withTokenProvenance(req *http.Request, user auth.User) *http.Request {
	return req.WithContext(
		auth.ContextWithAuthenticatedUser(req.Context(), user, auth.AuthenticationSourceToken),
	)
}

// TestProject_SystemProjectUserName is direction 2 of issue #459 at the
// middleware level: an entitled system project-user still resolves its project
// from its name. The name is admitted because the caller is a member of the
// project it names, and for no other reason.
func TestProject_SystemProjectUserName(t *testing.T) {
	resolver := &fakeResolver{id: pid(999)} // must NOT be consulted for system names
	queries := &fakeMemberQuerier{allow: map[objectids.ProjectID]bool{pid(7): true}}
	var seen ProjectContext
	var invoked bool

	mw := Project(ProjectConfig{
		Resolver:        resolver,
		PublicProjectID: pid(1),
		Membership:      NewProjectMembershipWith(queries),
	})
	h := mw(captureHandler(&seen, &invoked))

	req := httptest.NewRequest(http.MethodGet, "/llm/v1/models", nil)
	user := auth.User{ID: objectids.TokenIDFromTestNumber(42).String(), UserID: objectids.UserIDFromTestNumber(42).String(), TokenID: objectids.TokenIDFromTestNumber(900).String(), Name: systemProjectUserName(pid(7)), AuthType: "token"}
	req = withTokenProvenance(req, user)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if !invoked {
		t.Fatal("next handler was not invoked")
	}
	if resolver.called {
		t.Error("resolver must not be called for an admitted system project-user name")
	}
	if seen.ProjectID != pid(7) {
		t.Errorf("expected project id 7, got %s", seen.ProjectID)
	}
	if seen.PublicProjectID != pid(1) {
		t.Errorf("expected public project id 1, got %s", seen.PublicProjectID)
	}
	if len(queries.calls) != 1 {
		t.Fatalf("membership queries = %d, want 1", len(queries.calls))
	}
	if *queries.calls[0].UserID != (objectids.UserIDFromTestNumber(42)) || queries.calls[0].ProjectID != pid(7) {
		t.Errorf("membership asked for user %s project %s, want user 42 project 7",
			queries.calls[0].UserID, queries.calls[0].ProjectID)
	}
}

func TestProject_PersonalProjectFallback(t *testing.T) {
	resolver := &fakeResolver{id: pid(55)}
	var seen ProjectContext
	var invoked bool

	mw := Project(ProjectConfig{Resolver: resolver, PublicProjectID: pid(3)})
	h := mw(captureHandler(&seen, &invoked))

	req := httptest.NewRequest(http.MethodGet, "/llm/v1/models", nil)
	user := auth.User{ID: objectids.TokenIDFromTestNumber(42).String(), Name: "Regular User", AuthType: "token"}
	req = withTokenProvenance(req, user)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if !resolver.called {
		t.Error("resolver should be called for non-system names")
	}
	if resolver.gotUID != "00000000-0000-0000-0000-000000000042" {
		t.Errorf("resolver got uid %q, want 42", resolver.gotUID)
	}
	if seen.ProjectID != pid(55) {
		t.Errorf("expected project id 55, got %s", seen.ProjectID)
	}
	if seen.PublicProjectID != pid(3) {
		t.Errorf("expected public project id 3, got %s", seen.PublicProjectID)
	}
}

func TestProject_NoUser_PassesThrough(t *testing.T) {
	resolver := &fakeResolver{id: pid(1)}
	var seen ProjectContext
	var invoked bool

	mw := Project(ProjectConfig{Resolver: resolver, PublicProjectID: pid(1)})
	h := mw(captureHandler(&seen, &invoked))

	req := httptest.NewRequest(http.MethodGet, "/llm/v1/models", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if !invoked {
		t.Fatal("next handler should be invoked when there is no auth user")
	}
	if resolver.called {
		t.Error("resolver should not be consulted without an auth user")
	}
	if (seen != ProjectContext{}) {
		t.Errorf("expected no project context injected, got %+v", seen)
	}
}

func TestProject_UnresolvableProject_Returns400(t *testing.T) {
	resolver := &fakeResolver{} // cannot resolve
	var seen ProjectContext
	var invoked bool

	mw := Project(ProjectConfig{Resolver: resolver, PublicProjectID: pid(1)})
	h := mw(captureHandler(&seen, &invoked))

	req := httptest.NewRequest(http.MethodGet, "/llm/v1/models", nil)
	user := auth.User{ID: objectids.UserIDFromTestNumber(42).String(), Name: "Regular User"}
	req = withTokenProvenance(req, user)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	assertProjectJSONErrorBody(t, rec.Body.Bytes())
	if invoked {
		t.Error("next handler must not be invoked when project is unresolvable")
	}
}

func TestProject_ResolverError_Returns400(t *testing.T) {
	resolver := &fakeResolver{err: errors.New("db down")}
	var seen ProjectContext
	var invoked bool

	mw := Project(ProjectConfig{Resolver: resolver, PublicProjectID: pid(1)})
	h := mw(captureHandler(&seen, &invoked))

	req := httptest.NewRequest(http.MethodGet, "/llm/v1/models", nil)
	user := auth.User{ID: objectids.UserIDFromTestNumber(42).String(), Name: "Regular User"}
	req = withTokenProvenance(req, user)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	assertProjectJSONErrorBody(t, rec.Body.Bytes())
	if invoked {
		t.Error("next handler must not be invoked on resolver error")
	}
}

func TestProject_NilResolver_NonSystemUser_Returns400(t *testing.T) {
	var seen ProjectContext
	var invoked bool

	mw := Project(ProjectConfig{Resolver: nil, PublicProjectID: pid(1)})
	h := mw(captureHandler(&seen, &invoked))

	req := httptest.NewRequest(http.MethodGet, "/llm/v1/models", nil)
	user := auth.User{ID: objectids.UserIDFromTestNumber(42).String(), Name: "Regular User"}
	req = withTokenProvenance(req, user)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when resolver is nil and name is non-system, got %d", rec.Code)
	}
}

// TestProject_NilMembership_SystemUserName_IsNotBilled is criterion 4 of issue
// #459: a nil membership checker must not let a name-derived project through.
// The resolver is nil too, so the only two answers left are the named project
// and an error. The named project is the wrong one.
func TestProject_NilMembership_SystemUserName_IsNotBilled(t *testing.T) {
	var seen ProjectContext
	var invoked bool

	mw := Project(ProjectConfig{Resolver: nil, PublicProjectID: pid(1), Membership: nil})
	h := mw(captureHandler(&seen, &invoked))

	req := httptest.NewRequest(http.MethodGet, "/llm/v1/models", nil)
	user := auth.User{ID: objectids.UserIDFromTestNumber(42).String(), UserID: objectids.UserIDFromTestNumber(42).String(), Name: systemProjectUserName(pid(12))}
	req = withTokenProvenance(req, user)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if seen.ProjectID == pid(12) {
		t.Fatal("the named project was billed with no membership checker composed")
	}
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d; body = %s", rec.Code, rec.Body.String())
	}
	if invoked {
		t.Error("next handler must not be invoked when no project resolves")
	}
	assertProjectJSONErrorBody(t, rec.Body.Bytes())
}

// TestProject_NilMembership_SystemUserName_FallsBackToPersonal is the other
// half of criterion 4: when a resolver is composed, the caller's own project is
// the answer. The named project is still never the answer.
func TestProject_NilMembership_SystemUserName_FallsBackToPersonal(t *testing.T) {
	resolver := &fakeResolver{id: pid(55)}
	var seen ProjectContext
	var invoked bool

	mw := Project(ProjectConfig{Resolver: resolver, PublicProjectID: pid(1), Membership: nil})
	h := mw(captureHandler(&seen, &invoked))

	req := httptest.NewRequest(http.MethodGet, "/llm/v1/models", nil)
	user := auth.User{ID: objectids.UserIDFromTestNumber(42).String(), UserID: objectids.UserIDFromTestNumber(42).String(), Name: systemProjectUserName(pid(12))}
	req = withTokenProvenance(req, user)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if seen.ProjectID == pid(12) {
		t.Fatal("the named project was billed with no membership checker composed")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d; body = %s", rec.Code, rec.Body.String())
	}
	if seen.ProjectID != pid(55) {
		t.Errorf("billed project = %s, want the caller's own project 55", seen.ProjectID)
	}
}

func TestProject_PublicProjectIDFromEnv(t *testing.T) {
	t.Setenv("AI_PROJECT_ID", pid(88).String())
	resolver := &fakeResolver{id: pid(5)}
	var seen ProjectContext
	var invoked bool

	// PublicProjectID left zero → should be read from env.
	mw := Project(ProjectConfig{Resolver: resolver})
	h := mw(captureHandler(&seen, &invoked))

	req := httptest.NewRequest(http.MethodGet, "/llm/v1/models", nil)
	user := auth.User{ID: objectids.UserIDFromTestNumber(42).String(), Name: "Regular User"}
	req = withTokenProvenance(req, user)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if seen.PublicProjectID != pid(88) {
		t.Errorf("expected public project id 88 from env, got %s", seen.PublicProjectID)
	}
}

// With no setting there is no public project. There is no default number.
func TestProject_PublicProjectIDUnsetIsNone(t *testing.T) {
	for _, name := range append([]string{publicproject.Canonical}, publicproject.Deprecated...) {
		t.Setenv(name, "")
	}
	resolver := &fakeResolver{id: pid(5)}
	var seen ProjectContext
	var invoked bool

	mw := Project(ProjectConfig{Resolver: resolver})
	h := mw(captureHandler(&seen, &invoked))

	req := httptest.NewRequest(http.MethodGet, "/llm/v1/models", nil)
	user := auth.User{ID: objectids.UserIDFromTestNumber(42).String(), Name: "Regular User"}
	req = withTokenProvenance(req, user)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if seen.PublicProjectID.Valid() {
		t.Errorf("expected no public project, got %s", seen.PublicProjectID)
	}
}

// ---- pure-helper coverage ---------------------------------------------------

func TestProjectIDFromUserName(t *testing.T) {
	cases := []struct {
		name   string
		input  string
		wantID objectids.ProjectID
		wantOK bool
	}{
		{"valid system name", systemProjectUserName(pid(42)), pid(42), true},
		{"valid large id", systemProjectUserName(pid(100000)), pid(100000), true},
		{"non-system name", "Alice", objectids.ProjectID{}, false},
		{"empty", "", objectids.ProjectID{}, false},
		{"prefix but no id", ":system:project::", objectids.ProjectID{}, false},
		{"prefix wrong field non-numeric", ":system:project:abc:", objectids.ProjectID{}, false},
		{"an old number is not a project", ":system:project:42:", objectids.ProjectID{}, false},
		{"the nil GUID is not a project", systemProjectUserName(objectids.ProjectID{}), objectids.ProjectID{}, false},
		{"upper case is not the canonical text", ":system:project:0B7C6F9E-2A4D-4D38-9A51-6F1D3C2B7E10:", objectids.ProjectID{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id, ok := projectIDFromUserName(tc.input)
			if ok != tc.wantOK || id != tc.wantID {
				t.Errorf("projectIDFromUserName(%q) = (%s,%v), want (%s,%v)",
					tc.input, id, ok, tc.wantID, tc.wantOK)
			}
		})
	}
}

func TestResolveProjectID_AdmittedSystemNameShortCircuits(t *testing.T) {
	resolver := &fakeResolver{id: pid(1)}
	cfg := ProjectConfig{
		Resolver:   resolver,
		Membership: NewProjectMembershipWith(&fakeMemberQuerier{allow: map[objectids.ProjectID]bool{pid(5): true}}),
	}
	id, _, err := resolveProjectID(context.Background(), cfg, auth.User{ID: objectids.UserIDFromTestNumber(9).String(), UserID: objectids.UserIDFromTestNumber(9).String(), Name: systemProjectUserName(pid(5))})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if id != pid(5) {
		t.Errorf("expected 5, got %s", id)
	}
	if resolver.called {
		t.Error("resolver must not be consulted for an admitted system name")
	}
}

func TestResolveProjectID_RefusedSystemNameFallsBack(t *testing.T) {
	resolver := &fakeResolver{id: pid(1)}
	cfg := ProjectConfig{
		Resolver:   resolver,
		Membership: NewProjectMembershipWith(&fakeMemberQuerier{allow: map[objectids.ProjectID]bool{}}),
	}
	id, _, err := resolveProjectID(context.Background(), cfg, auth.User{ID: objectids.UserIDFromTestNumber(9).String(), UserID: objectids.UserIDFromTestNumber(9).String(), Name: systemProjectUserName(pid(5))})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if id == pid(5) {
		t.Fatal("a non-member kept the project its name asked for")
	}
	if id != pid(1) {
		t.Errorf("expected the caller's own project 1, got %s", id)
	}
	if !resolver.called {
		t.Error("resolver must be consulted after a refused system name")
	}
}

func TestResolveProjectID_NilResolverNonSystem(t *testing.T) {
	id, _, err := resolveProjectID(context.Background(), ProjectConfig{}, auth.User{ID: objectids.UserIDFromTestNumber(9).String(), Name: "Bob"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if id.Valid() {
		t.Errorf("expected no project with nil resolver, got %s", id)
	}
}

func TestContextWithProject_RoundTrip(t *testing.T) {
	ctx := ContextWithProject(context.Background(), ProjectContext{ProjectID: pid(3), PublicProjectID: pid(1)})
	pc, ok := ProjectFromContext(ctx)
	if !ok {
		t.Fatal("expected project context present")
	}
	if pc.ProjectID != pid(3) || pc.PublicProjectID != pid(1) {
		t.Errorf("round-trip mismatch: %+v", pc)
	}
}

func TestProjectFromContext_Absent(t *testing.T) {
	if _, ok := ProjectFromContext(context.Background()); ok {
		t.Error("expected no project context in empty context")
	}
}

func TestPublicProjectID(t *testing.T) {
	clear := func(t *testing.T) {
		t.Helper()
		for _, name := range append([]string{publicproject.Canonical}, publicproject.Deprecated...) {
			t.Setenv(name, "")
		}
	}
	t.Run("valid", func(t *testing.T) {
		clear(t)
		t.Setenv("AI_PROJECT_ID", pid(7).String())
		if got := PublicProjectID(); got != pid(7) {
			t.Errorf("got %s, want %s", got, pid(7))
		}
	})
	t.Run("an old number is no project", func(t *testing.T) {
		clear(t)
		t.Setenv("AI_PROJECT_ID", "7")
		if got := PublicProjectID(); got.Valid() {
			t.Errorf("got %s, want none", got)
		}
	})
	t.Run("invalid is none", func(t *testing.T) {
		clear(t)
		t.Setenv("AI_PROJECT_ID", "not-a-guid")
		if got := PublicProjectID(); got.Valid() {
			t.Errorf("got %s, want none", got)
		}
	})
	t.Run("the nil GUID is none", func(t *testing.T) {
		clear(t)
		t.Setenv("AI_PROJECT_ID", "00000000-0000-0000-0000-000000000000")
		if got := PublicProjectID(); got.Valid() {
			t.Errorf("got %s, want none", got)
		}
	})
	t.Run("unset is none", func(t *testing.T) {
		clear(t)
		if got := PublicProjectID(); got.Valid() {
			t.Errorf("got %s, want none", got)
		}
	})
}

func assertProjectJSONErrorBody(t *testing.T, body []byte) {
	t.Helper()
	var envelope struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
			Code    string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatalf("body is not valid JSON: %s", body)
	}
	if envelope.Error.Message == "" {
		t.Error("error.message is empty")
	}
	if envelope.Error.Type == "" {
		t.Error("error.type is empty")
	}
	if envelope.Error.Code == "" {
		t.Error("error.code is empty")
	}
}
