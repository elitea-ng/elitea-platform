package drafts

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/predict"
)

type oneAnswer struct{ calls int }

func (o *oneAnswer) Complete(context.Context, predict.CompletionRequest) (string, error) {
	o.calls++
	return `{"state":{},"entry_point":"a","nodes":[]}`, nil
}

// An answer that cannot be checked because the schema did not load is the
// server's failure: a 500 with its own code, and no repair is spent on it.
func TestAnUnavailableSchemaIsAServerErrorNotAModelIssue(t *testing.T) {
	if _, err := loadPipelineSchema(); err != nil {
		t.Fatal(err)
	}
	saved, savedErr := pipelineSchema, pipelineSchemaErr
	pipelineSchema, pipelineSchemaErr = nil, errors.New("the embedded spec is damaged")
	t.Cleanup(func() { pipelineSchema, pipelineSchemaErr = saved, savedErr })

	completer := &oneAnswer{}
	handler := NewHandler(completer)
	router := chi.NewRouter()
	router.Post("/generate_pipeline_draft/prompt_lib/{projectID}", handler.GeneratePipelineDraft)
	request := httptest.NewRequest(http.MethodPost, "/generate_pipeline_draft/prompt_lib/7", strings.NewReader(`{"user_description":"echo the text"}`))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)

	body := recorder.Body.String()
	if recorder.Code != http.StatusInternalServerError || !strings.Contains(body, PipelineSchemaUnavailableCode) {
		t.Fatalf("status = %d body=%s", recorder.Code, body)
	}
	if strings.Contains(body, "damaged") || strings.Contains(body, "R_SCHEMA") {
		t.Errorf("the body leaks the cause or reads as a model issue: %s", body)
	}
	if completer.calls != 1 {
		t.Errorf("completions = %d, want the one that was spent and no repair", completer.calls)
	}
}
