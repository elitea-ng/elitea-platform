package chattemplates_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/chattemplates"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chattemplates"
)

var (
	publicProject = objectids.ProjectIDFromTestNumber(99)
	ownProject    = objectids.ProjectIDFromTestNumber(5)
	otherProject  = objectids.ProjectIDFromTestNumber(6)
)

// templatesPath is the route of the own project's templates.
var templatesPath = "/chat_templates/prompt_lib/" + ownProject.String() + "/templates"

// object is the JSON text of the id of a catalogue object (an agent or a skill).
func object(n uint64) string {
	return `"` + objectids.ObjectIDFromTestNumber(n).String() + `"`
}

// project is the JSON text of a project id.
func project(id objectids.ProjectID) string { return `"` + id.String() + `"` }

// fakeStore records what the handler hands it and answers a chosen error.
type fakeStore struct {
	saved []domain.Template
	err   error
}

func (s *fakeStore) List(context.Context, objectids.ProjectID) ([]domain.Stored, error) {
	return nil, s.err
}
func (s *fakeStore) Create(_ context.Context, _ objectids.ProjectID, _ objectids.UserID, template domain.Template) (domain.Stored, error) {
	s.saved = append(s.saved, template)
	return domain.Stored{ID: objectids.ObjectIDFromTestNumber(1), Name: template.Name}, s.err
}
func (s *fakeStore) Update(_ context.Context, _ objectids.ProjectID, _ objectids.ObjectID, template domain.Template) (domain.Stored, error) {
	s.saved = append(s.saved, template)
	return domain.Stored{ID: objectids.ObjectIDFromTestNumber(1), Name: template.Name}, s.err
}
func (s *fakeStore) Delete(context.Context, objectids.ProjectID, objectids.ObjectID) error {
	return s.err
}

