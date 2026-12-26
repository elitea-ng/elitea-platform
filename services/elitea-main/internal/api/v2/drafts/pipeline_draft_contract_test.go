package drafts_test

// The contract of the pipeline draft routes (ADR-0037 amendment 1): what a
// caller sees for a request that lacks a field, for a deployment with no
// gateway, and while the draft itself is not built.

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	v2drafts "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/drafts"
)

const (
	pipelineApp     = "3f8c7a52-5b9e-4d4f-8a9c-1d2e3f405162"
	pipelineVersion = "9a1b2c3d-4e5f-4a6b-8c7d-0e1f2a3b4c5d"
	pipelineRev     = "0a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f9"
)

type pipelineRoute struct {
	name    string
	path    string
	handler func(*v2drafts.Handler) http.HandlerFunc
	body    string
}

var pipelineRoutes = []pipelineRoute{
	{"build", "/generate_pipeline_draft/prompt_lib/{projectID}", func(h *v2drafts.Handler) http.HandlerFunc { return h.GeneratePipelineDraft },
		`{"user_description":"summarise a ticket"}`},
	{"build stream", "/generate_pipeline_draft_stream/prompt_lib/{projectID}", func(h *v2drafts.Handler) http.HandlerFunc { return h.GeneratePipelineDraftStream },
		`{"user_description":"summarise a ticket"}`},
	{"edit", "/edit_pipeline_draft/prompt_lib/{projectID}", func(h *v2drafts.Handler) http.HandlerFunc { return h.EditPipelineDraft },
		`{"user_description":"add a step","application_id":"` + pipelineApp + `","version_id":"` + pipelineVersion + `","base_revision":"` + pipelineRev + `"}`},
	{"edit stream", "/edit_pipeline_draft_stream/prompt_lib/{projectID}", func(h *v2drafts.Handler) http.HandlerFunc { return h.EditPipelineDraftStream },
		`{"user_description":"add a step","application_id":"` + pipelineApp + `","version_id":"` + pipelineVersion + `","base_revision":"` + pipelineRev + `"}`},
}

func servePipeline(t *testing.T, r pipelineRoute, handler *v2drafts.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	mux := chi.NewRouter()
	mux.Post(r.path, r.handler(handler))
	request := httptest.NewRequest(http.MethodPost, strings.Replace(r.path, "{projectID}", "7", 1), strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)
	return recorder
}

type refusalBody struct {
	Code   string `json:"code"`
	Issues []struct {
		Field string `json:"field"`
	} `json:"issues"`
}

func TestPipelineDraftRoutesAnswerAMissingFieldWith422AndAMachineCode(t *testing.T) {
	for _, r := range pipelineRoutes {
		t.Run(r.name, func(t *testing.T) {
			completer := &stubCompleter{content: "{}"}
			recorder := servePipeline(t, r, v2drafts.NewHandler(completer), `{"user_description":"  "}`)
			if recorder.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
			}
			got := decode[refusalBody](t, recorder)
			if got.Code != v2drafts.PipelineRequestInvalidCode || len(got.Issues) == 0 || got.Issues[0].Field != "user_description" {
				t.Fatalf("body = %+v", got)
			}
			if completer.called != 0 {
				t.Error("the gateway was called for a request that lacks a field")
			}
		})
	}
}

func TestEditRequestNamesEveryMissingField(t *testing.T) {
	r := pipelineRoutes[2]
	recorder := servePipeline(t, r, v2drafts.NewHandler(&stubCompleter{}), `{"user_description":"x","base_revision":"abc"}`)
	if recorder.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d", recorder.Code)
	}
	var fields []string
	for _, issue := range decode[refusalBody](t, recorder).Issues {
		fields = append(fields, issue.Field)
	}
	if strings.Join(fields, ",") != "application_id,version_id,base_revision" {
		t.Fatalf("fields = %v", fields)
	}
}

func TestPipelineDraftRoutesRefuseAnIdThatIsNotAGUIDAsABadRequest(t *testing.T) {
	r := pipelineRoutes[2]
	body := `{"user_description":"x","application_id":"7","version_id":"` + pipelineVersion + `","base_revision":"` + pipelineRev + `"}`
	if recorder := servePipeline(t, r, v2drafts.NewHandler(&stubCompleter{}), body); recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestPipelineDraftRoutesAnswer503WithoutAGateway(t *testing.T) {
	for _, r := range pipelineRoutes {
		t.Run(r.name, func(t *testing.T) {
			recorder := servePipeline(t, r, v2drafts.NewHandler(nil), r.body)
			if recorder.Code != http.StatusServiceUnavailable || !strings.Contains(recorder.Body.String(), v2drafts.NotConfiguredCode) {
				t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
			}
		})
	}
}

// A deployment that composes no version reader cannot edit: the answer is a
// typed "not available", before any completion is made.
func TestEditRoutesAnswerATypedNotAvailableWithoutAVersionReader(t *testing.T) {
	for _, r := range pipelineRoutes[2:] {
		t.Run(r.name, func(t *testing.T) {
			completer := &stubCompleter{}
			recorder := servePipeline(t, r, v2drafts.NewHandler(completer), r.body)
			if recorder.Code != http.StatusNotImplemented || decode[refusalBody](t, recorder).Code != v2drafts.PipelineNotAvailableCode {
				t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
			}
			if completer.called != 0 {
				t.Error("a completion was made")
			}
		})
	}
}
