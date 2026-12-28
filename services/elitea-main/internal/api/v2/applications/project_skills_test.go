package applications_test

// "Use project skills" (ADR-0050 amendment 3, decisions 3 and 8): on for a
// new agent's first draft, never added to a version made from another, a
// boolean only, and every change audited.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/go-chi/chi/v5"

	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/applications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/projectskills"
)

type createRecordingRepo struct {
	mockRepo
	created  applications.CreateRequest
	versions []applications.Version
}

func (m *createRecordingRepo) Create(ctx context.Context, req applications.CreateRequest) (applications.Application, error) {
	m.created = req
	return m.mockRepo.Create(ctx, req)
}

func (m *createRecordingRepo) CreateVersion(_ context.Context, _, _ string, v applications.Version) (applications.Version, error) {
	m.versions = append(m.versions, v)
	v.ID = "00000000-0000-0000-0000-000000000088"
	return v, nil
}

type auditSink struct {
	mu     sync.Mutex
	events []audit.Event
}

func (s *auditSink) Record(_ context.Context, event audit.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, event)
}

func projectSkillsRouter(repo applications.Repository, sink *auditSink) *chi.Mux {
	h := handler.NewHandler(repo).WithAuditRecorder(sink)
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req.WithContext(auth.ContextWithUser(req.Context(),
				auth.User{ID: "00000000-0000-0000-0000-000000000001", UserID: "00000000-0000-0000-0000-000000000001", Email: "one@elitea.ai"})))
		})
	})
	r.Post("/applications/prompt_lib/{projectID}", h.Create)
	r.Post("/versions/prompt_lib/{projectID}/{applicationID}", h.CreateVersion)
	r.Put("/version/prompt_lib/{projectID}/{applicationID}/{versionID}", h.UpdateVersion)
	return r
}

func send(r http.Handler, method, target string, body any) *httptest.ResponseRecorder {
	encoded, _ := json.Marshal(body)
	req := httptest.NewRequest(method, target, bytes.NewReader(encoded))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func TestANewAgentsFirstDraftHasUseProjectSkillsOn(t *testing.T) {
	repo := &createRecordingRepo{}
	rec := send(projectSkillsRouter(repo, &auditSink{}), http.MethodPost, "/applications/prompt_lib/00000000-0000-0000-0000-000000000001", map[string]any{
		"name": "Agent", "versions": []any{map[string]any{"name": "base", "instructions": "x"}},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if !projectskills.Enabled(repo.created.InitialVersion.Meta) {
		t.Fatalf("meta = %v", repo.created.InitialVersion.Meta)
	}
	// A create that states it off keeps it off.
	off := &createRecordingRepo{}
	send(projectSkillsRouter(off, &auditSink{}), http.MethodPost, "/applications/prompt_lib/00000000-0000-0000-0000-000000000001", map[string]any{
		"name": "Agent", "versions": []any{map[string]any{"name": "base", "meta": map[string]any{projectskills.MetaKey: false}}},
	})
	if projectskills.Enabled(off.created.InitialVersion.Meta) {
		t.Fatalf("stated off: meta = %v", off.created.InitialVersion.Meta)
	}
}

// A new version made from an existing one carries its source's meta; this
// path never adds the key, so a draft of a version from before the amendment
// stays off.
func TestANewVersionIsNotGivenUseProjectSkills(t *testing.T) {
	repo := &createRecordingRepo{}
	sink := &auditSink{}
	rec := send(projectSkillsRouter(repo, sink), http.MethodPost, "/versions/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002", map[string]any{
		"name": "draft-2", "meta": map[string]any{"step_limit": 10},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if _, present := repo.versions[0].Meta[projectskills.MetaKey]; present {
		t.Fatalf("meta = %v", repo.versions[0].Meta)
	}
	if len(sink.events) != 0 {
		t.Fatalf("events = %+v", sink.events)
	}
	// One that turns it on is a change from off, and is audited.
	send(projectSkillsRouter(repo, sink), http.MethodPost, "/versions/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002", map[string]any{
		"name": "draft-3", "meta": map[string]any{projectskills.MetaKey: true},
	})
	if len(sink.events) != 1 || !strings.Contains(sink.events[0].Action, "Turned on") ||
		sink.events[0].EntityGUID == nil || sink.events[0].EntityID != nil {
		t.Fatalf("events = %+v", sink.events)
	}
}

func TestUseProjectSkillsMustBeABoolean(t *testing.T) {
	for target, body := range map[string]map[string]any{
		"/applications/prompt_lib/00000000-0000-0000-0000-000000000001":                                                                      {"name": "Agent", "versions": []any{map[string]any{"name": "base", "meta": map[string]any{projectskills.MetaKey: "yes"}}}},
		"/versions/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002":                                     {"name": "draft", "meta": map[string]any{projectskills.MetaKey: 1}},
		"/version/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002/00000000-0000-0000-0000-000000000003": {"meta": map[string]any{projectskills.MetaKey: "on"}},
	} {
		method := http.MethodPost
		if strings.HasPrefix(target, "/version/") {
			method = http.MethodPut
		}
		repo := &createRecordingRepo{}
		if rec := send(projectSkillsRouter(repo, &auditSink{}), method, target, body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d body=%s", target, rec.Code, rec.Body.String())
		}
	}
}

// Decision 8: a save that states the setting writes an audit event naming
// the person, the version and the new value; a save that does not state it
// writes none. Without a pool the stored value is not known, so every stated
// value is audited (never a change left out); the compare against the stored
// value is TestUpdateVersionAuditsOnlyAChangeOfTheStoredSetting.
func TestAVersionSaveThatChangesUseProjectSkillsIsAudited(t *testing.T) {
	sink := &auditSink{}
	repo := &recordingRepo{}
	r := projectSkillsRouter(repo, sink)
	if rec := send(r, http.MethodPut, "/version/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002/00000000-0000-0000-0000-000000000003", map[string]any{"meta": map[string]any{projectskills.MetaKey: true}}); rec.Code != http.StatusCreated {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if len(sink.events) != 1 {
		t.Fatalf("events = %+v", sink.events)
	}
	event := sink.events[0]
	if event.UserGUID == nil || *event.UserGUID != objectids.UserIDFromTestNumber(1) || event.ProjectID == nil || *event.ProjectID != objectids.ProjectIDFromTestNumber(1) ||
		event.EntityType != "application_version" || event.EntityGUID == nil || event.EntityGUID.String() != "00000000-0000-0000-0000-000000000003" || event.EntityName != "" ||
		!strings.Contains(event.Action, "Turned on \"Use project skills\"") {
		t.Fatalf("event = %+v", event)
	}
	send(r, http.MethodPut, "/version/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002/00000000-0000-0000-0000-000000000003", map[string]any{"instructions": "y"})
	if len(sink.events) != 1 {
		t.Fatalf("a save that does not state the setting was audited: %+v", sink.events)
	}
	send(r, http.MethodPut, "/version/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002/00000000-0000-0000-0000-000000000003", map[string]any{"meta": map[string]any{projectskills.MetaKey: false}})
	if len(sink.events) != 2 || !strings.Contains(sink.events[1].Action, "Turned off") {
		t.Fatalf("events = %+v", sink.events)
	}
}
