package evaluation

import (
	"context"
	"errors"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
)

// Review of issue 4135, items 1 to 3 and 10: a path group the case has no rule
// for is "not applicable", the three groups weigh as the one combined row did,
// the two forms cannot be selected together, and an old replica never scores a
// group as the combined row.

func pathLibrary() dimensionLibrary {
	one := 1.0
	row := func(id, rule string) Dimension {
		return Dimension{
			ID: id, Name: "path " + rule, AllowedEngines: []string{EnginePath}, ScaleType: ScaleBinary, ScaleMax: 1,
			Polarity: PolarityHigherBetter, DefaultWeight: 1, DefaultTarget: &one, DefaultTargetOperator: ">=", PathRule: rule,
		}
	}
	return dimensionLibrary{rows: []Dimension{
		row(oid(30), ""), row(oid(31), PathGroupToolMatch), row(oid(32), PathGroupForbiddenTools), row(oid(33), PathGroupStepBudget),
		{ID: oid(34), Name: "Tone", AllowedEngines: []string{EngineAI}, ScaleType: ScaleBinary, ScaleMax: 1, Polarity: PolarityHigherBetter, DefaultWeight: 1},
	}}
}

func TestARunMayNotSelectTheCombinedPathRowWithAGroupRow(t *testing.T) {
	t.Parallel()

	for name, ids := range map[string][]string{
		"combined with one group":  {oid(30), oid(31)},
		"combined with all groups": {oid(30), oid(31), oid(32), oid(33)},
		"a group before combined":  {oid(33), oid(34), oid(30)},
	} {
		_, err := buildSnapshot(context.Background(), pathLibrary(), "1", nil, ids, nil, "")
		var fault *faults.Error
		if !errors.As(err, &fault) || fault.Code() != faults.EvaluationPathRowsMixed || !IsPairRefusal(fault) {
			t.Errorf("%s: want the typed refusal %s, got %v", name, faults.EvaluationPathRowsMixed, err)
		}
	}
	for name, ids := range map[string][]string{
		"combined alone":            {oid(30), oid(34)},
		"the three groups together": {oid(31), oid(32), oid(33)},
		"one group":                 {oid(32)},
	} {
		if _, err := buildSnapshot(context.Background(), pathLibrary(), "1", nil, ids, nil, ""); err != nil {
			t.Errorf("%s must be accepted: %v", name, err)
		}
	}
}

