package evaluation

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// scopedLibrary is a Repository that applies ListFilter the way the database
// repository does (eval_dimensions.go List): project rows always, platform rows
// when asked, and an `agent_adhoc` row only for the agent the filter names.
// The plain dimensionLibrary ignores the filter, which is how a run start that
// sent no agent passed its tests and failed for every user (#3422). This is a
// mirror of the SQL predicate: keep it in step with List. The real query is
// proved by TestEvalRunStartAcceptsOnlyTheRunAgentsAgentOnlyDimension in
// internal/infra/db/repos, which runs in CI's Postgres integration job.
type scopedLibrary struct{ rows []Dimension }

func (d scopedLibrary) List(_ context.Context, _ string, filter ListFilter) ([]Dimension, error) {
	out := []Dimension{}
	for _, row := range d.rows {
		switch row.Tier {
		case TierProject:
			out = append(out, row)
		case TierPlatform:
			if filter.IncludePlatform {
				out = append(out, row)
			}
		case TierAgentAdhoc:
			if row.ApplicationID != nil && filter.ApplicationID != nil && *row.ApplicationID == *filter.ApplicationID {
				out = append(out, row)
			}
		}
	}
	return out, nil
}
func (d scopedLibrary) Create(context.Context, string, Dimension) (Dimension, error) {
	return Dimension{}, nil
}
func (d scopedLibrary) Update(context.Context, string, string, Dimension) (Dimension, error) {
	return Dimension{}, nil
}
func (d scopedLibrary) Delete(context.Context, string, string) error { return nil }

func agentOnlyDimension(id string, agent int) Dimension {
	dimension := aiLibraryDimension()
	dimension.ID = id
	dimension.Name = "Agent marker " + id
	dimension.Tier = TierAgentAdhoc
	dimension.ApplicationID = new(objectids.ApplicationIDFromTestNumber(uint64(int64(agent))))
	return dimension
}

func scopedRouter(t *testing.T) http.Handler {
	t.Helper()
	repo, _ := twoCaseRun()
	project := aiLibraryDimension()
	project.Tier = TierProject
	platform := aiLibraryDimension()
	platform.ID = oid(7)
	platform.Name = "Platform tone"
	platform.Tier = TierPlatform
	library := scopedLibrary{rows: []Dimension{project, platform, agentOnlyDimension(oid(12), 168), agentOnlyDimension(oid(13), 94)}}
	return runRouter(t, repo, library, &recordingEnqueuer{})
}

// #3422: the Runs form of agent 168 offers its "This agent only" dimension,
// so a run of agent 168 that names it must start and freeze it.
func TestRunStartAcceptsTheRunAgentsOwnAgentOnlyDimension(t *testing.T) {
	t.Parallel()

	response := call(t, scopedRouter(t), http.MethodPost, "/eval_runs/prompt_lib/00000000-0000-0000-0000-000000000001",
		`{"dataset_id":"00000000-0000-0000-0000-000000000005","application_id":"00000000-0000-0000-0000-000000000168","application_version_id":"00000000-0000-0000-0000-000000000009","dimension_ids":["00000000-0000-0000-0000-000000000012","00000000-0000-0000-0000-000000000003","00000000-0000-0000-0000-000000000007"]}`)
	if response.Code != http.StatusCreated {
		t.Fatalf("start: %d %s", response.Code, response.Body.String())
	}
	var created Run
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, id := range []string{oid(12), oid(3), oid(7)} {
		if _, ok := created.Snapshot.Dimensions[id]; !ok {
			t.Errorf("the snapshot does not hold dimension %s: %+v", id, created.Snapshot.Dimensions)
		}
	}
	if len(created.Snapshot.Bindings) != 3 || created.Snapshot.Bindings[0].DimensionID != oid(12) {
		t.Errorf("bindings = %+v, want 12, 3, 7 in request order", created.Snapshot.Bindings)
	}
}

// Another agent's agent-only dimension stays out of the run, and so does any
// agent-only dimension when the run names no agent.
func TestRunStartStillRefusesAgentOnlyDimensionsOfOtherAgents(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct{ body, message string }{
		"another agent": {
			body:    `{"dataset_id":"00000000-0000-0000-0000-000000000005","application_id":"00000000-0000-0000-0000-000000000168","application_version_id":"00000000-0000-0000-0000-000000000009","dimension_ids":["00000000-0000-0000-0000-000000000013"]}`,
			message: "dimension " + oid(13) + " is not in this project's library or this agent's own dimensions",
		},
		// A run with no agent has no agent dimensions, so the message does not
		// point at them.
		"no agent": {
			body:    `{"dataset_id":"00000000-0000-0000-0000-000000000005","application_version_id":"00000000-0000-0000-0000-000000000009","dimension_ids":["00000000-0000-0000-0000-000000000012"]}`,
			message: "dimension " + oid(12) + " is not in this project's library",
		},
	} {
		response := call(t, scopedRouter(t), http.MethodPost, "/eval_runs/prompt_lib/00000000-0000-0000-0000-000000000001", tc.body)
		if response.Code != http.StatusBadRequest {
			t.Errorf("%s: code = %d, want 400: %s", name, response.Code, response.Body.String())
			continue
		}
		var refusal struct {
			Message string `json:"error"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &refusal); err != nil || refusal.Message != tc.message {
			t.Errorf("%s: message = %q, want %q (body %s)", name, refusal.Message, tc.message, response.Body.String())
		}
	}
}

// Project and platform dimensions start a run with or without an agent.
func TestRunStartKeepsProjectAndPlatformDimensionsForEveryRun(t *testing.T) {
	t.Parallel()

	for name, body := range map[string]string{
		"with agent": `{"dataset_id":"00000000-0000-0000-0000-000000000005","application_id":"00000000-0000-0000-0000-000000000168","application_version_id":"00000000-0000-0000-0000-000000000009","dimension_ids":["00000000-0000-0000-0000-000000000003","00000000-0000-0000-0000-000000000007"]}`,
		"no agent":   `{"dataset_id":"00000000-0000-0000-0000-000000000005","application_version_id":"00000000-0000-0000-0000-000000000009","dimension_ids":["00000000-0000-0000-0000-000000000003","00000000-0000-0000-0000-000000000007"]}`,
	} {
		response := call(t, scopedRouter(t), http.MethodPost, "/eval_runs/prompt_lib/00000000-0000-0000-0000-000000000001", body)
		if response.Code != http.StatusCreated {
			t.Errorf("%s: code = %d, want 201: %s", name, response.Code, response.Body.String())
		}
	}
}
