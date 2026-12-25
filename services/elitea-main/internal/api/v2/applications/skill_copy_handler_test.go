package applications_test

import (
	"context"
	"encoding/json"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/applications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applications"
)

type skillCopyCaptureRepo struct {
	mockRepo
	input applications.Version
}

func (r *skillCopyCaptureRepo) CreateVersion(ctx context.Context, project, application string, v applications.Version) (applications.Version, error) {
	r.input = v
	return r.mockRepo.CreateVersion(ctx, project, application, v)
}

func TestCreateVersionForwardsSkillSourceWithoutExposingIt(t *testing.T) {
	repo := &skillCopyCaptureRepo{}
	router := setupRouter(repo)
	router.Post("/api/v2/projects/{projectID}/applications/{applicationID}/versions", handler.NewHandler(repo).CreateVersion)
	request := httptest.NewRequest(http.MethodPost, "/api/v2/projects/00000000-0000-0000-0000-000000000001/applications/00000000-0000-0000-0000-000000000001/versions",
		strings.NewReader(`{"name":"copy","copy_skills_from_version_id":"00000000-0000-0000-0000-000000000042"}`))
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusCreated || repo.input.CopySkillsFromVersionID != objectids.SkillVersionIDFromTestNumber(42) {
		t.Fatalf("status=%d source=%s body=%s", recorder.Code, repo.input.CopySkillsFromVersionID, recorder.Body)
	}
	wire, err := json.Marshal(repo.input)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(wire), "copy_skills") || strings.Contains(recorder.Body.String(), "copy_skills") {
		t.Fatal("request-only copy option leaked into the version response or metadata")
	}
}

func TestCreateVersionForwardsToolSource(t *testing.T) {
	repo := &skillCopyCaptureRepo{}
	router := setupRouter(repo)
	router.Post("/api/v2/projects/{projectID}/applications/{applicationID}/versions", handler.NewHandler(repo).CreateVersion)
	request := httptest.NewRequest(http.MethodPost, "/api/v2/projects/00000000-0000-0000-0000-000000000001/applications/00000000-0000-0000-0000-000000000001/versions",
		strings.NewReader(`{"name":"copy","copy_tools_from_version_id":"00000000-0000-0000-0000-000000000007"}`))
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusCreated || repo.input.CopyToolsFromVersionID != objectids.ApplicationVersionIDFromTestNumber(7) || !repo.input.CopySkillsFromVersionID.IsZero() {
		t.Fatalf("status=%d tools=%s skills=%s", recorder.Code, repo.input.CopyToolsFromVersionID, repo.input.CopySkillsFromVersionID)
	}
	if strings.Contains(recorder.Body.String(), "copy_tools") {
		t.Fatal("request-only copy option leaked into the response")
	}
}
