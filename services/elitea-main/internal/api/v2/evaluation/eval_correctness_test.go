package evaluation

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/predict"
)

// Agent Evaluation correctness (issues 4143, 4146, 4160, 4165). Each test here
// fails on the code before the fix.

// ISSUE 4146. The headline of a run started under the weighted rule is the
// weighted mean per case, then the mean of the cases. Weights 4/1/2 with scores
// 100/100/0 on every case read 71.43 and not the flat 66.67; a case with one
// scored dimension counts as one case, not as one score.
func TestWeightedHeadlineAppliesTheBindingsWeightsPerCase(t *testing.T) {
	t.Parallel()

	snapshot := RunSnapshot{
		HeadlineRule: HeadlineRuleWeighted,
		Bindings: []SnapshotBinding{
			{DimensionID: oid(1), Weight: 4}, {DimensionID: oid(2), Weight: 1}, {DimensionID: oid(3), Weight: 2},
		},
	}
	var cells []ScoredCell
	for _, caseID := range []string{oid(10), oid(11), oid(12)} {
		cells = append(cells,
			ScoredCell{CaseID: caseID, DimensionID: oid(1), Score: 100},
			ScoredCell{CaseID: caseID, DimensionID: oid(2), Score: 100},
			ScoredCell{CaseID: caseID, DimensionID: oid(3), Score: 0})
	}
	if got := ComputeHeadline(snapshot, cells); got == nil || *got != 71.43 {
		t.Fatalf("weighted headline = %v, want 71.43", got)
	}
	// The same cells under the older rule keep the flat mean they were stored with.
	snapshot.HeadlineRule = ""
	if got := ComputeHeadline(snapshot, cells); got == nil || *got != 66.67 {
		t.Fatalf("a run with no rule must keep the flat mean 66.67, got %v", got)
	}

	// Per case first: case 1 has two scores (100 and 10, equal weights), case 2
	// one (100). The flat mean of the three scores is 70; the per-case mean is
	// (55 + 100) / 2 = 77.5.
	equal := RunSnapshot{
		HeadlineRule: HeadlineRuleWeighted,
		Bindings:     []SnapshotBinding{{DimensionID: oid(1), Weight: 1}, {DimensionID: oid(2), Weight: 1}},
	}
	mixed := []ScoredCell{
		{CaseID: oid(1), DimensionID: oid(1), Score: 100}, {CaseID: oid(1), DimensionID: oid(2), Score: 10},
		{CaseID: oid(2), DimensionID: oid(1), Score: 100},
	}
	if got := ComputeHeadline(equal, mixed); got == nil || *got != 77.5 {
		t.Fatalf("per-case headline = %v, want 77.5", got)
	}
	if got := ComputeHeadline(equal, nil); got != nil {
		t.Fatalf("nothing scored must stay no headline, got %v", *got)
	}
}

// A run is marked with the rule that applied: a run started now carries it, and
// the orchestrator uses it when the run finishes.
func TestRunStartMarksTheWeightedHeadlineRule(t *testing.T) {
	t.Parallel()

	repo, _ := twoCaseRun()
	router := runRouter(t, repo, dimensionLibrary{rows: []Dimension{aiLibraryDimension()}}, &recordingEnqueuer{})
	response := call(t, router, http.MethodPost, "/eval_runs/prompt_lib/00000000-0000-0000-0000-000000000001",
		`{"dataset_id":"00000000-0000-0000-0000-000000000005","application_version_id":"00000000-0000-0000-0000-000000000009","dimension_ids":["00000000-0000-0000-0000-000000000003"]}`)
	if response.Code != http.StatusCreated {
		t.Fatalf("start: %d %s", response.Code, response.Body.String())
	}
	var created Run
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Snapshot.HeadlineRule != HeadlineRuleWeighted {
		t.Fatalf("headline_rule = %q, want %q", created.Snapshot.HeadlineRule, HeadlineRuleWeighted)
	}
}

func TestOrchestratorFinishesAWeightedRunWithTheWeightedHeadline(t *testing.T) {
	t.Parallel()

	repo, run := twoCaseRun()
	run.Snapshot.HeadlineRule = HeadlineRuleWeighted
	run.Snapshot.Dimensions[oid(4)] = SnapshotDimension{Name: "Tone", ScaleType: ScaleOrdinal, ScaleMin: 1, ScaleMax: 5, Polarity: PolarityHigherBetter}
	run.Snapshot.Bindings = []SnapshotBinding{
		{DimensionID: oid(3), Engine: EngineAI, Weight: 3}, {DimensionID: oid(4), Engine: EngineAI, Weight: 1},
	}
	repo.seedRun(run)
	// Per case: dimension 3 scores 5 (100), dimension 4 scores 1 (0).
	judge := &scriptedJudge{answers: []JudgeVerdict{{Score: 5}, {Score: 1}, {Score: 5}, {Score: 1}}}
	NewOrchestrator(repo, judge, &stubCompleter{answer: "an answer"}, quietLogger()).
		Execute(context.Background(), RunRef{ProjectID: "1", RunID: oid(1)})

	got := repo.run(oid(1))
	if got.HeadlineScore == nil || *got.HeadlineScore != 75 {
		t.Fatalf("headline = %v, want the weighted 75 (flat mean would be 50)", got.HeadlineScore)
	}
}

