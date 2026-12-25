package evaluation_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/evaluation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

func statusOf(err error) int {
	var apiErr *apierr.APIError
	if errors.As(err, &apiErr) {
		return apiErr.Status
	}
	return 0
}

func adhocRepo() *recordingRepo {
	agent := 7
	return &recordingRepo{stored: []evaluation.Dimension{{
		ID: oid(1), Name: "Helpfulness", Tier: evaluation.TierAgentAdhoc, ApplicationID: new(objectids.ApplicationIDFromTestNumber(uint64(int64(agent)))),
		AllowedEngines: []string{evaluation.EngineAI}, ScaleType: evaluation.ScaleContinuous,
		ScaleMin: 0, ScaleMax: 100, Polarity: evaluation.PolarityHigherBetter, DefaultWeight: 1,
	}}}
}

func bodyWithTier(tier string) string {
	if tier == "" {
		return strings.Replace(validBody, `"tier": "project",`, "", 1)
	}
	return strings.Replace(validBody, `"tier": "project"`, `"tier": "`+tier+`"`, 1)
}

// newPromotingRouter is newTestRouter with the create-permission check wired,
// answering `mayCreate` (or `err`) for every request.
func newPromotingRouter(repo evaluation.Repository, mayCreate bool, err error) http.Handler {
	handler := evaluation.NewHandler(repo, evaluation.WithCreatePermissionCheck(func(*http.Request) (bool, error) {
		return mayCreate, err
	}))
	r := chi.NewRouter()
	r.Post("/eval_dimensions/prompt_lib/{projectID}", handler.Create)
	r.Put("/eval_dimension/prompt_lib/{projectID}/{dimensionID}", handler.Update)
	return r
}

// Legacy issue 6669: the owner of a private project could not make an agent
// dimension available across the project. A PUT with `tier: project` on an
// `agent_adhoc` row now promotes it and clears the agent.
func TestUpdatePromotesAnAgentDimensionToTheProject(t *testing.T) {
	t.Parallel()

	repo := adhocRepo()
	response := do(t, newPromotingRouter(repo, true, nil), http.MethodPut, "/eval_dimension/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000001", bodyWithTier("project"))
	if response.Code != http.StatusOK {
		t.Fatalf("update: expected 200, got %d: %s", response.Code, response.Body.String())
	}
	var got evaluation.Dimension
	if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Tier != evaluation.TierProject || got.ApplicationID != nil {
		t.Fatalf("answered tier %q application %v, want project and no agent", got.Tier, got.ApplicationID)
	}
	if repo.stored[0].Tier != evaluation.TierProject || repo.stored[0].ApplicationID != nil {
		t.Fatalf("stored tier %q application %v, want project and no agent", repo.stored[0].Tier, repo.stored[0].ApplicationID)
	}
}

// A promotion adds a dimension to the project library, so it is a create: a
// caller holding dimension.update WITHOUT dimension.create gets a 403 and the
// row keeps its agent scope. So does every caller when the composition root
// wired no check at all.
func TestPromotionNeedsTheCreatePermission(t *testing.T) {
	t.Parallel()

	routers := map[string]func(evaluation.Repository) http.Handler{
		"update without create": func(repo evaluation.Repository) http.Handler { return newPromotingRouter(repo, false, nil) },
		"no check wired":        newTestRouter,
	}
	for name, router := range routers {
		repo := adhocRepo()
		response := do(t, router(repo), http.MethodPut, "/eval_dimension/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000001", bodyWithTier("project"))
		if response.Code != http.StatusForbidden {
			t.Errorf("%s: expected 403, got %d: %s", name, response.Code, response.Body.String())
		}
		if stored := repo.stored[0]; stored.Tier != evaluation.TierAgentAdhoc || stored.ApplicationID == nil || *stored.ApplicationID != objectids.ApplicationIDFromTestNumber(7) {
			t.Errorf("%s: stored tier %q application %v, want the agent scope kept", name, stored.Tier, stored.ApplicationID)
		}
	}

	// A resolution failure fails the request; it is not read as either answer.
	repo := adhocRepo()
	failing := newPromotingRouter(repo, false, errors.New("resolver down"))
	if code := do(t, failing, http.MethodPut, "/eval_dimension/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000001", bodyWithTier("project")).Code; code != http.StatusInternalServerError {
		t.Errorf("resolver failure: expected 500, got %d", code)
	}
	if repo.stored[0].Tier != evaluation.TierAgentAdhoc {
		t.Errorf("resolver failure: stored tier changed to %q", repo.stored[0].Tier)
	}
}

// Editing a dimension that is ALREADY in the project library is an update,
// not a promotion: it needs no create permission, though the editor sends
// `tier: project` on every save.
func TestEditingAProjectDimensionNeedsNoCreatePermission(t *testing.T) {
	t.Parallel()

	repo := &recordingRepo{}
	router := newPromotingRouter(repo, false, nil)
	if created := do(t, router, http.MethodPost, "/eval_dimensions/prompt_lib/00000000-0000-0000-0000-000000000001", validBody); created.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", created.Code, created.Body.String())
	}
	body := strings.Replace(bodyWithTier("project"), `"Helpfulness"`, `"Helpfulness, renamed"`, 1)
	response := do(t, router, http.MethodPut, "/eval_dimension/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000001", body)
	if response.Code != http.StatusOK {
		t.Fatalf("update: expected 200, got %d: %s", response.Code, response.Body.String())
	}
}

