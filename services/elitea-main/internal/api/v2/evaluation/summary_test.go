package evaluation

import (
	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
)

func summaryRun(status string, headline *float64, cases int, targets ...*float64) Run {
	run := Run{Status: status, HeadlineScore: headline}
	for index := range cases {
		run.Snapshot.Cases = append(run.Snapshot.Cases, SnapshotCase{ID: string(rune('1' + index))})
	}
	for index, target := range targets {
		run.Snapshot.Bindings = append(run.Snapshot.Bindings, SnapshotBinding{DimensionID: string(rune('a' + index)), Target: target})
	}
	return run
}

func summaryCell(caseID, dimensionID, status string, met *bool) ResultCell {
	return ResultCell{CaseID: caseID, DimensionID: dimensionID, Status: status, TargetMet: met}
}

func TestRunVerdict(t *testing.T) {
	t.Parallel()

	score := func(value float64) *float64 { return &value }
	yes, no, target := true, false, score(4)
	const (
		ok, failed = ResultStatusOK, ResultStatusError
		human      = ResultStatusPendingHuman
	)
	bothMet := []ResultCell{summaryCell(oid(1), "a", ok, &yes), summaryCell(oid(2), "a", ok, &yes)}
	oneMissed := []ResultCell{summaryCell(oid(1), "a", ok, &yes), summaryCell(oid(2), "a", ok, &no)}
	oneError := []ResultCell{summaryCell(oid(1), "a", ok, &yes), summaryCell(oid(2), "a", failed, nil)}
	limited := func(run Run) Run { run.LimitReached = LimitReachedTokens; return run }

	for name, test := range map[string]struct {
		run     Run
		cells   []ResultCell
		verdict faults.Code
		reasons []faults.Code
	}{
		"complete and met":       {summaryRun(RunStatusFinished, score(80), 2, target), bothMet, faults.EvaluationVerdictPassed, nil},
		"exactly 50 is not low":  {summaryRun(RunStatusFinished, score(50), 2, target), bothMet, faults.EvaluationVerdictPassed, nil},
		"below 50":               {summaryRun(RunStatusFinished, score(49.9), 2, target), bothMet, faults.EvaluationVerdictFailed, []faults.Code{faults.EvaluationVerdictReasonScoreLow}},
		"a score of 0 is scored": {summaryRun(RunStatusFinished, score(0), 2, target), bothMet, faults.EvaluationVerdictFailed, []faults.Code{faults.EvaluationVerdictReasonScoreLow}},
		"a missed target":        {summaryRun(RunStatusFinished, score(90), 2, target), oneMissed, faults.EvaluationVerdictWarning, []faults.Code{faults.EvaluationVerdictReasonTargetsMissed}},
		"below 50 and missed": {summaryRun(RunStatusFinished, score(20), 2, target), oneMissed, faults.EvaluationVerdictFailed,
			[]faults.Code{faults.EvaluationVerdictReasonScoreLow, faults.EvaluationVerdictReasonTargetsMissed}},
		"an error":               {summaryRun(RunStatusFinished, score(90), 2, target), oneError, faults.EvaluationVerdictWarning, []faults.Code{faults.EvaluationVerdictReasonCasesErrored}},
		"a result never written": {summaryRun(RunStatusFinished, score(90), 2, target), bothMet[:1], faults.EvaluationVerdictWarning, []faults.Code{faults.EvaluationVerdictReasonCasesUnscored}},
		"a person must score": {summaryRun(RunStatusFinished, score(90), 2, target), []ResultCell{bothMet[0], summaryCell(oid(2), "a", human, nil)},
			faults.EvaluationVerdictWarning, []faults.Code{faults.EvaluationVerdictReasonCasesUnscored}},
		"a target never decided": {summaryRun(RunStatusFinished, score(90), 1, target), []ResultCell{summaryCell(oid(1), "a", ok, nil)},
			faults.EvaluationVerdictWarning, []faults.Code{faults.EvaluationVerdictReasonCasesUnscored}},
		"stopped by a person, all scored": {summaryRun(RunStatusCancelled, score(90), 2, target), bothMet, faults.EvaluationVerdictWarning, []faults.Code{faults.EvaluationVerdictReasonRunStopped}},
		"ended with an error, all scored": {summaryRun(RunStatusErrored, score(90), 2, target), bothMet, faults.EvaluationVerdictWarning, []faults.Code{faults.EvaluationVerdictReasonRunFailed}},
		"stopped at a limit": {limited(summaryRun(RunStatusFinished, score(90), 2, target)), bothMet[:1], faults.EvaluationVerdictWarning,
			[]faults.Code{faults.EvaluationVerdictReasonLimitReached, faults.EvaluationVerdictReasonCasesUnscored}},
		"a limit only reported": {limited(summaryRun(RunStatusFinished, score(90), 2, target)), bothMet, faults.EvaluationVerdictPassed, nil},
		"nothing scored": {summaryRun(RunStatusFinished, nil, 1, target), []ResultCell{summaryCell(oid(1), "a", failed, nil)}, faults.EvaluationVerdictNone,
			[]faults.Code{faults.EvaluationVerdictReasonNoScore, faults.EvaluationVerdictReasonCasesErrored}},
		"still running": {summaryRun(RunStatusRunning, score(90), 2, target), bothMet, faults.EvaluationVerdictNone, []faults.Code{faults.EvaluationVerdictReasonNotFinished}},
		"no target at all": {summaryRun(RunStatusFinished, score(90), 1, nil), []ResultCell{summaryCell(oid(1), "a", ok, nil)},
			faults.EvaluationVerdictPassed, []faults.Code{faults.EvaluationVerdictReasonNoTargets}},
		"no target and below 50": {summaryRun(RunStatusFinished, score(10), 1, nil), []ResultCell{summaryCell(oid(1), "a", ok, nil)},
			faults.EvaluationVerdictFailed, []faults.Code{faults.EvaluationVerdictReasonScoreLow, faults.EvaluationVerdictReasonNoTargets}},
		"a snapshot with no case": {summaryRun(RunStatusFinished, score(90), 0, target), nil, faults.EvaluationVerdictNone,
			[]faults.Code{faults.EvaluationVerdictReasonNoScore}},
	} {
		got := SummarizeRun(test.run, test.cells)
		if got.Verdict != test.verdict || !slices.Equal(got.Reasons, test.reasons) {
			t.Errorf("%s: %s %v, want %s %v", name, got.Verdict, got.Reasons, test.verdict, test.reasons)
		}
		if sum := got.MetAllTargets + got.Missed + got.Errors + got.Unscored + got.NoTargets; sum != got.Cases {
			t.Errorf("%s: the counts add up to %d of %d cases: %+v", name, sum, got.Cases, got)
		}
		if got.Reasons == nil {
			t.Errorf("%s: reasons is null on the wire", name)
		}
	}
}

