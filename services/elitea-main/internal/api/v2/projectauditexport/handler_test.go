package projectauditexport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

var p7 = objectids.ProjectIDFromTestNumber(7)

type fakeSinks struct {
	err     error
	project objectids.ProjectID
	sinkID  string
	actor   auditexport.SinkActor
	in      *auditexport.ProjectSinkInput
	patch   *auditexport.ProjectSinkPatch
	reason  string
	called  string
}

func (f *fakeSinks) record(name string, project objectids.ProjectID, id string, actor auditexport.SinkActor) {
	f.called, f.project, f.sinkID, f.actor = name, project, id, actor
}

func (f *fakeSinks) List(_ context.Context, p objectids.ProjectID) ([]auditexport.AdminSink, error) {
	f.record("list", p, "", auditexport.SinkActor{})
	return []auditexport.AdminSink{{ID: "s1", Name: "siem", Type: auditexport.SinkTypeWebhook,
		Filter: auditexport.StoredFilter{Projects: []objectids.ProjectID{objectids.ProjectIDFromTestNumber(9)}}}}, f.err
}

func (f *fakeSinks) Get(_ context.Context, p objectids.ProjectID, id string) (auditexport.AdminSink, error) {
	f.record("get", p, id, auditexport.SinkActor{})
	return auditexport.AdminSink{ID: id, Name: "siem"}, f.err
}

func (f *fakeSinks) Create(_ context.Context, p objectids.ProjectID, in auditexport.ProjectSinkInput, a auditexport.SinkActor) (auditexport.AdminSink, error) {
	f.record("create", p, "", a)
	f.in = &in
	return auditexport.AdminSink{ID: "s1", Name: in.Name}, f.err
}

func (f *fakeSinks) Update(_ context.Context, p objectids.ProjectID, id string, patch auditexport.ProjectSinkPatch, a auditexport.SinkActor) (auditexport.AdminSink, error) {
	f.record("update", p, id, a)
	f.patch = &patch
	return auditexport.AdminSink{ID: id}, f.err
}

func (f *fakeSinks) Delete(_ context.Context, p objectids.ProjectID, id string, a auditexport.SinkActor, reason string) error {
	f.record("delete", p, id, a)
	f.reason = reason
	return f.err
}

func (f *fakeSinks) Test(_ context.Context, p objectids.ProjectID, id string, a auditexport.SinkActor) (auditexport.SinkTestResult, error) {
	f.record("test", p, id, a)
	return auditexport.SinkTestResult{SinkID: id, Outcome: "delivered"}, f.err
}

func (f *fakeSinks) ProjectSettings(context.Context) (auditexport.ProjectSinkSettingsView, error) {
	f.called = "settings"
	return auditexport.ProjectSinkSettingsView{Enabled: true, IdentityCeiling: "pseudonymous", ContentCeiling: "metadata"}, f.err
}

