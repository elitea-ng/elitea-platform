package control

import (
	"context"
	"encoding/json"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/evaluation"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/evaluation/runtimeplane"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/runevidence"
)

// recordedRunSteps is libs/proto/contracts/run-step-agents-v1.json: the report
// the Worker sends for a run with two levels of sub-agents. The Worker's
// a_nested_run_reports_the_recorded_run_step_frame proves that it sends it.
func recordedRunSteps(t *testing.T) *runtimev1.ReportRunStepsRequestV1 {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("no caller information")
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(file), "../../../../../../libs/proto/contracts/run-step-agents-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	var contract struct {
		Report json.RawMessage `json:"report"`
	}
	if err := json.Unmarshal(raw, &contract); err != nil {
		t.Fatal(err)
	}
	report := &runtimev1.ReportRunStepsRequestV1{}
	if err := protojson.Unmarshal(contract.Report, report); err != nil {
		t.Fatal(err)
	}
	return report
}

// storedRunSteps keeps the records in memory in arrival order, as the
// repository does, and answers the evaluation runner's read of them.
type storedRunSteps struct {
	runevidence.Store
	records []runevidence.Record
}

func (s *storedRunSteps) RunContext(_ context.Context, executionID string, _ uint64) (runevidence.RunContext, error) {
	return runevidence.RunContext{RunID: executionID, ProjectID: objectids.ProjectIDFromTestNumber(1)}, nil
}

func (s *storedRunSteps) StoredStepIDs(context.Context, string, []string) (map[string]bool, error) {
	return map[string]bool{}, nil
}

func (s *storedRunSteps) JournalContent(context.Context, runevidence.RunContext, []runevidence.PendingContent) error {
	return nil
}

func (s *storedRunSteps) Append(_ context.Context, _ runevidence.RunContext, records []runevidence.Record) (int, error) {
	for _, record := range records {
		record.Seq = int64(len(s.records) + 1)
		s.records = append(s.records, record)
	}
	return len(records), nil
}

func (s *storedRunSteps) Steps(context.Context, objectids.ProjectID, string) ([]runevidence.Record, error) {
	return s.records, nil
}

func (s *storedRunSteps) RecordContentRead(context.Context, objectids.UserID, objectids.ProjectID, string, string, runevidence.Side, string) error {
	return nil
}

// completedTurn is a chat turn that already answered.
type completedTurn struct{ runtimeplane.Store }

func (completedTurn) PrepareConversation(context.Context, objectids.ProjectID, objectids.UserID, objectids.ApplicationID, objectids.ApplicationVersionID, string) (string, objectids.ParticipantID, error) {
	return "conversation-1", objectids.ParticipantIDFromTestNumber(5), nil
}

func (completedTurn) ReadTurn(context.Context, objectids.ProjectID, string) (runtimeplane.Turn, error) {
	return runtimeplane.Turn{Settled: true, Text: "Olivia Lovelace"}, nil
}

func (completedTurn) StepsSettled(context.Context, objectids.ProjectID, string) (bool, error) {
	return true, nil
}

func (completedTurn) StartCurrentApplication(
	context.Context, agentexecutionapp.CurrentApplicationStartRequest,
) (agentexecutionapp.CurrentApplicationStartOutcome, error) {
	return agentexecutionapp.CurrentApplicationStartOutcome{ExecutionID: "execution-1", ResponseMessageID: "response-1"}, nil
}

// oneCaseRun is a claimed run of one case; it keeps the stored results.
type oneCaseRun struct {
	evaluation.RunRepository
	results []evaluation.RunResult
}

func (r *oneCaseRun) run() evaluation.Run {
	author := objectids.UserIDFromTestNumber(7)
	return evaluation.Run{
		ID: "8", DatasetID: "5", ApplicationID: new(objectids.ApplicationIDFromTestNumber(4)), ApplicationVersionID: new(objectids.ApplicationVersionIDFromTestNumber(9)), CreatedBy: &author,
		Status: evaluation.RunStatusRunning, ExecutionMode: evaluation.ExecutionModeRuntimePlane,
		Progress: evaluation.RunProgress{Total: 1},
		Snapshot: evaluation.RunSnapshot{
			Cases: []evaluation.SnapshotCase{{ID: "21"}},
			Dimensions: map[string]evaluation.SnapshotDimension{"3": {
				Name: "Helpfulness", ScaleType: evaluation.ScaleOrdinal, ScaleMin: 1, ScaleMax: 5, Polarity: evaluation.PolarityHigherBetter,
			}},
			Bindings: []evaluation.SnapshotBinding{{DimensionID: "3", Engine: evaluation.EngineAI, Weight: 1}},
		},
	}
}

func (r *oneCaseRun) ClaimRun(context.Context, string, string) (evaluation.Run, error) {
	return r.run(), nil
}