// Demotion is refused with 409 and the stored row does not change.
func TestUpdateRefusesToDemoteAProjectDimension(t *testing.T) {
	t.Parallel()

	repo := &recordingRepo{}
	router := newTestRouter(repo)
	if created := do(t, router, http.MethodPost, "/eval_dimensions/prompt_lib/00000000-0000-0000-0000-000000000001", validBody); created.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", created.Code, created.Body.String())
	}
	body := strings.Replace(bodyWithTier("agent_adhoc"), `"code": ""`, `"application_id":"00000000-0000-0000-0000-000000000007", "code": ""`, 1)
	response := do(t, router, http.MethodPut, "/eval_dimension/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000001", body)
	if response.Code != http.StatusConflict {
		t.Fatalf("update: expected 409, got %d: %s", response.Code, response.Body.String())
	}
	if repo.stored[0].Tier != evaluation.TierProject {
		t.Fatalf("stored tier = %q, want project", repo.stored[0].Tier)
	}
}

// A body WITHOUT a tier keeps the stored scope. Normalize would otherwise
// default it to `project` and promote the dimension without a request.
func TestUpdateWithoutATierKeepsTheStoredScope(t *testing.T) {
	t.Parallel()

	repo := adhocRepo()
	response := do(t, newTestRouter(repo), http.MethodPut, "/eval_dimension/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000001", bodyWithTier(""))
	if response.Code != http.StatusOK {
		t.Fatalf("update: expected 200, got %d: %s", response.Code, response.Body.String())
	}
	if repo.stored[0].Tier != evaluation.TierAgentAdhoc || repo.stored[0].ApplicationID == nil {
		t.Fatalf("stored tier %q application %v, want the agent scope kept", repo.stored[0].Tier, repo.stored[0].ApplicationID)
	}
}

// An update body's `application_id` cannot re-bind an agent dimension to
// another agent, with no tier or with the stored `agent_adhoc` tier. The
// handler must hand the repository NO application id at all: the repository
// keeps the stored one, so a refactor that forwarded the body's value would
// move a rubric between agents silently.
func TestUpdateCannotRebindAnAgentDimensionToAnotherAgent(t *testing.T) {
	t.Parallel()

	for _, tier := range []string{"", "agent_adhoc"} {
		repo := &bindingRecordingRepo{recordingRepo: adhocRepo()}
		body := strings.Replace(bodyWithTier(tier), `"code": ""`, `"application_id":"00000000-0000-0000-0000-000000000002", "code": ""`, 1)
		response := do(t, newTestRouter(repo), http.MethodPut, "/eval_dimension/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000001", body)
		if response.Code != http.StatusOK {
			t.Fatalf("tier %q: expected 200, got %d: %s", tier, response.Code, response.Body.String())
		}
		if repo.sawApplicationID != nil {
			t.Errorf("tier %q: the handler forwarded application_id %s to the repository", tier, *repo.sawApplicationID)
		}
		stored := repo.stored[0]
		if stored.Tier != evaluation.TierAgentAdhoc || stored.ApplicationID == nil || *stored.ApplicationID != objectids.ApplicationIDFromTestNumber(7) {
			t.Errorf("tier %q: stored tier %q application %v, want agent_adhoc bound to agent 7", tier, stored.Tier, stored.ApplicationID)
		}
	}
}

// bindingRecordingRepo records the application id the handler handed to Update.
type bindingRecordingRepo struct {
	*recordingRepo
	sawApplicationID *objectids.ApplicationID
}

func (r *bindingRecordingRepo) Update(ctx context.Context, projectID, id string, d evaluation.Dimension) (evaluation.Dimension, error) {
	r.sawApplicationID = d.ApplicationID
	return r.recordingRepo.Update(ctx, projectID, id, d)
}

// The update body may not ask for the platform tier or an unknown one.
func TestUpdateRefusesAnUnauthorableTier(t *testing.T) {
	t.Parallel()

	for _, tier := range []string{"platform", "galaxy"} {
		repo := adhocRepo()
		response := do(t, newTestRouter(repo), http.MethodPut, "/eval_dimension/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000001", bodyWithTier(tier))
		if response.Code != http.StatusBadRequest {
			t.Errorf("tier %q: expected 400, got %d: %s", tier, response.Code, response.Body.String())
		}
		if repo.stored[0].Tier != evaluation.TierAgentAdhoc {
			t.Errorf("tier %q: stored tier changed to %q", tier, repo.stored[0].Tier)
		}
	}
}

func TestResolveTierUpdate(t *testing.T) {
	t.Parallel()

	cases := []struct {
		stored, requested string
		mayCreate         bool
		want              string
		status            int
	}{
		{evaluation.TierAgentAdhoc, "", false, evaluation.TierAgentAdhoc, 0},
		{evaluation.TierProject, "", false, evaluation.TierProject, 0},
		{evaluation.TierProject, evaluation.TierProject, false, evaluation.TierProject, 0},
		{evaluation.TierAgentAdhoc, evaluation.TierAgentAdhoc, false, evaluation.TierAgentAdhoc, 0},
		{evaluation.TierAgentAdhoc, evaluation.TierProject, true, evaluation.TierProject, 0},
		{evaluation.TierAgentAdhoc, evaluation.TierProject, false, "", http.StatusForbidden},
		{evaluation.TierProject, evaluation.TierAgentAdhoc, true, "", http.StatusConflict},
		{evaluation.TierProject, evaluation.TierPlatform, true, "", http.StatusBadRequest},
	}
	for _, tc := range cases {
		got, err := evaluation.ResolveTierUpdate(tc.stored, tc.requested, tc.mayCreate)
		if tc.status == 0 {
			if err != nil || got != tc.want {
				t.Errorf("%s -> %q: got %q %v, want %q", tc.stored, tc.requested, got, err, tc.want)
			}
			continue
		}
		recorder := statusOf(err)
		if recorder != tc.status {
			t.Errorf("%s -> %q: status %d, want %d", tc.stored, tc.requested, recorder, tc.status)
		}
	}
}