// Item 10: the snapshot a group row freezes carries an engine name that a
// replica from before this change does not know, so it stores a skip (scoreOne:
// "the %q engine is not scored by the orchestrator") and never scores the group
// as the combined row. The combined row keeps the engine every replica knows.
func TestAGroupRowFreezesAnEngineAnOldReplicaSkips(t *testing.T) {
	t.Parallel()

	snapshot, err := buildSnapshot(context.Background(), pathLibrary(), "1", nil, []string{oid(31), oid(32), oid(33)}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, binding := range snapshot.Bindings {
		if binding.Engine != EnginePathGroup || EnginePathGroup == EnginePath || EnginePathGroup == EngineAI || EnginePathGroup == EngineHuman || EnginePathGroup == EngineCode {
			t.Errorf("a group row's binding is frozen as %q; it must be a name that is neither path nor any older engine", binding.Engine)
		}
		if snapshot.Dimensions[binding.DimensionID].PathRule == "" {
			t.Errorf("the frozen dimension must keep its rule group: %+v", snapshot.Dimensions[binding.DimensionID])
		}
	}
	combined, err := buildSnapshot(context.Background(), pathLibrary(), "1", nil, []string{oid(30)}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if combined.Bindings[0].Engine != EnginePath || combined.Dimensions[oid(30)].PathRule != "" {
		t.Errorf("the combined row stays on the engine every replica knows: %+v", combined.Bindings[0])
	}
}

func TestNotApplicableIsNeitherAnErrorNorAGapInTheVerdict(t *testing.T) {
	t.Parallel()

	target, headline := 1.0, 80.0
	yes := true
	run := summaryRun(RunStatusFinished, &headline, 2, &target, &target)
	got := SummarizeRun(run, []ResultCell{
		summaryCell(oid(1), "a", ResultStatusOK, &yes), summaryCell(oid(1), "b", ResultStatusNotApplicable, nil),
		summaryCell(oid(2), "a", ResultStatusOK, &yes), summaryCell(oid(2), "b", ResultStatusNotApplicable, nil),
	})
	if got.Verdict != faults.EvaluationVerdictPassed || got.MetAllTargets != 2 || got.Unscored != 0 || got.Errors != 0 {
		t.Fatalf("a group with no rule must not make cases unscored: %+v", got)
	}
	// The same cells with a skip instead (a case whose agent could not be
	// judged) stay a gap: the difference is the point.
	skipped := SummarizeRun(run, []ResultCell{
		summaryCell(oid(1), "a", ResultStatusOK, &yes), summaryCell(oid(1), "b", ResultStatusSkipped, nil),
		summaryCell(oid(2), "a", ResultStatusOK, &yes), summaryCell(oid(2), "b", ResultStatusSkipped, nil),
	})
	if skipped.Unscored != 2 {
		t.Fatalf("a skip is still a gap: %+v", skipped)
	}
	// A case whose only cells are not applicable has nothing to judge: it is
	// not counted as unscored either.
	only := SummarizeRun(summaryRun(RunStatusFinished, &headline, 2, &target), []ResultCell{
		summaryCell(oid(1), "a", ResultStatusOK, &yes), summaryCell(oid(2), "a", ResultStatusNotApplicable, nil),
	})
	if only.Unscored != 0 || only.Verdict != faults.EvaluationVerdictPassed {
		t.Fatalf("a case with nothing applicable is not a gap: %+v", only)
	}
}

func TestForGroupWithNoRuleOfThatGroupIsNotApplicableWhateverElseIsSkipped(t *testing.T) {
	t.Parallel()

	path := &ExpectedPath{MaxToolCalls: wholePtr(3)}
	check := CheckPath(path, []AgentStep{toolStep(1, "a", "")})
	for _, group := range []string{PathGroupToolMatch, PathGroupForbiddenTools} {
		got := check.ForGroup(path, group)
		if !got.NotApplicable || got.Skipped == "" || got.Evidence()["not_applicable"] != true {
			t.Errorf("%s: no rule of that group means not applicable: %+v", group, got)
		}
	}
	if got := check.ForGroup(path, PathGroupStepBudget); got.NotApplicable || got.Skipped != "" {
		t.Errorf("the group with a rule is judged: %+v", got)
	}
}

// The three groups together weigh what the one combined row did: a case that
// breaks (or holds) every group has the headline it had under the combined row.
func TestSplittingThePathRowChangesNoHeadlineByItself(t *testing.T) {
	t.Parallel()

	weights := func(dimension map[string]SnapshotDimension, bindings ...SnapshotBinding) RunSnapshot {
		return RunSnapshot{HeadlineRule: HeadlineRuleWeighted, Dimensions: dimension, Bindings: bindings}
	}
	combined := weights(map[string]SnapshotDimension{"tone": {}, "path": {}},
		SnapshotBinding{DimensionID: "tone", Weight: 1}, SnapshotBinding{DimensionID: "path", Weight: 1})
	split := weights(map[string]SnapshotDimension{
		"tone": {}, "m": {PathRule: PathGroupToolMatch}, "f": {PathRule: PathGroupForbiddenTools}, "b": {PathRule: PathGroupStepBudget},
	}, SnapshotBinding{DimensionID: "tone", Weight: 1}, SnapshotBinding{DimensionID: "m", Weight: 1},
		SnapshotBinding{DimensionID: "f", Weight: 1}, SnapshotBinding{DimensionID: "b", Weight: 1})

	for name, test := range map[string]struct {
		path  float64
		tone  float64
		cases int
	}{
		"every group fails": {0, 100, 1},
		"every group holds": {100, 40, 1},
	} {
		oldWay := ComputeHeadline(combined, []ScoredCell{{CaseID: "c", DimensionID: "tone", Score: test.tone}, {CaseID: "c", DimensionID: "path", Score: test.path}})
		newWay := ComputeHeadline(split, []ScoredCell{{CaseID: "c", DimensionID: "tone", Score: test.tone},
			{CaseID: "c", DimensionID: "m", Score: test.path}, {CaseID: "c", DimensionID: "f", Score: test.path}, {CaseID: "c", DimensionID: "b", Score: test.path}})
		if oldWay == nil || newWay == nil || *oldWay != *newWay {
			t.Errorf("%s: combined %v, split %v: the split must change no headline", name, oldWay, newWay)
		}
	}
	// A case with a rule of one group only (the others are not applicable and
	// carry no score) weighs the path as much as the combined row did.
	oldWay := ComputeHeadline(combined, []ScoredCell{{CaseID: "c", DimensionID: "tone", Score: 100}, {CaseID: "c", DimensionID: "path", Score: 0}})
	oneGroup := ComputeHeadline(split, []ScoredCell{{CaseID: "c", DimensionID: "tone", Score: 100}, {CaseID: "c", DimensionID: "b", Score: 0}})
	if oldWay == nil || oneGroup == nil || *oldWay != *oneGroup {
		t.Errorf("one scoring group carries the whole path weight: combined %v, split %v", oldWay, oneGroup)
	}
}

// What an old replica does with a binding it does not know is the premise of
// the snapshot shape above: it stores a skip that names the engine, so the run
// is incomplete and never wrong. The replica of this change behaves the same on
// an engine it does not know.
func TestAnEngineTheOrchestratorDoesNotKnowIsStoredAsASkipNeverScored(t *testing.T) {
	t.Parallel()

	repo, ref := groupedPathRun()
	for index := range repo.runs[ref.RunID].Snapshot.Bindings {
		repo.runs[ref.RunID].Snapshot.Bindings[index].Engine = "path_from_the_future"
	}
	steps := []AgentStep{toolStep(1, "getUser", "")}
	runner := &fakeAgentRunner{results: map[string]AgentRunResult{
		oid(11): {Outcome: AgentOutcomeCompleted, Output: "a", Steps: steps}, oid(12): {Outcome: AgentOutcomeCompleted, Output: "b", Steps: steps},
	}}
	executeRun(repo, &scriptedJudge{}, &stubCompleter{}, runner, ref)
	if len(repo.storedResults()) == 0 {
		t.Fatal("the run stored nothing")
	}
	for _, result := range repo.storedResults() {
		if result.Status != ResultStatusSkipped || result.NativeScore != nil {
			t.Errorf("an unknown engine must be skipped, never scored: %+v", result)
		}
	}
}
