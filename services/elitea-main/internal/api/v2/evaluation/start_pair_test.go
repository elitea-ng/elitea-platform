package evaluation

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// pairedRepo answers the agent-version check from a fixed table: version 9
// belongs to agent 7, and only agent 7 is in the project.
type pairedRepo struct{ *fakeRunRepo }

func (pairedRepo) AgentVersionOwner(_ context.Context, _ string, applicationID objectids.ApplicationID, versionID objectids.ApplicationVersionID) (VersionOwner, error) {
	return VersionOwner{AgentInProject: applicationID == objectids.ApplicationIDFromTestNumber(7), VersionOfAgent: applicationID == objectids.ApplicationIDFromTestNumber(7) && versionID == objectids.ApplicationVersionIDFromTestNumber(9)}, nil
}

// #3455: a run is refused with a 400 and a named fault when its version is not
// the agent's, or the agent is not in the project; a matching pair starts.
func TestRunStartChecksTheVersionBelongsToTheAgent(t *testing.T) {
	t.Parallel()
	repo, _ := twoCaseRun()
	queue := &recordingEnqueuer{}
	router := runRouter(t, pairedRepo{repo}, dimensionLibrary{rows: []Dimension{aiLibraryDimension()}}, queue)

	post := func(agent, version string) (int, map[string]any) {
		response := call(t, router, http.MethodPost, "/eval_runs/prompt_lib/00000000-0000-0000-0000-000000000001",
			`{"dataset_id":"00000000-0000-0000-0000-000000000005","application_id":"`+agent+`","application_version_id":"`+version+`","dimension_ids":["00000000-0000-0000-0000-000000000003"]}`)
		var body map[string]any
		_ = json.Unmarshal(response.Body.Bytes(), &body)
		return response.Code, body
	}

	if code, body := post("00000000-0000-0000-0000-000000000007", "00000000-0000-0000-0000-000000000009"); code != http.StatusCreated {
		t.Fatalf("a matching pair: %d %v", code, body)
	}
	if len(queue.enqueued) != 1 {
		t.Fatalf("the matching pair enqueued %d runs, want 1", len(queue.enqueued))
	}
	// Agent 7 with a version that is not its own.
	if code, body := post("00000000-0000-0000-0000-000000000007", "00000000-0000-0000-0000-000000000010"); code != http.StatusBadRequest || body["code"] != string(faults.EvaluationVersionNotOfAgent) {
		t.Fatalf("a foreign version: %d %v, want 400 %s", code, body, faults.EvaluationVersionNotOfAgent)
	}
	// An agent that is not in the project.
	if code, body := post("00000000-0000-0000-0000-000000000008", "00000000-0000-0000-0000-000000000009"); code != http.StatusBadRequest || body["code"] != string(faults.EvaluationAgentNotInProject) {
		t.Fatalf("an unknown agent: %d %v, want 400 %s", code, body, faults.EvaluationAgentNotInProject)
	}
	if len(queue.enqueued) != 1 {
		t.Fatalf("a refused start enqueued a run: %d", len(queue.enqueued))
	}
}