// uncheckedRepo is the fake repository that also records the limit a run
// could not check (LimitUncheckedMarker).
type uncheckedRepo struct {
	*markingRepo
	mu        sync.Mutex
	unchecked []string
}

func (u *uncheckedRepo) MarkLimitUnchecked(_ context.Context, _, _, limit string) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.unchecked = append(u.unchecked, limit)
	return nil
}

// ISSUE 4143. A run whose calls are not priced reads cost 0, and 0 is under
// every limit. It must read "could not be checked", once, and still never stop
// the run on a cost it does not know.
func TestUnpricedCostIsUncheckedNotZero(t *testing.T) {
	t.Parallel()

	cost := 0.0008
	marking, _ := limitedRun(RunLimits{CostLimitPerRun: &cost, CostLimitPerCase: &cost, OnRunLimit: RunLimitActionStop})
	repo := &uncheckedRepo{markingRepo: marking}
	usage := usageFunc(func(string) (Usage, error) { return Usage{Tokens: 90, CostUnknown: true}, nil })
	execute(repo, usage, &scriptedJudge{})

	run := repo.run(oid(1))
	if run.Status != RunStatusFinished {
		t.Fatalf("status = %q (%s): a cost that is unknown must not stop the run", run.Status, run.Error)
	}
	if len(repo.unchecked) != 1 || repo.unchecked[0] != LimitReachedCost {
		t.Errorf("unchecked = %v, want [cost] recorded once", repo.unchecked)
	}
	if len(repo.marked) != 0 {
		t.Errorf("marked = %v: an unknown cost is not a limit reached", repo.marked)
	}
}

// A cost the priced calls already put over the limit is over it for certain,
// whatever the unpriced ones add.
func TestUnpricedCostThatIsAlreadyOverTheLimitStillBreaches(t *testing.T) {
	t.Parallel()

	cost := 1.0
	if which, _ := runLimitReached(RunLimits{CostLimitPerRun: &cost}, Usage{CostUSD: 1.5, CostUnknown: true}); which != LimitReachedCost {
		t.Errorf("reached = %q, want cost", which)
	}
	if !costUnchecked(&cost, Usage{CostUSD: 0.5, CostUnknown: true}) {
		t.Error("a lower bound under the limit must read unchecked")
	}
	if costUnchecked(&cost, Usage{CostUSD: 0.5}) {
		t.Error("a fully priced cost under the limit is checked")
	}
	if costUnchecked(nil, Usage{CostUnknown: true}) {
		t.Error("no cost limit, nothing to check")
	}
}

// ISSUE 4160. The gateway refuses every call with 402 when the project's
// budget is used up. The run stops at the first case, with the budget as the
// reason, and the case says so instead of "gateway responded with status 402".
func TestBudgetRefusalStopsTheRunWithTheBudgetAsTheReason(t *testing.T) {
	t.Parallel()

	repo, _ := twoCaseRun()
	completer := &stubCompleter{err: &predict.GatewayStatusError{Status: http.StatusPaymentRequired}}
	NewOrchestrator(repo, &scriptedJudge{}, completer, quietLogger()).
		Execute(context.Background(), RunRef{ProjectID: "1", RunID: oid(1)})

	run := repo.run(oid(1))
	if run.Status != RunStatusErrored {
		t.Fatalf("status = %q, want errored: the run cannot go on", run.Status)
	}
	if !strings.Contains(run.Error, "budget") || !strings.Contains(run.Error, "stopped after 1 of 2 cases") {
		t.Errorf("error = %q, want the budget and the progress", run.Error)
	}
	results := repo.storedResults()
	if len(results) != 1 {
		t.Fatalf("stored %d results, want only the first case's", len(results))
	}
	if len(completer.requests) != 1 {
		t.Fatalf("%d model calls: nothing is sent after the refusal", len(completer.requests))
	}
	reason, _ := results[0].Verdict["error"].(string)
	if !strings.Contains(reason, "budget") || strings.Contains(reason, "402") || results[0].Verdict["limit"] != CaseRefusedByBudget {
		t.Errorf("verdict = %v, want the budget named and no status code", results[0].Verdict)
	}
}

// budgetRepo is a run repository that also answers the project's budget.
type budgetRepo struct {
	*fakeRunRepo
	exhausted bool
	created   int
}

func (b *budgetRepo) ProjectBudgetExhausted(context.Context, string) (bool, error) {
	return b.exhausted, nil
}

func (b *budgetRepo) CreateRun(ctx context.Context, project string, run Run) (Run, error) {
	b.created++
	return b.fakeRunRepo.CreateRun(ctx, project, run)
}