func serve(h *Handler, method, path, body string) *httptest.ResponseRecorder {
	router := chi.NewRouter()
	router.Get(SinksPath, h.List)
	router.Post(SinksPath, h.Create)
	router.Get(SinkPath, h.Get)
	router.Put(SinkPath, h.Update)
	router.Delete(SinkPath, h.Delete)
	router.Post(SinkTestPath, h.Test)
	router.Get(SettingsPath, h.Settings)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	req = req.WithContext(auth.ContextWithUser(req.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000041", UserID: "00000000-0000-0000-0000-000000000041"}))
	router.ServeHTTP(rec, req)
	return rec
}

func code(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct{ Code string }
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	return body.Code
}

// Every route takes the path project and the signed-in actor to the
// service.
func TestRoutesPassTheProjectAndTheActor(t *testing.T) {
	for name, tc := range map[string]struct {
		method, path, body string
		want               int
	}{
		"list":     {http.MethodGet, "/projects/" + p7.String() + "/audit_export/sinks", "", http.StatusOK},
		"create":   {http.MethodPost, "/projects/" + p7.String() + "/audit_export/sinks", `{"name":"siem","target":"https://r.example/in"}`, http.StatusCreated},
		"get":      {http.MethodGet, "/projects/" + p7.String() + "/audit_export/sinks/s1", "", http.StatusOK},
		"update":   {http.MethodPut, "/projects/" + p7.String() + "/audit_export/sinks/s1", `{"enabled":false}`, http.StatusOK},
		"delete":   {http.MethodDelete, "/projects/" + p7.String() + "/audit_export/sinks/s1", `{"reason":"gone"}`, http.StatusNoContent},
		"test":     {http.MethodPost, "/projects/" + p7.String() + "/audit_export/sinks/s1/test", "", http.StatusOK},
		"settings": {http.MethodGet, "/projects/" + p7.String() + "/audit_export/settings", "", http.StatusOK},
	} {
		fake := &fakeSinks{}
		rec := serve(NewHandler(fake), tc.method, tc.path, tc.body)
		if rec.Code != tc.want || fake.called != name {
			t.Errorf("%s: %d (called %q), want %d", name, rec.Code, fake.called, tc.want)
			continue
		}
		if name != "settings" && fake.project != p7 {
			t.Errorf("%s: project %s, want %s", name, fake.project, p7)
		}
		if strings.HasPrefix(name, "create") || name == "update" || name == "delete" || name == "test" {
			if fake.actor.UserID != objectids.UserIDFromTestNumber(41) {
				t.Errorf("%s: actor %s, want 41", name, fake.actor.UserID)
			}
		}
	}
}

// The project body is the administrator's narrowed: no signal switch, no
// projects filter, no secret a webhook does not take. Each is refused by
// the decoder before the service.
func TestTheBodyIsNarrowed(t *testing.T) {
	for name, body := range map[string]string{
		"signals switch":   `{"name":"a","target":"https://r.example","signals_enabled":true}`,
		"projects filter":  `{"name":"a","target":"https://r.example","filter":{"projects":[9]}}`,
		"otlp secret":      `{"name":"a","target":"https://r.example","secrets":{"otlp_headers":"{}"}}`,
		"unknown field":    `{"name":"a","target":"https://r.example","origin":"administrator"}`,
		"trailing content": `{"name":"a","target":"https://r.example"} {}`,
		"not json":         `name=a`,
	} {
		fake := &fakeSinks{}
		rec := serve(NewHandler(fake), http.MethodPost, "/projects/"+p7.String()+"/audit_export/sinks", body)
		if rec.Code != http.StatusBadRequest || code(t, rec) != ErrInvalidRequest || fake.called != "" {
			t.Errorf("%s: %d %q (called %q), want 400 invalid_request and no call", name, rec.Code, code(t, rec), fake.called)
		}
	}
	for name, body := range map[string]string{
		"signals switch":  `{"signals_enabled":true}`,
		"projects filter": `{"filter":{"projects":[9]}}`,
	} {
		fake := &fakeSinks{}
		rec := serve(NewHandler(fake), http.MethodPut, "/projects/"+p7.String()+"/audit_export/sinks/s1", body)
		if rec.Code != http.StatusBadRequest || fake.called != "" {
			t.Errorf("update %s: %d (called %q), want 400 and no call", name, rec.Code, fake.called)
		}
	}
}

// A view never carries a projects filter or a signal switch, and the
// create takes the filter without projects.
func TestTheViewHasNoProjectsOrSignalSwitch(t *testing.T) {
	rec := serve(NewHandler(&fakeSinks{}), http.MethodGet, "/projects/"+p7.String()+"/audit_export/sinks", "")
	if strings.Contains(rec.Body.String(), "projects") || strings.Contains(rec.Body.String(), "signals_enabled") ||
		strings.Contains(rec.Body.String(), "origin") {
		t.Fatalf("list view = %s; want no projects, signals_enabled or origin", rec.Body.String())
	}
	fake := &fakeSinks{}
	serve(NewHandler(fake), http.MethodPost, "/projects/"+p7.String()+"/audit_export/sinks",
		`{"name":"siem","target":"https://r.example/in","filter":{"min_severity":"high"},"identity_mode":"pseudonymous","content_level":"metadata"}`)
	if fake.in == nil || fake.in.Filter == nil || fake.in.Filter.Projects != nil || fake.in.Filter.MinSeverity != "high" ||
		fake.in.SignalsEnabled != nil || fake.in.IdentityMode != "pseudonymous" {
		t.Fatalf("create input = %+v", fake.in)
	}
}

// The service's refusals keep their stable code; the platform setting off
// is a 403 project_sinks_disabled; any other error is a fixed 503.
func TestErrorsAreMapped(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want int
		code string
	}{
		"setting off":       {&auditexport.SinkError{Code: auditexport.SinkErrProjectSinksDisabled, Message: "off"}, http.StatusForbidden, auditexport.SinkErrProjectSinksDisabled},
		"identity ceiling":  {&auditexport.SinkError{Code: auditexport.SinkErrAboveIdentityCeiling, Message: "ceiling"}, http.StatusForbidden, auditexport.SinkErrAboveIdentityCeiling},
		"content ceiling":   {&auditexport.SinkError{Code: auditexport.SinkErrAboveContentCeiling, Message: "ceiling"}, http.StatusForbidden, auditexport.SinkErrAboveContentCeiling},
		"unsupported":       {&auditexport.SinkError{Code: auditexport.SinkErrProjectSinkUnsupported, Message: "webhook"}, http.StatusBadRequest, auditexport.SinkErrProjectSinkUnsupported},
		"not found":         {&auditexport.SinkError{Code: auditexport.SinkErrNotFound, Message: "nf"}, http.StatusNotFound, auditexport.SinkErrNotFound},
		"target not listed": {&auditexport.SinkError{Code: auditexport.SinkErrTargetNotAllowed, Message: "t"}, http.StatusForbidden, auditexport.SinkErrTargetNotAllowed},
		"store failure":     {errors.New("password=hunter2"), http.StatusServiceUnavailable, ErrStoreUnavailable},
		"sink busy":         {fmt.Errorf("sink lock: timeout: %w", auditexport.ErrSinkBusy), http.StatusServiceUnavailable, ErrStoreUnavailable},
	} {
		rec := serve(NewHandler(&fakeSinks{err: tc.err}), http.MethodPost, "/projects/"+p7.String()+"/audit_export/sinks",
			`{"name":"siem","target":"https://r.example/in"}`)
		if rec.Code != tc.want || code(t, rec) != tc.code || strings.Contains(rec.Body.String(), "hunter2") {
			t.Errorf("%s: %d %s, want %d %s", name, rec.Code, rec.Body.String(), tc.want, tc.code)
		}
		// Only a busy sink says when to come back: nothing changed.
		if busy := rec.Header().Get("Retry-After") != ""; busy != errors.Is(tc.err, auditexport.ErrSinkBusy) {
			t.Errorf("%s: Retry-After %q", name, rec.Header().Get("Retry-After"))
		}
	}
}

func TestBadProjectAndNoService(t *testing.T) {
	for _, path := range []string{"/projects/x/audit_export/sinks", "/projects/7/audit_export/sinks", "/projects/00000000-0000-0000-0000-000000000000/audit_export/sinks", "/projects/" + strings.ToUpper("0000000a-0000-4000-8000-00000000000a") + "/audit_export/sinks"} {
		fake := &fakeSinks{}
		if rec := serve(NewHandler(fake), http.MethodGet, path, ""); rec.Code != http.StatusNotFound || fake.called != "" {
			t.Errorf("%s: %d (called %q), want 404", path, rec.Code, fake.called)
		}
	}
	for _, h := range []*Handler{NewHandler(nil), NewHandler((*auditexport.ProjectSinkService)(nil))} {
		if rec := serve(h, http.MethodGet, "/projects/"+p7.String()+"/audit_export/sinks", ""); rec.Code != http.StatusServiceUnavailable || code(t, rec) != ErrStoreUnavailable {
			t.Errorf("no service: %d %s, want 503 sink_store_unavailable", rec.Code, rec.Body.String())
		}
	}
}