func serve(store *fakeStore, method, path, body string) *httptest.ResponseRecorder {
	handler := chattemplates.NewHandler(store, publicProject)
	router := chi.NewRouter()
	router.Post(chattemplates.TemplatesPath, handler.Create)
	router.Put(chattemplates.TemplatePath, handler.Update)
	router.Delete(chattemplates.TemplatePath, handler.Delete)
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request = request.WithContext(auth.ContextWithUser(request.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007"}))
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

func code(t *testing.T, recorder *httptest.ResponseRecorder) string {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %q: %v", recorder.Body.String(), err)
	}
	text, _ := body["code"].(string)
	return text
}

func TestWritesAnswerTheirRefusalsWithACode(t *testing.T) {
	path := templatesPath
	for name, tc := range map[string]struct {
		err    error
		status int
		code   string
	}{
		"a sixth template":    {domain.ErrLimit, http.StatusConflict, chattemplates.CodeLimit},
		"a taken name":        {domain.ErrNameTaken, http.StatusConflict, chattemplates.CodeNameTaken},
		"a lost race":         {domain.ErrConflict, http.StatusConflict, chattemplates.CodeConflict},
		"a missing component": {&domain.ParticipantUnavailable{Position: 2, Kind: domain.KindSkill}, http.StatusUnprocessableEntity, chattemplates.CodeParticipantUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			recorder := serve(&fakeStore{err: tc.err}, http.MethodPost, path, `{"name":"A","participants":[]}`)
			if recorder.Code != tc.status || code(t, recorder) != tc.code {
				t.Fatalf("status = %d code = %q, want %d %q (%s)", recorder.Code, code(t, recorder), tc.status, tc.code, recorder.Body.String())
			}
		})
	}
}

// twentyOneParticipants is a body one participant over the limit, every one of them valid on its own.
func twentyOneParticipants() string {
	items := make([]string, 0, 21)
	for id := 1; id <= 21; id++ {
		items = append(items, fmt.Sprintf(`{"kind":"skill","id":%s}`, object(uint64(id))))
	}
	return `{"name":"A","participants":[` + strings.Join(items, ",") + `]}`
}

func TestASaveIsCheckedBeforeTheStoreSeesIt(t *testing.T) {
	path := templatesPath
	for name, body := range map[string]string{
		"no name":                  `{"name":"  ","participants":[]}`,
		"an unknown kind":          `{"name":"A","participants":[{"kind":"model","id":` + object(1) + `}]}`,
		"a listed twice":           `{"name":"A","participants":[{"kind":"agent","id":` + object(1) + `},{"kind":"agent","id":` + object(1) + `}]}`,
		"another project's skill":  `{"name":"A","participants":[{"kind":"skill","id":` + object(1) + `,"project_id":` + project(otherProject) + `}]}`,
		"the public project skill": `{"name":"A","participants":[{"kind":"skill","id":` + object(1) + `,"project_id":` + project(publicProject) + `}]}`,
		"another project's agent":  `{"name":"A","participants":[{"kind":"agent","id":` + object(1) + `,"project_id":` + project(otherProject) + `}]}`,
		"twenty-one participants":  twentyOneParticipants(),
	} {
		t.Run(name, func(t *testing.T) {
			store := &fakeStore{}
			recorder := serve(store, http.MethodPost, path, body)
			if recorder.Code != http.StatusUnprocessableEntity || len(store.saved) != 0 {
				t.Fatalf("status = %d, stored %d: %s", recorder.Code, len(store.saved), recorder.Body.String())
			}
		})
	}
	if recorder := serve(&fakeStore{}, http.MethodPost, path, `{"name":"A","bogus":1}`); recorder.Code != http.StatusBadRequest {
		t.Fatalf("an unknown field answered %d, want 400", recorder.Code)
	}
}

func TestAnAgentOfThePublicCatalogueAndTheReadShapeAreAccepted(t *testing.T) {
	store := &fakeStore{}
	body := `{"name":" Shared ","is_default":true,"participants":[{"kind":"agent","id":` + object(4) + `,"project_id":` + project(publicProject) + `,"name":"ignored"},{"kind":"skill","id":` + object(2) + `}]}`
	if recorder := serve(store, http.MethodPost, templatesPath, body); recorder.Code != http.StatusCreated {
		t.Fatalf("status = %d: %s", recorder.Code, recorder.Body.String())
	}
	saved := store.saved[0]
	if saved.Name != "Shared" || !saved.Default || saved.Participants[0].ProjectID != publicProject || saved.Participants[1].ProjectID != ownProject {
		t.Fatalf("saved = %+v: the name is trimmed, a catalogue agent keeps the public project and a participant with none gets the template's", saved)
	}
}

// A project that is not a GUID (a number, upper case, the nil GUID) answers
// exactly like a GUID nobody has (ADR-0068): 404 with the not-found code.
func TestAProjectThatIsNotAGUIDAnswersLikeAnUnknownOne(t *testing.T) {
	letters := "0000000a-0000-4000-8000-00000000000b"
	var want string
	for _, project := range []string{"0000000a-0000-4000-8000-00000000000c", "5", "0", strings.ToUpper(letters), "00000000-0000-0000-0000-000000000000"} {
		store := &fakeStore{}
		path := "/chat_templates/prompt_lib/" + project + "/templates"
		recorder := serve(store, http.MethodPost, path, `{"name":"A","participants":[]}`)
		if project == "0000000a-0000-4000-8000-00000000000c" {
			// a well-formed GUID reaches the store, which owns the answer for an unknown project
			if recorder.Code != http.StatusCreated {
				t.Fatalf("a GUID: status = %d", recorder.Code)
			}
			continue
		}
		if recorder.Code != http.StatusNotFound || code(t, recorder) != chattemplates.CodeNotFound || len(store.saved) != 0 {
			t.Fatalf("project %q: status = %d code = %q stored %d", project, recorder.Code, code(t, recorder), len(store.saved))
		}
		if want == "" {
			want = recorder.Body.String()
		} else if recorder.Body.String() != want {
			t.Fatalf("project %q answered %s, the others %s", project, recorder.Body.String(), want)
		}
	}
}
