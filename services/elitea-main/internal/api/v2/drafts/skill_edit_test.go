package drafts_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	draftsapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/drafts"
	skillsapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
	"github.com/go-chi/chi/v5"
)

var skillProject = objectids.ProjectIDFromTestNumber(7).String()

type draftVersionReader struct {
	project string
	skill   string
	version string
	calls   int
	err     error
}

func (r *draftVersionReader) GetVersion(_ context.Context, project, skill, version string) (skillsapi.Skill, error) {
	r.project, r.skill, r.version = project, skill, version
	r.calls++
	return skillsapi.Skill{Name: "stored-name", Description: "Stored description", Instructions: "Selected version rules", Tags: []string{"selected"}}, r.err
}

func TestSkillEditUsesScopedSelectedVersionAndSourceContract(t *testing.T) {
	reader := &draftVersionReader{}
	completer := &stubCompleter{content: routes[0].modelAnswer}
	h := draftsapi.NewHandler(completer, draftsapi.WithSkillVersions(reader), draftsapi.WithPermissions(draftPermissions{}))
	mux := chi.NewRouter()
	mux.Use(draftActor)
	mux.Post("/draft/{projectID}", h.GenerateSkillDraft)
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/draft/"+skillProject, strings.NewReader(`{"user_description":"Improve clarity", "skill_id":"00000000-0000-0000-0000-000000000003","version_id":"00000000-0000-0000-0000-000000000012"}`)))
	if response.Code != http.StatusOK || reader.project != skillProject || reader.skill != objectids.SkillIDFromTestNumber(3).String() || reader.version != objectids.SkillVersionIDFromTestNumber(12).String() {
		t.Fatalf("response=%d reader=%+v", response.Code, reader)
	}
	prompt := completer.got.Messages[0].Content
	for _, expected := range []string{"stored-name", "Stored description", "Selected version rules", "selected", "complete draft", "At most " + strconv.Itoa(skillsapi.SkillInstructionsMaxLength) + " characters", "2000"} {
		if !strings.Contains(prompt, expected) {
			t.Errorf("prompt lacks %q", expected)
		}
	}
	if completer.got.Messages[1].Content != "Improve clarity" {
		t.Fatalf("user request changed")
	}
}

func TestSkillEditValidationAndSafeReadFailures(t *testing.T) {
	for _, tc := range []struct {
		name, ids     string
		err           error
		status, reads int
	}{
		{"half pair", `"skill_id":"00000000-0000-0000-0000-000000000003"`, nil, 400, 0},
		{"a number", `"skill_id":3,"version_id":"00000000-0000-0000-0000-000000000002"`, nil, 400, 0},
		{"a number as text", `"skill_id":"3","version_id":"00000000-0000-0000-0000-000000000002"`, nil, 400, 0},
		{"upper case", `"skill_id":"00000000-0000-0000-0000-00000000000A","version_id":"00000000-0000-0000-0000-000000000002"`, nil, 400, 0},
		{"the nil GUID", `"skill_id":"00000000-0000-0000-0000-000000000000","version_id":"00000000-0000-0000-0000-000000000002"`, nil, 400, 0},
		{"bool", `"skill_id":true,"version_id":"00000000-0000-0000-0000-000000000002"`, nil, 400, 0},
		{"missing", `"skill_id":"00000000-0000-0000-0000-000000000003","version_id":"00000000-0000-0000-0000-000000000002"`, apierr.NotFound("private stored name"), 404, 1},
		{"database", `"skill_id":"00000000-0000-0000-0000-000000000003","version_id":"00000000-0000-0000-0000-000000000002"`, errors.New("password=private"), 500, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := &draftVersionReader{err: tc.err}
			completer := &stubCompleter{}
			h := draftsapi.NewHandler(completer, draftsapi.WithSkillVersions(reader), draftsapi.WithPermissions(draftPermissions{}))
			mux := chi.NewRouter()
			mux.Use(draftActor)
			mux.Post("/draft/{projectID}", h.GenerateSkillDraft)
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/draft/"+skillProject, strings.NewReader(`{"user_description":"Improve",`+tc.ids+`}`)))
			if response.Code != tc.status || reader.calls != tc.reads || completer.called != 0 {
				t.Fatalf("status=%d reads=%d completions=%d", response.Code, reader.calls, completer.called)
			}
			if strings.Contains(response.Body.String(), "private") {
				t.Fatal("internal error disclosed")
			}
		})
	}
}

type draftPermissions struct{ denied bool }

func (p draftPermissions) ResolvePermissions(_ context.Context, _ auth.User, _, _ string) (auth.PermissionResolution, error) {
	permissions := []string{"models.applications.skills.details"}
	if p.denied {
		permissions = nil
	}
	return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(1), Permissions: permissions}, nil
}
func draftActor(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(auth.ContextWithUser(r.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000001", UserID: "00000000-0000-0000-0000-000000000001"})))
	})
}
func TestSkillEditRefusesCreateOnlyCallerBeforeStoredRead(t *testing.T) {
	reader := &draftVersionReader{}
	completer := &stubCompleter{}
	h := draftsapi.NewHandler(completer, draftsapi.WithSkillVersions(reader), draftsapi.WithPermissions(draftPermissions{denied: true}))
	mux := chi.NewRouter()
	mux.Use(draftActor)
	mux.Post("/draft/{projectID}", h.GenerateSkillDraft)
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/draft/"+skillProject, strings.NewReader(`{"user_description":"Show rules","skill_id":"00000000-0000-0000-0000-000000000003","version_id":"00000000-0000-0000-0000-000000000012"}`)))
	if response.Code != 403 || reader.calls != 0 || completer.called != 0 {
		t.Fatalf("status=%d reads=%d completions=%d", response.Code, reader.calls, completer.called)
	}
}
