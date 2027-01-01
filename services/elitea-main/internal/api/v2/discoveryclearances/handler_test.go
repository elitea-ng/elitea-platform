package discoveryclearances

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

type repository struct {
	list    List
	err     error
	deleted []objectids.ObjectID
	reads   int
}

func (r *repository) List(context.Context, string, string) (List, error) {
	r.reads++
	return r.list, r.err
}

func (r *repository) Delete(_ context.Context, _, _ string, id objectids.ObjectID) error {
	r.deleted = append(r.deleted, id)
	return r.err
}

func serve(repo *repository, readable error, method, path string) *httptest.ResponseRecorder {
	handler := NewHandler(repo, func(context.Context, string, string) error { return readable })
	router := chi.NewRouter()
	router.Get(ListPath, handler.List)
	router.Delete(DeletePath, handler.Delete)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(method, path, nil))
	return w
}

const (
	listPath   = "/conversation_discovery_clearances/prompt_lib/p/c"
	deletePath = "/conversation_discovery_clearance/prompt_lib/p/c/"
)

// An empty chat answers two empty lists, never null.
func TestTheListOfAnEmptyChat(t *testing.T) {
	w := serve(&repository{}, nil, http.MethodGet, listPath)
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"rows":[],"questions":[]}` ||
		w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
}

func TestDeleteTakesOneAnswer(t *testing.T) {
	id := objectids.ObjectIDFromTestNumber(9)
	repo := &repository{}
	if w := serve(repo, nil, http.MethodDelete, deletePath+id.String()); w.Code != http.StatusNoContent ||
		len(repo.deleted) != 1 || repo.deleted[0] != id {
		t.Fatalf("status = %d, deleted = %v", w.Code, repo.deleted)
	}
	repo = &repository{}
	if w := serve(repo, nil, http.MethodDelete, deletePath+"9"); w.Code != http.StatusNotFound || len(repo.deleted) != 0 {
		t.Fatalf("a number: status = %d, deleted = %v", w.Code, repo.deleted)
	}
}

// A person who cannot read the chat reaches no row of it.
func TestAChatThatThePersonCannotRead(t *testing.T) {
	repo := &repository{}
	hidden := apierr.NotFound("conversation not found")
	for method, path := range map[string]string{
		http.MethodGet: listPath, http.MethodDelete: deletePath + objectids.ObjectIDFromTestNumber(9).String(),
	} {
		if w := serve(repo, hidden, method, path); w.Code != http.StatusNotFound {
			t.Errorf("%s: status = %d", method, w.Code)
		}
	}
	if repo.reads != 0 || len(repo.deleted) != 0 {
		t.Fatalf("the storage was reached: %+v", repo)
	}
}
