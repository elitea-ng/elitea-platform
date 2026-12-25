package evaluation

import (
	"context"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/predict"
)

func TestAttributionIDsNameTheRunTheCaseAndTheRole(t *testing.T) {
	t.Parallel()

	if got := AgentAttributionID(oid(12), oid(34)); got != "eval:"+oid(12)+":case:"+oid(34) {
		t.Errorf("agent id = %q, want the run and the case", got)
	}
	if got := JudgeAttributionID(oid(12), oid(34)); got != "eval:"+oid(12)+":judge:"+oid(34) {
		t.Errorf("judge id = %q, want the run and the case", got)
	}
	for _, id := range []string{AgentAttributionID(oid(12), oid(34)), JudgeAttributionID(oid(12), oid(34))} {
		if !strings.HasPrefix(id, RunAttributionPrefix(oid(12))) {
			t.Errorf("%q does not start with the run prefix", id)
		}
		if !predict.ValidAttributionID(id) {
			t.Errorf("%q is outside the edge's execution id charset; the completer would drop it", id)
		}
	}
	// Run 1's prefix must not also select run 12's calls.
	if strings.HasPrefix(AgentAttributionID(oid(12), oid(1)), RunAttributionPrefix(oid(1))) {
		t.Error("run 1's prefix matches run 12's ids")
	}
}

// Legacy issue 6677: every model call of a run carries the run's attribution,
// and the agent and the judge carry DIFFERENT roles. Before, neither sent an
// execution id, and the judge sent no user either.
func TestOrchestratorAttributesTheAgentTurnAndTheJudgeCall(t *testing.T) {
	t.Parallel()

	repo, _ := twoCaseRun()
	createdBy := objectids.UserIDFromTestNumber(42)
	repo.mu.Lock()
	repo.runs[oid(1)].CreatedBy = &createdBy
	repo.mu.Unlock()

	// ONE completer behind both the agent turn and the real AI judge, so the
	// requests are captured in the order the run makes them.
	completer := &stubCompleter{answer: `{"score": 4, "reason": "fine"}`}
	NewOrchestrator(repo, NewAIJudge(completer), completer, quietLogger()).
		Execute(context.Background(), RunRef{ProjectID: "1", RunID: oid(1)})

	if run := repo.run(oid(1)); run.Status != RunStatusFinished {
		t.Fatalf("status = %q (error %q), want finished", run.Status, run.Error)
	}

	want := []string{
		AgentAttributionID(oid(1), oid(11)), JudgeAttributionID(oid(1), oid(11)),
		AgentAttributionID(oid(1), oid(12)), JudgeAttributionID(oid(1), oid(12)),
	}
	if len(completer.requests) != len(want) {
		t.Fatalf("made %d model calls, want %d (one agent turn and one judge call per case)",
			len(completer.requests), len(want))
	}
	for index, request := range completer.requests {
		if request.AttributionID != want[index] {
			t.Errorf("call %d: attribution = %q, want %q", index, request.AttributionID, want[index])
		}
		if request.UserID != "00000000-0000-0000-0000-000000000042" {
			t.Errorf("call %d (%s): user = %q, want the run's author 42", index, want[index], request.UserID)
		}
		if request.ProjectID != "1" {
			t.Errorf("call %d: project = %q, want 1", index, request.ProjectID)
		}
	}
}
