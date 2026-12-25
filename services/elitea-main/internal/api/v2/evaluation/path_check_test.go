package evaluation

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func toolStep(seq int, name, input string) AgentStep {
	return AgentStep{Seq: seq, Kind: StepKindToolCall, Name: name, Input: input}
}

func wholePtr(n int) *int { return &n }

func lookupRule(arguments map[string]any) *ExpectedPath {
	return &ExpectedPath{RequiredCalls: []ExpectedCall{{Tool: "lookup", Arguments: arguments}}}
}

// 60 identical scans, then the two calls of the issue's comment (step 61 and 62).
func scansThen(first, second string) []AgentStep {
	steps := make([]AgentStep, 0, 62)
	for seq := 1; seq <= 60; seq++ {
		steps = append(steps, toolStep(seq, "scan", ""))
	}
	return append(steps, toolStep(61, "lookup", first), toolStep(62, "lookup", second))
}

// The stored step list keeps 60 steps; the rules are judged on all of them.
func TestPathRulesAreJudgedOnEveryStepNotOnTheKeptList(t *testing.T) {
	t.Parallel()

	rule := lookupRule(map[string]any{"id": "A"})

	passing := scansThen(`{"id":"A"}`, `{"id":"B"}`)
	if trajectory := BuildTrajectory(passing, true); len(trajectory["items"].([]map[string]any)) != maxTrajectoryItems || trajectory["truncated"] != true {
		t.Fatalf("the kept list must stay cut at %d steps (retention): %v", maxTrajectoryItems, trajectory["truncated"])
	}
	if check := CheckPath(rule, passing); !check.Passed() {
		t.Fatalf("lookup(A) on step 61 was not seen past the kept list: %+v", check)
	}

	// Same 60 scans, same tool counts, same answer: only step 61 and 62 differ.
	failing := scansThen(`{"id":"B"}`, `{"id":"B"}`)
	check := CheckPath(rule, failing)
	if check.Passed() || len(check.Broken) != 1 || check.Broken[0].Rule != PathRuleRequiredArguments {
		t.Fatalf("lookup(A) was never called, the rule must be broken and named: %+v", check)
	}
	if !strings.Contains(check.Reason(), "lookup") || strings.Contains(check.Reason(), "\"A\"") {
		t.Errorf("the reason names the tool and never an argument value: %q", check.Reason())
	}
}

func TestPathForbiddenToolAndBudgetCountEveryStep(t *testing.T) {
	t.Parallel()

	steps := scansThen("", "")
	steps = append(steps, toolStep(63, "danger", ""))

	check := CheckPath(&ExpectedPath{ForbiddenTools: []string{"danger"}, MaxToolCalls: wholePtr(60)}, steps)
	if len(check.Broken) != 2 {
		t.Fatalf("both rules broke past step 60: %+v", check)
	}
	if check.Broken[0].Rule != PathRuleForbiddenTool || check.Broken[1].Rule != PathRuleMaxToolCalls {
		t.Errorf("rules named %v", check.Broken)
	}
	if check.Broken[1].Detail != "tool calls 63 / budget 60" {
		t.Errorf("budget text = %q", check.Broken[1].Detail)
	}
	if ok := CheckPath(&ExpectedPath{MaxToolCalls: wholePtr(63)}, steps); !ok.Passed() {
		t.Errorf("a call count equal to the budget is within it: %+v", ok)
	}
}