func TestRunCountsPutEachCaseInOneGroup(t *testing.T) {
	t.Parallel()

	target, headline := 4.0, 70.0
	yes, no := true, false
	// a and b have a target, c has none.
	run := summaryRun(RunStatusFinished, &headline, 5, &target, &target, nil)
	got := SummarizeRun(run, []ResultCell{
		// All met; the dimension without a target does not count against it.
		summaryCell(oid(1), "a", ResultStatusOK, &yes), summaryCell(oid(1), "b", ResultStatusOK, &yes), summaryCell(oid(1), "c", ResultStatusOK, nil),
		// Missed wins over the error of the same case.
		summaryCell(oid(2), "a", ResultStatusOK, &no), summaryCell(oid(2), "b", ResultStatusError, nil), summaryCell(oid(2), "c", ResultStatusOK, nil),
		summaryCell(oid(3), "a", ResultStatusOK, &no), summaryCell(oid(3), "b", ResultStatusOK, &yes), summaryCell(oid(3), "c", ResultStatusOK, nil),
		summaryCell(oid(4), "a", ResultStatusOK, &yes), summaryCell(oid(4), "b", ResultStatusError, nil),
		summaryCell(oid(5), "a", ResultStatusOK, &yes), summaryCell(oid(5), "b", ResultStatusSkipped, nil), summaryCell(oid(5), "c", ResultStatusOK, nil),
	})
	got.Reasons = nil
	want := RunSummary{Verdict: faults.EvaluationVerdictWarning, Cases: 5, MetAllTargets: 1, Missed: 2, Errors: 1, Unscored: 1, Targets: 2, TargetsMissed: 1}
	if got.Verdict != want.Verdict || got.Cases != want.Cases || got.MetAllTargets != want.MetAllTargets || got.Missed != want.Missed ||
		got.Errors != want.Errors || got.Unscored != want.Unscored || got.Targets != want.Targets || got.TargetsMissed != want.TargetsMissed {
		t.Errorf("got %+v, want %+v", got, want)
	}
}
