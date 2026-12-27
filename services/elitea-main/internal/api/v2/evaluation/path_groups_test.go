package evaluation

import (
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// Issue 4135: the expected path is scored by three dimensions, one per group of
// rules, and each result says what the case expected and what the run did.

func groupedPathRun() (*recordingRepo, RunRef) {
	repo, run := twoCaseRun()
	one := 1.0
	app, by := 4, objectids.UserIDFromTestNumber(7)
	run.ApplicationID, run.CreatedBy, run.ExecutionMode = new(objectids.ApplicationIDFromTestNumber(uint64(int64(app)))), &by, ExecutionModeRuntimePlane
	run.Snapshot.Dimensions = map[string]SnapshotDimension{}
	run.Snapshot.Bindings = nil
	for index, group := range PathGroups {
		id := oid(uint64(20 + index))
		run.Snapshot.Dimensions[id] = SnapshotDimension{
			Name: group, ScaleType: ScaleBinary, ScaleMin: 0, ScaleMax: 1, Polarity: PolarityHigherBetter, PathRule: group,
		}
		run.Snapshot.Bindings = append(run.Snapshot.Bindings, SnapshotBinding{
			DimensionID: id, Engine: EnginePathGroup, Weight: 1, Target: &one, TargetOperator: ">=", OrderIndex: index,
		})
	}
	// Case 11 states a rule of every group. Case 12 states only a budget.
	run.Snapshot.Cases[0].ExpectedPath = &ExpectedPath{
		RequiredCalls: []ExpectedCall{{Tool: "getUser"}}, ForbiddenTools: []string{"getPost"}, MaxToolCalls: wholePtr(5),
	}
	run.Snapshot.Cases[1].ExpectedPath = &ExpectedPath{MaxToolCalls: wholePtr(1)}
	repo.seedRun(run)
	return &recordingRepo{fakeRunRepo: repo}, RunRef{ProjectID: "1", RunID: oid(1)}
}

func resultsByCaseAndGroup(repo *recordingRepo) map[string]RunResult {
	out := map[string]RunResult{}
	for _, result := range repo.storedResults() {
		for index, group := range PathGroups {
			if result.DimensionID == oid(uint64(20+index)) {
				out[result.DatasetCaseID+"/"+group] = result
			}
		}
	}
	return out
}

func TestEachPathDimensionScoresOnlyItsOwnRules(t *testing.T) {
	t.Parallel()

	repo, ref := groupedPathRun()
	// getUser is called, the forbidden getPost is called too, three calls in all.
	steps := []AgentStep{toolStep(1, "getUser", ""), toolStep(2, "getPost", ""), toolStep(3, "getUser", "")}
	runner := &fakeAgentRunner{results: map[string]AgentRunResult{
		oid(11): {Outcome: AgentOutcomeCompleted, Output: "a", Steps: steps},
		oid(12): {Outcome: AgentOutcomeCompleted, Output: "b", Steps: steps},
	}}

	executeRun(repo, &scriptedJudge{}, &stubCompleter{}, runner, ref)
	got := resultsByCaseAndGroup(repo)

	// Case 11 broke the forbidden rule only: the other two groups still score 1.
	match, forbidden, budget := got[oid(11)+"/"+PathGroupToolMatch], got[oid(11)+"/"+PathGroupForbiddenTools], got[oid(11)+"/"+PathGroupStepBudget]
	if match.NativeScore == nil || *match.NativeScore != 1 {
		t.Errorf("the required call was made, so tool_match scores 1: %+v", match)
	}
	if forbidden.NativeScore == nil || *forbidden.NativeScore != 0 || forbidden.Verdict["reason"] != "forbidden tool called: getPost (1 time(s))" {
		t.Errorf("the forbidden tool was called, so forbidden_tools scores 0 and names it: %+v", forbidden)
	}
	if budget.NativeScore == nil || *budget.NativeScore != 1 {
		t.Errorf("3 calls are within 5, so step_budget scores 1: %+v", budget)
	}
	// A dimension never names the rule of another one.
	if reason, _ := match.Verdict["reason"].(string); strings.Contains(reason, "getPost") {
		t.Errorf("tool_match named a forbidden-tool rule: %q", reason)
	}

	// Case 12 has only a budget: it breaks it, and the other two groups are
	// not applicable to it: not scored 1, not scored 0 and not a gap.
	over := got[oid(12)+"/"+PathGroupStepBudget]
	if over.NativeScore == nil || *over.NativeScore != 0 || over.Verdict["reason"] != "tool calls 3 / budget 1" {
		t.Errorf("3 calls break a budget of 1: %+v", over)
	}
	for _, group := range []string{PathGroupToolMatch, PathGroupForbiddenTools} {
		skipped := got[oid(12)+"/"+group]
		reason, _ := skipped.Verdict["reason"].(string)
		if skipped.Status != ResultStatusNotApplicable || skipped.NativeScore != nil || !strings.HasPrefix(reason, "Not applicable: this case has no ") {
			t.Errorf("%s has no rule on case 12 and is not applicable: %+v", group, skipped)
		}
	}
}

func TestPathResultCarriesExpectedAndActualLines(t *testing.T) {
	t.Parallel()

	rules := &ExpectedPath{
		RequiredCalls:  []ExpectedCall{{Tool: "getUser"}, {Tool: "getPost", Arguments: map[string]any{"id": 1}}},
		ForbiddenTools: []string{"delete"}, MaxToolCalls: wholePtr(2),
	}
	check := CheckPath(rules, []AgentStep{toolStep(1, "getUser", ""), toolStep(2, "delete", ""), toolStep(3, "getUser", "")})

	want := map[string]PathLine{
		PathRuleRequiredCall:      {Expected: "required: getUser", Actual: "called 2 time(s)", Held: true, Judged: true},
		PathRuleForbiddenTool:     {Expected: "forbidden: delete", Actual: "called 1 time(s)", Held: false, Judged: true},
		PathRuleMaxToolCalls:      {Expected: "at most 2 tool call(s)", Actual: "3 tool call(s)", Held: false, Judged: true},
		PathRuleRequiredArguments: {},
	}
	byRule := map[string][]PathLine{}
	for _, line := range check.Lines {
		byRule[line.Rule] = append(byRule[line.Rule], line)
	}
	for _, rule := range []string{PathRuleRequiredCall, PathRuleForbiddenTool, PathRuleMaxToolCalls} {
		found := false
		for _, line := range byRule[rule] {
			if line.Expected == want[rule].Expected {
				found = true
				if line.Actual != want[rule].Actual || line.Held != want[rule].Held || !line.Judged {
					t.Errorf("%s line = %+v, want %+v", rule, line, want[rule])
				}
			}
		}
		if !found {
			t.Errorf("no line for %s: %+v", rule, check.Lines)
		}
	}
	missing := byRule[PathRuleRequiredCall]
	if len(missing) != 2 || missing[1].Expected != "required: getPost with id" || missing[1].Actual != "not called" || missing[1].Held {
		t.Errorf("a required call that was not made says so, naming the argument and not its value: %+v", missing)
	}

	evidence := check.Evidence()
	lines, ok := evidence["lines"].([]map[string]any)
	if !ok || len(lines) != len(check.Lines) {
		t.Fatalf("the evidence carries the lines: %+v", evidence["lines"])
	}
}

func TestPathLinesNeverCarryAnArgumentValue(t *testing.T) {
	t.Parallel()

	rules := &ExpectedPath{RequiredCalls: []ExpectedCall{{Tool: "lookup", Arguments: map[string]any{"token": "s3cret-value"}}}}
	check := CheckPath(rules, []AgentStep{toolStep(1, "lookup", `{"token":"other"}`)})
	for _, line := range check.Lines {
		if strings.Contains(line.Expected+line.Actual, "s3cret-value") || strings.Contains(line.Expected+line.Actual, "other") {
			t.Errorf("a line carries an argument value: %+v", line)
		}
	}
}