func TestPathRequiredCallAndSkips(t *testing.T) {
	t.Parallel()

	steps := []AgentStep{{Seq: 1, Kind: StepKindModelCall, Name: "model"}, toolStep(2, "getUser", `{"id":1,"opts":{"a":true,"b":2}}`)}

	if check := CheckPath(&ExpectedPath{RequiredCalls: []ExpectedCall{{Tool: "getPost"}}}, steps); check.Passed() || check.Broken[0].Rule != PathRuleRequiredCall {
		t.Errorf("a required call that never happened must be named: %+v", check)
	}
	if check := CheckPath(lookupRule(nil), []AgentStep{toolStep(1, "lookup", "")}); !check.Passed() {
		t.Errorf("a required call with no arguments rule holds: %+v", check)
	}
	subsetRule := &ExpectedPath{RequiredCalls: []ExpectedCall{{Tool: "getUser", Arguments: map[string]any{"id": 1, "opts": map[string]any{"a": true}}}}}
	if check := CheckPath(subsetRule, steps); !check.Passed() {
		t.Errorf("arguments are compared as a subset: %+v", check)
	}
	wrong := &ExpectedPath{RequiredCalls: []ExpectedCall{{Tool: "getUser", Arguments: map[string]any{"id": 2}}}}
	if check := CheckPath(wrong, steps); check.Passed() {
		t.Errorf("a different value must not match: %+v", check)
	}

	// Arguments not kept: not judged, never a pass, unless another rule is broken for sure.
	unread := []AgentStep{toolStep(1, "lookup", "")}
	check := CheckPath(lookupRule(map[string]any{"id": "A"}), unread)
	if check.Skipped == "" || check.Passed() {
		t.Errorf("unreadable arguments must be skipped with a reason: %+v", check)
	}
	withForbidden := lookupRule(map[string]any{"id": "A"})
	withForbidden.ForbiddenTools = []string{"lookup"}
	withForbidden.RequiredCalls[0].Tool = "lookup2"
	if check := CheckPath(withForbidden, unread); check.Skipped != "" || len(check.Broken) != 2 {
		t.Errorf("a rule broken for certain wins over an unjudgeable one: %+v", check)
	}

	if check := CheckPath(nil, steps); check.Skipped != PathSkippedNoRules {
		t.Errorf("a case with no rules is skipped: %+v", check)
	}
	if check := CheckPath(&ExpectedPath{MaxToolCalls: wholePtr(1)}, nil); check.Skipped != PathSkippedNoStepsKept {
		t.Errorf("a run that recorded no steps is skipped, never a pass: %+v", check)
	}
}