// A run is refused at start, with 402 and the budget as the reason, when the
// project's enforced budget is used up. Nothing is stored or queued.
func TestRunStartIsRefusedWhenTheProjectBudgetIsUsedUp(t *testing.T) {
	t.Parallel()

	fake, _ := twoCaseRun()
	repo := &budgetRepo{fakeRunRepo: fake, exhausted: true}
	queue := &recordingEnqueuer{}
	router := runRouter(t, repo, dimensionLibrary{rows: []Dimension{aiLibraryDimension()}}, queue)

	response := call(t, router, http.MethodPost, "/eval_runs/prompt_lib/00000000-0000-0000-0000-000000000001",
		`{"dataset_id":"00000000-0000-0000-0000-000000000005","application_version_id":"00000000-0000-0000-0000-000000000009","dimension_ids":["00000000-0000-0000-0000-000000000003"]}`)
	if response.Code != http.StatusPaymentRequired {
		t.Fatalf("start: %d %s, want 402", response.Code, response.Body.String())
	}
	if body := response.Body.String(); !strings.Contains(body, "budget is used up") || !strings.Contains(body, "not started") {
		t.Errorf("body = %s, want the budget named", body)
	}
	if repo.created != 0 || len(queue.enqueued) != 0 {
		t.Errorf("created %d, enqueued %d: a refused run is neither stored nor queued", repo.created, len(queue.enqueued))
	}

	// With budget left, the same request starts.
	repo.exhausted = false
	if response := call(t, router, http.MethodPost, "/eval_runs/prompt_lib/00000000-0000-0000-0000-000000000001",
		`{"dataset_id":"00000000-0000-0000-0000-000000000005","application_version_id":"00000000-0000-0000-0000-000000000009","dimension_ids":["00000000-0000-0000-0000-000000000003"]}`); response.Code != http.StatusCreated {
		t.Fatalf("start with budget left: %d %s", response.Code, response.Body.String())
	}
}

// ISSUE 4165. A case that ends at its time or step limit did not fail and did
// not cancel the run: the wording says it ended at the limit and the run went
// on, and the typed cause is still a deadline / step limit.
func TestCaseEndedAtItsLimitIsNotWordedAsAFailureOrACancellation(t *testing.T) {
	t.Parallel()

	steps := 2
	repo, ref := runtimeRun(&RunLimits{OnRunLimit: RunLimitActionStop, ExecutionMode: ExecutionModeRuntimePlane, StepLimitPerCase: &steps})
	runner := &fakeAgentRunner{results: map[string]AgentRunResult{
		oid(11): {Outcome: AgentOutcomeTimedOut},
		oid(12): {Outcome: AgentOutcomeStepLimit},
	}}
	executeRun(repo, &scriptedJudge{}, &stubCompleter{}, runner, ref)

	if run := repo.run(oid(1)); run.Status != RunStatusFinished {
		t.Fatalf("status = %q, want finished", run.Status)
	}
	want := map[string]string{oid(11): CaseEndedAtTime, oid(12): CaseEndedAtSteps}
	for _, result := range repo.storedResults() {
		message, _ := result.Verdict["error"].(string)
		for _, bad := range []string{"cancelled", "turn failed"} {
			if strings.Contains(message, bad) || strings.Contains(result.Evidence["error"].(string), bad) {
				t.Errorf("case %s reads %q: it contains %q", result.DatasetCaseID, message, bad)
			}
		}
		if !strings.Contains(message, "ended at its") || result.Verdict["limit"] != want[result.DatasetCaseID] {
			t.Errorf("case %s verdict = %v, want it to say it ended at its %s limit", result.DatasetCaseID, result.Verdict, want[result.DatasetCaseID])
		}
	}
	if !isTimeoutError(endedAtTime(time.Second)) {
		t.Error("a case that ended at its time limit must still read as a timeout")
	}
}

// A 402 is not always "the project budget is used up": the member's own cap
// says so, and one call refused on its estimate does not stop the run.
func TestBudgetRefusalsAreToldApart(t *testing.T) {
	t.Parallel()

	member := failedCaseVerdict(&predict.GatewayStatusError{Status: 402, Code: "member_budget_exceeded"})
	if member["limit"] != CaseRefusedByBudget || !strings.Contains(member["error"].(string), "Your budget") && !strings.Contains(member["error"].(string), "your budget") {
		t.Errorf("member verdict = %v", member)
	}
	estimate := failedCaseVerdict(&predict.GatewayStatusError{Status: 402, Code: "insufficient_quota", EstimateOnly: true})
	if estimate["limit"] != CaseRefusedByEstimate {
		t.Errorf("estimate verdict = %v, want a case-only refusal", estimate)
	}

	repo, _ := twoCaseRun()
	completer := &stubCompleter{err: &predict.GatewayStatusError{Status: 402, Code: "insufficient_quota", EstimateOnly: true}}
	NewOrchestrator(repo, &scriptedJudge{}, completer, quietLogger()).
		Execute(context.Background(), RunRef{ProjectID: "1", RunID: oid(1)})
	if run := repo.run(oid(1)); run.Status != RunStatusFinished || len(completer.requests) != 2 {
		t.Errorf("status %q after %d calls: a call refused on its estimate must not stop the run", run.Status, len(completer.requests))
	}
}