func (r *oneCaseRun) GetRun(context.Context, string, string) (evaluation.Run, error) {
	return r.run(), nil
}

func (r *oneCaseRun) ListResults(context.Context, string, string, evaluation.ResultPage) ([]evaluation.RunResult, int, error) {
	return r.results, len(r.results), nil
}

func (r *oneCaseRun) Heartbeat(context.Context, string, string, int) error { return nil }

func (r *oneCaseRun) FinishRun(context.Context, string, string, string, *float64, string) error {
	return nil
}

func (r *oneCaseRun) AgentVersion(context.Context, string, objectids.ApplicationVersionID) (evaluation.AgentVersion, error) {
	return evaluation.AgentVersion{ID: objectids.ApplicationVersionIDFromTestNumber(9)}, nil
}

func (r *oneCaseRun) DatasetCases(context.Context, string, string) ([]evaluation.DatasetCase, error) {
	return []evaluation.DatasetCase{{ID: "21", DatasetID: "5", Input: "Resolve Olivia"}}, nil
}

func (r *oneCaseRun) SaveResult(_ context.Context, _ string, result evaluation.RunResult) error {
	r.results = append(r.results, result)
	return nil
}

type fixedJudge struct{}

func (fixedJudge) Score(context.Context, evaluation.JudgeRequest) (evaluation.JudgeVerdict, error) {
	return evaluation.JudgeVerdict{Score: 5}, nil
}

// What the Worker reports is what the case result stores (issues 4154 and
// 4149): the frame goes through the ReportRunSteps handler, the evidence
// service, the evaluation runner and the orchestrator, none of them faked.
func TestTheWorkersRunStepsReachTheStoredCaseResult(t *testing.T) {
	calls := []string{}
	lease := validLease()
	store := &storedRunSteps{}
	service, err := runevidence.NewService(store, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	request := recordedRunSteps(t)
	request.Identity, request.Fence = identityForFence(lease.Fence), fenceProto(lease.Fence)
	for index, step := range request.GetSteps() {
		step.StepId = "0192f0c1-7b6e-7c3a-8f00-0000000000a" + string(rune('0'+index))
	}
	response, err := newSteeringTestServer(t, &calls, lease).WithRunSteps(service).ReportRunSteps(context.Background(), request)
	if err != nil || response.GetRejection() != nil || int(response.GetAccepted()) != len(request.GetSteps()) {
		t.Fatalf("err=%v response=%v", err, response)
	}

	repo := &oneCaseRun{}
	evaluation.NewOrchestrator(repo, fixedJudge{}, nil, nil).
		WithAgentRunner(runtimeplane.New(completedTurn{}, completedTurn{}, nil, store, nil, nil)).
		Execute(context.Background(), evaluation.RunRef{ProjectID: "00000000-0000-0000-0000-000000000001", RunID: "8"})
	if len(repo.results) != 1 {
		t.Fatalf("stored results: %+v", repo.results)
	}
	encoded, err := json.Marshal(repo.results[0].Evidence)
	if err != nil {
		t.Fatal(err)
	}
	type item struct {
		Kind   string `json:"kind"`
		Agent  string `json:"agent"`
		Depth  int    `json:"agent_depth"`
		Parent int    `json:"parent_seq"`
	}
	var evidence struct {
		FinalAnswerMs *int64 `json:"final_answer_ms"`
		Trajectory    struct {
			Items []item `json:"items"`
		} `json:"trajectory"`
	}
	if err := json.Unmarshal(encoded, &evidence); err != nil {
		t.Fatal(err)
	}
	want := []item{
		{Kind: "model_call"},
		{Kind: "model_call", Agent: "Full Name Resolver", Depth: 1, Parent: 6},
		{Kind: "model_call", Agent: "Name Resolver", Depth: 2, Parent: 4},
		{Kind: "delegation", Agent: "Full Name Resolver", Depth: 1, Parent: 6},
		{Kind: "model_call", Agent: "Full Name Resolver", Depth: 1, Parent: 6},
		{Kind: "delegation"},
		{Kind: "model_call"},
	}
	if len(evidence.Trajectory.Items) != len(want) {
		t.Fatalf("stored steps: %s", encoded)
	}
	for index, got := range evidence.Trajectory.Items {
		if got != want[index] {
			t.Errorf("step %d = %+v, want %+v", index+1, got, want[index])
		}
	}
	last := request.GetSteps()[len(request.GetSteps())-1]
	if took := last.GetEndedAtUnixMs() - last.GetStartedAtUnixMs(); took <= 0 || evidence.FinalAnswerMs == nil || *evidence.FinalAnswerMs != took {
		t.Errorf("final_answer_ms = %v, want the last model step's %d ms", evidence.FinalAnswerMs, took)
	}
}
