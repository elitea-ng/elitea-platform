package middleware

import (
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// The default project of a model endpoint session (ADR-0064 A2.8). Three
// numbers differ on purpose: the personal project the resolver would answer
// (personalProject), the default the person chose (sessionDefault) and the
// project a header names (teamProject).
const sessionDefault = 8800

// sessionRequest is an /llm request made with the session of an `mcp` sign-in
// for the model endpoint.
func modelSessionRequest(defaultProject int64, header, value string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/llm/v1/chat/completions", nil)
	if header != "" {
		req.Header.Set(header, value)
	}
	return withTokenProvenance(req, auth.User{
		ID: "42", UserID: "42", TokenID: "900", AuthType: "token",
		CredentialKind: auth.CredentialKindMCP, CredentialScopes: []string{"llm.invoke"}, DefaultProjectID: objectids.ProjectIDFromInt64(defaultProject),
	})
}

func runModelSession(
	req *http.Request, resolver *fakeResolver, queries *fakeMemberQuerier,
) (*httptest.ResponseRecorder, ProjectContext, bool) {
	var seen ProjectContext
	var invoked bool
	mw := Project(ProjectConfig{Resolver: resolver, PublicProjectID: 1, Membership: NewProjectMembershipWith(queries)})
	rec := httptest.NewRecorder()
	mw(captureHandler(&seen, &invoked)).ServeHTTP(rec, req)
	return rec, seen, invoked
}

func refusalCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("the refusal is not the envelope: %v: %s", err, rec.Body.String())
	}
	return body.Error.Code
}

// A call with no selector bills the project the person chose, not the personal
// one, and the person's membership is read on this very call.
func TestSessionProject_NoHeaderBillsTheDefaultProject(t *testing.T) {
	resolver := &fakeResolver{id: personalProject}
	queries := &fakeMemberQuerier{allow: map[int32]bool{sessionDefault: true}}
	rec, seen, invoked := runModelSession(modelSessionRequest(sessionDefault, "", ""), resolver, queries)
	if rec.Code != http.StatusOK || !invoked || seen.ProjectID != sessionDefault {
		t.Fatalf("status %d, billed %d, invoked %v; want %d", rec.Code, seen.ProjectID, invoked, sessionDefault)
	}
	if resolver.called {
		t.Error("the personal-project lookup ran for a session that has a default project")
	}
	if len(queries.calls) != 1 || int(queries.calls[0].ProjectID) != sessionDefault {
		t.Errorf("membership read %v; want one read of the default project on this call", queries.calls)
	}
}

// Both selector headers win when the person belongs to the project they name.
func TestSessionProject_AHeaderStillWinsForAMember(t *testing.T) {
	for _, header := range []string{HeaderProjectSelector, HeaderProjectSelectorOpenAIOrg} {
		resolver := &fakeResolver{id: personalProject}
		queries := &fakeMemberQuerier{allow: map[int32]bool{sessionDefault: true, teamProject: true}}
		rec, seen, _ := runModelSession(modelSessionRequest(sessionDefault, header, "4321"), resolver, queries)
		if rec.Code != http.StatusOK || seen.ProjectID != teamProject {
			t.Errorf("%s: status %d billed %d; want the header's project %d", header, rec.Code, seen.ProjectID, teamProject)
		}
	}
}

// A header naming a project the person does not belong to is ignored, and the
// call is billed to the DEFAULT project, never the personal one.
func TestSessionProject_AForeignHeaderFallsBackToTheDefaultNotThePersonalProject(t *testing.T) {
	resolver := &fakeResolver{id: personalProject}
	queries := &fakeMemberQuerier{allow: map[int32]bool{sessionDefault: true}}
	rec, seen, _ := runModelSession(modelSessionRequest(sessionDefault, HeaderProjectSelector, "4321"), resolver, queries)
	if rec.Code != http.StatusOK || seen.ProjectID != sessionDefault {
		t.Fatalf("status %d billed %d; want the default project %d", rec.Code, seen.ProjectID, sessionDefault)
	}
}

// The default project is read again on every call. A person who left it, a
// suspended or unprovisioned project, and a membership read that fails all
// refuse the call with the registered code, and none of them reaches the
// personal project or the next handler.
func TestSessionProject_AnUnavailableDefaultProjectRefusesAndNeverFallsBack(t *testing.T) {
	for name, c := range map[string]struct {
		queries *fakeMemberQuerier
		header  string
	}{
		"the person left the project": {&fakeMemberQuerier{allow: map[int32]bool{personalProject: true}}, ""},
		"the project is suspended":    {&fakeMemberQuerier{allow: map[int32]bool{teamProject: true}}, ""},
		"the read fails":              {&fakeMemberQuerier{err: errors.New("down"), allow: map[int32]bool{sessionDefault: true}}, ""},
		"a header names a member project": {
			&fakeMemberQuerier{allow: map[int32]bool{teamProject: true}}, HeaderProjectSelector},
	} {
		resolver := &fakeResolver{id: personalProject}
		value := ""
		if c.header != "" {
			value = "4321"
		}
		rec, seen, invoked := runModelSession(modelSessionRequest(sessionDefault, c.header, value), resolver, c.queries)
		if rec.Code != http.StatusForbidden || refusalCode(t, rec) != "native_auth.default_project_unavailable" {
			t.Errorf("%s: status %d code %q", name, rec.Code, refusalCode(t, rec))
		}
		if invoked || seen.ProjectID != 0 || resolver.called {
			t.Errorf("%s: the call went on (invoked %v, billed %d, personal lookup %v)", name, invoked, seen.ProjectID, resolver.called)
		}
	}
}

// A session that carries no default project is refused as well: the sign-in
// for this endpoint is never made without one.
func TestSessionProject_ASessionWithoutADefaultIsRefused(t *testing.T) {
	resolver := &fakeResolver{id: personalProject}
	rec, _, invoked := runModelSession(modelSessionRequest(0, "", ""), resolver, &fakeMemberQuerier{allow: map[int32]bool{personalProject: true}})
	if rec.Code != http.StatusForbidden || invoked || resolver.called {
		t.Fatalf("status %d invoked %v personal lookup %v", rec.Code, invoked, resolver.called)
	}
}

// A personal access token and a browser session are not `mcp` credentials: a
// stray default project on them changes nothing, and they keep resolving to the
// personal project.
func TestSessionProject_OtherCredentialsResolveAsBefore(t *testing.T) {
	for _, kind := range []auth.CredentialKind{"", auth.CredentialKindNative, auth.CredentialKindSession} {
		req := httptest.NewRequest(http.MethodPost, "/llm/v1/chat/completions", nil)
		req = withTokenProvenance(req, auth.User{ID: "42", UserID: "42", TokenID: "900", AuthType: "token",
			CredentialKind: kind, DefaultProjectID: sessionDefault})
		resolver := &fakeResolver{id: personalProject}
		rec, seen, _ := runModelSession(req, resolver, &fakeMemberQuerier{allow: map[int32]bool{sessionDefault: true}})
		if rec.Code != http.StatusOK || seen.ProjectID != personalProject || !resolver.called {
			t.Errorf("kind %q: status %d billed %d (personal lookup %v)", kind, rec.Code, seen.ProjectID, resolver.called)
		}
	}
}
