package projectchatdiscovery

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	chatdiscoveryapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/chatdiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

type switchStub struct {
	enabled bool
	err     error
	actor   objectids.UserID
}

func (s *switchStub) State(_ context.Context, id objectids.ProjectID) (chatdiscoveryapp.ProjectState, error) {
	return chatdiscoveryapp.ProjectState{ProjectID: id, Enabled: s.enabled}, s.err
}

func (s *switchStub) Set(_ context.Context, id objectids.ProjectID, actor objectids.UserID, enabled bool) (chatdiscoveryapp.ProjectState, error) {
	s.actor, s.enabled = actor, enabled
	return chatdiscoveryapp.ProjectState{ProjectID: id, Enabled: enabled}, s.err
}

func serve(t *testing.T, handler *Handler, method, project, body string) *httptest.ResponseRecorder {
	t.Helper()
	router := chi.NewRouter()
	router.Get(ProjectPath, handler.Get)
	router.Put(ProjectPath, handler.Put)
	request := httptest.NewRequest(method, "/project_chat_discovery/prompt_lib/"+project, strings.NewReader(body))
	user := auth.User{ID: objectids.UserIDFromTestNumber(3).String(), UserID: objectids.UserIDFromTestNumber(3).String()}
	request = request.WithContext(auth.ContextWithUser(request.Context(), user))
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

func TestGetAnswersTheSwitchAndPutStoresIt(t *testing.T) {
	stub := &switchStub{enabled: true}
	handler := NewHandler(stub)
	project := objectids.ProjectIDFromTestNumber(7).String()

	got := serve(t, handler, http.MethodGet, project, "")
	if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"enabled":true`) {
		t.Fatalf("GET = %d %s", got.Code, got.Body.String())
	}
	put := serve(t, handler, http.MethodPut, project, `{"enabled": false}`)
	if put.Code != http.StatusOK || !strings.Contains(put.Body.String(), `"enabled":false`) || stub.enabled {
		t.Fatalf("PUT = %d %s enabled=%v", put.Code, put.Body.String(), stub.enabled)
	}
	if stub.actor != objectids.UserIDFromTestNumber(3) {
		t.Errorf("actor = %v, want the signed-in user", stub.actor)
	}
}

func TestPutRefusesABodyThatIsNotOneBoolean(t *testing.T) {
	handler := NewHandler(&switchStub{enabled: true})
	project := objectids.ProjectIDFromTestNumber(7).String()
	for _, body := range []string{``, `{}`, `{"enabled": null}`, `{"enabled": "yes"}`, `{"enabled": true, "other": 1}`, `[true]`} {
		if got := serve(t, handler, http.MethodPut, project, body).Code; got != http.StatusBadRequest {
			t.Errorf("body %q: status %d, want 400", body, got)
		}
	}
}

func TestAnUnknownProjectAnswers404AndNoStoreAnswers503(t *testing.T) {
	missing := NewHandler(&switchStub{err: chatdiscoveryapp.ErrProjectNotFound})
	if got := serve(t, missing, http.MethodGet, objectids.ProjectIDFromTestNumber(7).String(), "").Code; got != http.StatusNotFound {
		t.Errorf("a project with no tenant schema: %d, want 404", got)
	}
	if got := serve(t, NewHandler(&switchStub{}), http.MethodGet, "not-a-guid", "").Code; got != http.StatusNotFound {
		t.Errorf("a bad id: %d, want 404", got)
	}
	if got := serve(t, NewHandler(nil), http.MethodGet, objectids.ProjectIDFromTestNumber(7).String(), "").Code; got != http.StatusServiceUnavailable {
		t.Errorf("no store: %d, want 503", got)
	}
}
