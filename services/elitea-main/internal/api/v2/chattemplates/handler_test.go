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

// fakeStore records what the handler hands it and answers a chosen error.
type fakeStore struct {
	saved []domain.Template
	err   error
}

func (s *fakeStore) List(context.Context, objectids.ProjectID) ([]domain.Stored, error) {
	return nil, s.err
}
func (s *fakeStore) Create(_ context.Context, _ objectids.ProjectID, _ int64, template domain.Template) (domain.Stored, error) {
	s.saved = append(s.saved, template)
	return domain.Stored{ID: 1, Name: template.Name}, s.err
}
func (s *fakeStore) Update(_ context.Context, _ objectids.ProjectID, _ int64, template domain.Template) (domain.Stored, error) {
	s.saved = append(s.saved, template)
	return domain.Stored{ID: 1, Name: template.Name}, s.err
}
func (s *fakeStore) Delete(context.Context, objectids.ProjectID, int64) error { return s.err }

func serve(store *fakeStore, method, path, body string) *httptest.ResponseRecorder {
	handler := chattemplates.NewHandler(store, 99)
	router := chi.NewRouter()
	router.Post(chattemplates.TemplatesPath, handler.Create)
	router.Put(chattemplates.TemplatePath, handler.Update)
	router.Delete(chattemplates.TemplatePath, handler.Delete)
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request = request.WithContext(auth.ContextWithUser(request.Context(), auth.User{ID: "7", UserID: "7"}))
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
	const path = "/chat_templates/prompt_lib/5/templates"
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
		items = append(items, fmt.Sprintf(`{"kind":"skill","id":%d}`, id))
	}
	return `{"name":"A","participants":[` + strings.Join(items, ",") + `]}`
}

func TestASaveIsCheckedBeforeTheStoreSeesIt(t *testing.T) {
	const path = "/chat_templates/prompt_lib/5/templates"
	for name, body := range map[string]string{
		"no name":                  `{"name":"  ","participants":[]}`,
		"an unknown kind":          `{"name":"A","participants":[{"kind":"model","id":1}]}`,
		"a listed twice":           `{"name":"A","participants":[{"kind":"agent","id":1},{"kind":"agent","id":1}]}`,
		"another project's skill":  `{"name":"A","participants":[{"kind":"skill","id":1,"project_id":6}]}`,
		"the public project skill": `{"name":"A","participants":[{"kind":"skill","id":1,"project_id":99}]}`,
		"another project's agent":  `{"name":"A","participants":[{"kind":"agent","id":1,"project_id":6}]}`,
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
	body := `{"name":" Shared ","is_default":true,"participants":[{"kind":"agent","id":4,"project_id":99,"name":"ignored"},{"kind":"skill","id":2}]}`
	if recorder := serve(store, http.MethodPost, "/chat_templates/prompt_lib/5/templates", body); recorder.Code != http.StatusCreated {
		t.Fatalf("status = %d: %s", recorder.Code, recorder.Body.String())
	}
	saved := store.saved[0]
	if saved.Name != "Shared" || !saved.Default || saved.Participants[0].ProjectID != 99 || saved.Participants[1].ProjectID != 5 {
		t.Fatalf("saved = %+v: the name is trimmed, a catalogue agent keeps the public project and a participant with none gets the template's", saved)
	}
}