func TestExpectedPathValidation(t *testing.T) {
	t.Parallel()

	good := ExpectedPath{RequiredCalls: []ExpectedCall{{Tool: "a"}}, ForbiddenTools: []string{"b"}, MaxToolCalls: wholePtr(3)}
	if err := good.Validate(); err != nil {
		t.Fatalf("a good body was refused: %v", err)
	}
	for name, bad := range map[string]ExpectedPath{
		"empty tool":        {RequiredCalls: []ExpectedCall{{Tool: ""}}},
		"negative budget":   {MaxToolCalls: wholePtr(-1)},
		"huge budget":       {MaxToolCalls: wholePtr(MaxToolCallsBudget + 1)},
		"required+forbid":   {RequiredCalls: []ExpectedCall{{Tool: "a"}}, ForbiddenTools: []string{"a"}},
		"long tool":         {ForbiddenTools: []string{strings.Repeat("x", MaxPathToolName+1)}},
		"too many required": {RequiredCalls: make([]ExpectedCall, MaxRequiredCalls+1)},
	} {
		if err := bad.Validate(); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestCaseBodyDistinguishesAbsentFromNullExpectedPath(t *testing.T) {
	t.Parallel()

	decode := func(body string) CaseWriteInput {
		var input CaseWriteInput
		if err := json.Unmarshal([]byte(body), &input); err != nil {
			t.Fatal(err)
		}
		input.Normalize()
		return input
	}
	if absent := decode(`{"input":"q"}`); absent.ExpectedPath.Set {
		t.Error("an absent expected_path must keep the stored rules")
	}
	if cleared := decode(`{"input":"q","expected_path":null}`); !cleared.ExpectedPath.Set || cleared.ExpectedPath.Value != nil {
		t.Error("a null expected_path must clear the stored rules")
	}
	if set := decode(`{"input":"q","expected_path":{"forbidden_tools":[" x ","x"]}}`); !set.ExpectedPath.Set || len(set.ExpectedPath.Value.ForbiddenTools) != 1 {
		t.Errorf("rules are trimmed and deduplicated: %+v", set.ExpectedPath)
	}
	if empty := decode(`{"input":"q","expected_path":{}}`); !empty.ExpectedPath.Set || empty.ExpectedPath.Value != nil {
		t.Error("rules with nothing in them clear the stored rules")
	}
	var unknown CaseWriteInput
	if err := json.Unmarshal([]byte(`{"input":"q","expected_path":{"nope":1}}`), &unknown); err == nil {
		t.Error("an unknown key inside expected_path must be refused")
	}
}

func TestPathResultScoresByCodeAndNamesTheBrokenRule(t *testing.T) {
	t.Parallel()

	target := 1.0
	binding := SnapshotBinding{DimensionID: oid(9), Engine: EnginePath, Weight: 1, Target: &target, TargetOperator: ">="}
	testCase := DatasetCase{ID: oid(5), Input: "q"}

	broken := pathResult(RunRef{RunID: oid(1)}, testCase, binding, "answer",
		CheckPath(&ExpectedPath{ForbiddenTools: []string{"getPost"}}, []AgentStep{toolStep(1, "getPost", "")}))
	if broken.Status != ResultStatusOK || *broken.NativeScore != 0 || *broken.NormalizedScore != 0 || *broken.TargetMet {
		t.Errorf("a broken rule scores 0 and misses the target: %+v", broken)
	}
	if broken.Verdict["reason"] != "forbidden tool called: getPost (1 time(s))" {
		t.Errorf("reason = %v", broken.Verdict["reason"])
	}

	held := pathResult(RunRef{RunID: oid(1)}, testCase, binding, "answer",
		CheckPath(&ExpectedPath{MaxToolCalls: wholePtr(3)}, []AgentStep{toolStep(1, "getPost", "")}))
	if *held.NativeScore != 1 || *held.NormalizedScore != 100 || !*held.TargetMet {
		t.Errorf("held rules score 1: %+v", held)
	}

	skipped := pathResult(RunRef{RunID: oid(1)}, testCase, binding, "answer", PathCheck{Skipped: PathSkippedNoSteps})
	if skipped.Status != ResultStatusSkipped || skipped.NativeScore != nil || !strings.HasPrefix(skipped.Verdict["reason"].(string), "Skipped: ") {
		t.Errorf("a path that cannot be judged is skipped with its reason: %+v", skipped)
	}
}

func pathRun(mode string) (*recordingRepo, RunRef) {
	repo, run := twoCaseRun()
	app, by := 4, objectids.UserIDFromTestNumber(7)
	run.ApplicationID, run.CreatedBy, run.ExecutionMode = new(objectids.ApplicationIDFromTestNumber(uint64(int64(app)))), &by, mode
	one := 1.0
	run.Snapshot.Dimensions = map[string]SnapshotDimension{
		oid(9): {Name: "Expected path", ScaleType: ScaleBinary, ScaleMin: 0, ScaleMax: 1, Polarity: PolarityHigherBetter},
	}
	run.Snapshot.Bindings = []SnapshotBinding{{DimensionID: oid(9), Engine: EnginePath, Weight: 1, Target: &one, TargetOperator: ">="}}
	// Case 11 carries rules as they were frozen at start; case 12 has none.
	run.Snapshot.Cases[0].ExpectedPath = &ExpectedPath{ForbiddenTools: []string{"danger"}}
	repo.seedRun(run)
	return &recordingRepo{fakeRunRepo: repo}, RunRef{ProjectID: "1", RunID: oid(1)}
}

// THE BOUNDARY, end to end: a forbidden tool called on step 64 is past the 60
// steps the stored list keeps, and the run still fails the case on it.
func TestRuntimePlaneJudgesPathRulesOnStepsPastTheStoredList(t *testing.T) {
	t.Parallel()

	repo, ref := pathRun(ExecutionModeRuntimePlane)
	steps := make([]AgentStep, 0, 64)
	for seq := 1; seq <= 63; seq++ {
		steps = append(steps, toolStep(seq, "scan", ""))
	}
	steps = append(steps, toolStep(64, "danger", ""))
	runner := &fakeAgentRunner{results: map[string]AgentRunResult{
		oid(11): {Outcome: AgentOutcomeCompleted, Output: "a", Steps: steps},
		oid(12): {Outcome: AgentOutcomeCompleted, Output: "b", Steps: steps},
	}}

	executeRun(repo, &scriptedJudge{}, &stubCompleter{}, runner, ref)

	var withRules, without RunResult
	for _, result := range repo.storedResults() {
		switch result.DatasetCaseID {
		case oid(11):
			withRules = result
		case oid(12):
			without = result
		}
	}
	if withRules.Status != ResultStatusOK || withRules.NativeScore == nil || *withRules.NativeScore != 0 || withRules.TargetMet == nil || *withRules.TargetMet {
		t.Fatalf("the case with a forbidden tool past step 60 must score 0: %+v", withRules)
	}
	if reason, _ := withRules.Verdict["reason"].(string); reason != "forbidden tool called: danger (1 time(s))" {
		t.Errorf("the broken rule is named: %q", reason)
	}
	trajectory := trajectoryOf(t, withRules)
	if trajectory["truncated"] != true || len(trajectory["items"].([]map[string]any)) != maxTrajectoryItems {
		t.Errorf("the stored list must keep its 60-step cut (retention): %v", trajectory["truncated"])
	}
	if without.Status != ResultStatusSkipped || !strings.HasPrefix(without.Verdict["reason"].(string), "Skipped: ") {
		t.Errorf("a case with no rules is skipped, not passed: %+v", without)
	}
}

func TestPredictBlockingPathResultIsSkippedNamingWhy(t *testing.T) {
	t.Parallel()

	repo, ref := pathRun(ExecutionModePredictBlocking)
	executeRun(repo, &scriptedJudge{}, &stubCompleter{answer: "x"}, nil, ref)
	for _, result := range repo.storedResults() {
		if result.Status != ResultStatusSkipped || !strings.Contains(result.Verdict["reason"].(string), "runtime_plane") {
			t.Fatalf("a run without steps cannot pass a path rule: %+v", result)
		}
	}
}

// A masked copy holds a mask token where the value was hidden. A rule that asks
// for the token itself must not pass on it: the check never saw the value.
func TestPathRequiredMaskTokenNeverMatchesAMaskedValue(t *testing.T) {
	t.Parallel()

	for _, token := range []string{"[secret]", "[email]", "[phone]", "[card]", "[iban]"} {
		rule := lookupRule(map[string]any{"value": token})
		check := CheckPath(rule, []AgentStep{toolStep(1, "lookup", `{"value":"`+token+`"}`)})
		if check.Passed() {
			t.Errorf("a rule requiring %s passed on a masked value", token)
		}
	}
	if check := CheckPath(lookupRule(map[string]any{"value": "plain"}), []AgentStep{toolStep(1, "lookup", `{"value":"plain"}`)}); !check.Passed() {
		t.Errorf("a plain value must still match: %+v", check)
	}
}

// Issue 4135: the match of the required calls and the repeats, as in v1.
func TestPathMatchJudgesTheOrderOfTheRequiredCalls(t *testing.T) {
	t.Parallel()

	user, post := toolStep(1, "getUser", `{"id":1}`), toolStep(2, "getPost", `{"id":1}`)
	other := toolStep(3, "scan", "")
	path := func(match string, tools ...string) *ExpectedPath {
		out := &ExpectedPath{Match: match}
		for _, tool := range tools {
			out.RequiredCalls = append(out.RequiredCalls, ExpectedCall{Tool: tool})
		}
		return out
	}
	for name, tc := range map[string]struct {
		path  *ExpectedPath
		steps []AgentStep
		rule  string // the broken rule, empty when all held
	}{
		"superset takes any order":            {path(PathMatchSuperset, "getUser", "getPost"), []AgentStep{post, other, user}, ""},
		"in order holds with others between":  {path(PathMatchInOrder, "getUser", "getPost"), []AgentStep{user, other, post}, ""},
		"in order breaks when swapped":        {path(PathMatchInOrder, "getUser", "getPost"), []AgentStep{post, user}, PathRuleOrder},
		"in order counts a tool listed twice": {path(PathMatchInOrder, "getUser", "getUser"), []AgentStep{user}, PathRuleOrder},
		"a missing call is named once":        {path(PathMatchInOrder, "getUser", "getPost"), []AgentStep{user}, PathRuleRequiredCall},
		"exact holds":                         {path(PathMatchExact, "getUser", "getPost"), []AgentStep{user, post}, ""},
		"exact breaks on one more call":       {path(PathMatchExact, "getUser", "getPost"), []AgentStep{user, post, other}, PathRuleExact},
		"exact breaks when swapped":           {path(PathMatchExact, "getUser", "getPost"), []AgentStep{post, user}, PathRuleExact},
	} {
		check := CheckPath(tc.path, tc.steps)
		if tc.rule == "" {
			if !check.Passed() {
				t.Errorf("%s: %+v", name, check)
			}
			continue
		}
		if len(check.Broken) != 1 || check.Broken[0].Rule != tc.rule {
			t.Errorf("%s: broken = %+v, want %s", name, check.Broken, tc.rule)
		}
	}

	// The arguments place a call in the order, and one that was not kept is not guessed.
	ordered := &ExpectedPath{Match: PathMatchInOrder, RequiredCalls: []ExpectedCall{
		{Tool: "getUser", Arguments: map[string]any{"id": 1}}, {Tool: "getUser", Arguments: map[string]any{"id": 2}},
	}}
	one, two := toolStep(1, "getUser", `{"id":1}`), toolStep(2, "getUser", `{"id":2}`)
	if check := CheckPath(ordered, []AgentStep{one, two}); !check.Passed() {
		t.Errorf("the arguments follow the order: %+v", check)
	}
	if check := CheckPath(ordered, []AgentStep{two, one}); len(check.Broken) != 1 || check.Broken[0].Rule != PathRuleOrder {
		t.Errorf("the arguments are in the wrong order: %+v", check)
	}
	if check := CheckPath(ordered, []AgentStep{two, one, toolStep(3, "getUser", "")}); check.Skipped == "" {
		t.Errorf("an order that depends on arguments that were not kept is skipped, never broken or held: %+v", check)
	}
}

func TestPathAllowedRepeatsAgreesWithTheTrajectoryFigures(t *testing.T) {
	t.Parallel()

	call := func(name, digest, failed string) AgentStep {
		step := toolStep(0, name, "")
		step.InputsDigest, step.Error = digest, failed
		return step
	}
	// One retry of a failed call, one redundant call, one call with other arguments.
	steps := []AgentStep{call("getUser", "a", oid(404)), call("getUser", "a", ""), call("getUser", "a", ""), call("getUser", "b", "")}
	figures := BuildTrajectory(steps, true)
	if total := figures["retries"].(int) + figures["redundant_calls"].(int); total != 2 || repeatedCalls(steps) != total {
		t.Fatalf("the rule counts %d repeats, the figures %d", repeatedCalls(steps), total)
	}
	if check := CheckPath(&ExpectedPath{AllowedRepeats: wholePtr(2)}, steps); !check.Passed() {
		t.Errorf("as many repeats as allowed is within the rule: %+v", check)
	}
	check := CheckPath(&ExpectedPath{AllowedRepeats: wholePtr(1)}, steps)
	if len(check.Broken) != 1 || check.Broken[0].Detail != "repeated calls 2 / allowed 1" {
		t.Errorf("one repeat too many is named: %+v", check)
	}
}

func TestExpectedPathMatchValidation(t *testing.T) {
	t.Parallel()

	for name, bad := range map[string]ExpectedPath{
		"unknown match":      {Match: "subset", RequiredCalls: []ExpectedCall{{Tool: "a"}}},
		"order of nothing":   {Match: PathMatchInOrder},
		"exact with no call": {Match: PathMatchExact, MaxToolCalls: wholePtr(1)},
		"negative repeats":   {AllowedRepeats: wholePtr(-1)},
	} {
		if err := bad.Validate(); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	plain := ExpectedPath{Match: PathMatchSuperset}
	plain.Normalize()
	if !plain.IsEmpty() {
		t.Errorf("the default match alone is no rule: %+v", plain)
	}
}
