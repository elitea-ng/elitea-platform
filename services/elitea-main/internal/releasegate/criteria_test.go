package releasegate

import (
	"errors"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/evaluation"
)

func score(value float64) *float64 { return &value }

func met(value bool) *bool { return &value }

func ok(caseID, dimensionID string, normalized float64, target *bool) evaluation.RunResult {
	return evaluation.RunResult{
		DatasetCaseID: caseID, DimensionID: dimensionID, Status: evaluation.ResultStatusOK,
		NormalizedScore: score(normalized), NativeScore: score(normalized), TargetMet: target,
	}
}

func finished(id int64, results ...evaluation.RunResult) *RunEvidence {
	return &RunEvidence{EvalRunID: objectids.ObjectIDFromTestNumber(uint64(id)), Status: evaluation.RunStatusFinished, Results: results}
}

func threshold(dimension string, min float64) Criterion {
	return Criterion{DimensionID: dimension, Kind: CriterionThreshold, MinScore: score(min)}
}

func noWorse(dimension string, drop float64) Criterion {
	return Criterion{DimensionID: dimension, Kind: CriterionNoWorseThan, MaxDrop: score(drop)}
}

func codes(failures []GateFailure) []string {
	out := make([]string, 0, len(failures))
	for _, failure := range failures {
		out = append(out, failure.Code)
	}
	return out
}

func TestEvaluateNoSuitePasses(t *testing.T) {
	state, outcome, failures := Evaluate(nil)
	if state != StatePassed || len(outcome) != 0 || len(failures) != 0 {
		t.Fatalf("Evaluate(nil) = %s %v %v, want passed with nothing", state, outcome, failures)
	}
}

func TestEvaluateThreshold(t *testing.T) {
	suite := SuiteConfig{DatasetID: objectids.ObjectIDFromTestNumber(4), Criteria: []Criterion{threshold(oid(1), 70)}}

	state, outcome, failures := Evaluate([]SuiteEvidence{{
		Suite: suite, Candidate: finished(10, ok(oid(1), oid(1), 80, nil), ok(oid(2), oid(1), 70, nil)),
	}})
	if state != StatePassed || len(failures) != 0 {
		t.Fatalf("a mean of 75 against 70: %s %v", state, failures)
	}
	if got := outcome[0].Criteria[0]; got.Status != CriterionPassed || *got.Score != 75 || *got.Required != 70 {
		t.Fatalf("criterion outcome = %+v", got)
	}

	state, _, failures = Evaluate([]SuiteEvidence{{
		Suite: suite, Candidate: finished(10, ok(oid(1), oid(1), 80, nil), ok(oid(2), oid(1), 50, nil)),
	}})
	if state != StateFailed || len(failures) != 1 || failures[0].Code != FailureThresholdNotMet {
		t.Fatalf("a mean of 65 against 70: %s %v", state, codes(failures))
	}
	if *failures[0].Score != 65 || failures[0].DimensionID != oid(1) || failures[0].EvalRunID != objectids.ObjectIDFromTestNumber(10) {
		t.Fatalf("failure = %+v", failures[0])
	}
}

func TestEvaluateNoWorseThan(t *testing.T) {
	suite := SuiteConfig{DatasetID: objectids.ObjectIDFromTestNumber(4), Criteria: []Criterion{noWorse(oid(1), 5)}}
	baseline := finished(11, ok(oid(1), oid(1), 80, nil), ok(oid(2), oid(1), 80, nil))

	state, _, failures := Evaluate([]SuiteEvidence{{
		Suite: suite, Candidate: finished(10, ok(oid(1), oid(1), 76, nil), ok(oid(2), oid(1), 76, nil)), Baseline: baseline,
	}})
	if state != StatePassed {
		t.Fatalf("76 against 80 - 5: %s %v", state, codes(failures))
	}

	state, _, failures = Evaluate([]SuiteEvidence{{
		Suite: suite, Candidate: finished(10, ok(oid(1), oid(1), 70, nil), ok(oid(2), oid(1), 74, nil)), Baseline: baseline,
	}})
	if state != StateFailed || failures[0].Code != FailureScoreRegressed {
		t.Fatalf("72 against 80 - 5: %s %v", state, codes(failures))
	}
	if *failures[0].Baseline != 80 || *failures[0].Required != 75 {
		t.Fatalf("failure = %+v", failures[0])
	}

	// No current release: there is nothing to be worse than.
	state, outcome, _ := Evaluate([]SuiteEvidence{{
		Suite: suite, Candidate: finished(10, ok(oid(1), oid(1), 10, nil)),
	}})
	if state != StatePassed || outcome[0].Criteria[0].Status != CriterionNotApplicable {
		t.Fatalf("no release: %s %+v", state, outcome[0].Criteria[0])
	}
}

func TestEvaluateRegressionListsCasesInRunOrder(t *testing.T) {
	suite := SuiteConfig{DatasetID: objectids.ObjectIDFromTestNumber(4), Regression: true, Criteria: []Criterion{threshold(oid(1), 0), threshold(oid(2), 0)}}
	baseline := finished(11,
		ok(oid(7), oid(1), 100, met(true)), ok(oid(7), oid(2), 100, met(true)),
		ok(oid(8), oid(1), 100, met(true)), ok(oid(8), oid(2), 0, met(false)),
		ok(oid(9), oid(1), 100, met(true)), ok(oid(9), oid(2), 100, met(true)),
	)
	candidate := finished(10,
		// Case 7 regresses on dimension 2.
		ok(oid(7), oid(1), 100, met(true)), ok(oid(7), oid(2), 0, met(false)),
		// Case 8 failed dimension 2 before as well: not a regression.
		ok(oid(8), oid(1), 100, met(true)), ok(oid(8), oid(2), 0, met(false)),
		// Case 9 errors on dimension 1 now: a regression.
		evaluation.RunResult{DatasetCaseID: oid(9), DimensionID: oid(1), Status: evaluation.ResultStatusError},
		ok(oid(9), oid(2), 100, met(true)),
	)

	state, outcome, failures := Evaluate([]SuiteEvidence{{
		Suite: suite, Candidate: candidate, Baseline: baseline,
		CaseNames: map[string]string{oid(7): "What is Go?", oid(9): "And Rust?"},
	}})
	if state != StateFailed {
		t.Fatalf("state = %s", state)
	}
	var regression *GateFailure
	for index := range failures {
		if failures[index].Code == FailureRegression {
			regression = &failures[index]
		}
	}
	if regression == nil {
		t.Fatalf("no regression failure in %v", codes(failures))
	}
	want := []RegressedCase{
		{CaseID: oid(7), Name: "What is Go?", DimensionIDs: []string{oid(2)}},
		{CaseID: oid(9), Name: "And Rust?", DimensionIDs: []string{oid(1)}},
	}
	if len(regression.Cases) != len(want) {
		t.Fatalf("regressed cases = %+v", regression.Cases)
	}
	for index, item := range want {
		got := regression.Cases[index]
		if got.CaseID != item.CaseID || got.Name != item.Name || len(got.DimensionIDs) != 1 || got.DimensionIDs[0] != item.DimensionIDs[0] {
			t.Errorf("case %d = %+v, want %+v", index, got, item)
		}
	}
	if len(outcome[0].RegressedCases) != 2 {
		t.Errorf("the outcome does not list the regressed cases: %+v", outcome[0])
	}
}

func TestEvaluateRunThatDidNotFinishFailsTheGate(t *testing.T) {
	suite := SuiteConfig{DatasetID: objectids.ObjectIDFromTestNumber(4), Criteria: []Criterion{threshold(oid(1), 0)}}
	cases := map[string]*RunEvidence{
		FailureRunErrored:   {EvalRunID: objectids.ObjectIDFromTestNumber(10), Status: evaluation.RunStatusErrored, Error: "the dataset could not be read"},
		FailureRunCancelled: {EvalRunID: objectids.ObjectIDFromTestNumber(10), Status: evaluation.RunStatusCancelled},
		FailureRunMissing:   {EvalRunID: objectids.ObjectIDFromTestNumber(10), Missing: true},
	}
	for code, run := range cases {
		state, outcome, failures := Evaluate([]SuiteEvidence{{Suite: suite, Candidate: run}})
		if state != StateFailed || len(failures) != 1 || failures[0].Code != code {
			t.Errorf("%s: %s %v", code, state, codes(failures))
		}
		if outcome[0].Criteria[0].Status != CriterionNotEvaluated {
			t.Errorf("%s: criterion = %+v", code, outcome[0].Criteria[0])
		}
	}

	// An errored BASELINE fails the gate too.
	state, _, failures := Evaluate([]SuiteEvidence{{
		Suite:     SuiteConfig{DatasetID: objectids.ObjectIDFromTestNumber(4), Regression: true, Criteria: []Criterion{threshold(oid(1), 0)}},
		Candidate: finished(10, ok(oid(1), oid(1), 90, nil)),
		Baseline:  &RunEvidence{EvalRunID: objectids.ObjectIDFromTestNumber(11), Status: evaluation.RunStatusErrored},
	}})
	if state != StateFailed || failures[0].Code != FailureRunErrored || failures[0].Role != RoleBaseline {
		t.Fatalf("errored baseline: %s %+v", state, failures)
	}
}

func TestEvaluateUnscoredAndIncompleteDimensions(t *testing.T) {
	suite := SuiteConfig{DatasetID: objectids.ObjectIDFromTestNumber(4), Criteria: []Criterion{threshold(oid(1), 50)}}

	_, _, failures := Evaluate([]SuiteEvidence{{
		Suite: suite, Candidate: finished(10, evaluation.RunResult{DatasetCaseID: oid(1), DimensionID: oid(1), Status: evaluation.ResultStatusError}),
	}})
	if len(failures) != 1 || failures[0].Code != FailureDimensionUnscored {
		t.Fatalf("no ok score: %v", codes(failures))
	}

	// One case scored 100 and one errored: the mean of the one is not
	// accepted for the dimension.
	_, _, failures = Evaluate([]SuiteEvidence{{
		Suite: suite, Candidate: finished(10,
			ok(oid(1), oid(1), 100, nil),
			evaluation.RunResult{DatasetCaseID: oid(2), DimensionID: oid(1), Status: evaluation.ResultStatusError}),
	}})
	if len(failures) != 1 || failures[0].Code != FailureDimensionIncomplete {
		t.Fatalf("one case errored: %v", codes(failures))
	}
}

func TestEvaluateNotRunnableAndSkippedSuites(t *testing.T) {
	state, outcome, failures := Evaluate([]SuiteEvidence{
		{Suite: SuiteConfig{DatasetID: objectids.ObjectIDFromTestNumber(4), Criteria: []Criterion{threshold(oid(1), 0)}}, NotRunnable: "dataset " + oid(4) + " was deleted"},
		{Suite: SuiteConfig{DatasetID: objectids.ObjectIDFromTestNumber(5), Criteria: []Criterion{threshold(oid(1), 0)}}, Skipped: true},
	})
	if state != StateFailed || len(failures) != 1 || failures[0].Code != FailureSuiteNotRunnable || failures[0].DatasetID != objectids.ObjectIDFromTestNumber(4) {
		t.Fatalf("%s %+v", state, failures)
	}
	if outcome[1].Criteria[0].Status != CriterionNotEvaluated {
		t.Fatalf("skipped suite outcome = %+v", outcome[1])
	}
}

func TestSuiteConfigValidate(t *testing.T) {
	days := 0
	bad := []SuiteConfig{
		{ApplicationID: objectids.ApplicationIDFromTestNumber(1), DatasetID: objectids.ObjectIDFromTestNumber(2)},
		{ApplicationID: objectids.ApplicationIDFromTestNumber(1), DatasetID: objectids.ObjectIDFromTestNumber(2), Criteria: []Criterion{{DimensionID: "x", Kind: CriterionThreshold, MinScore: score(1)}}},
		{ApplicationID: objectids.ApplicationIDFromTestNumber(1), DatasetID: objectids.ObjectIDFromTestNumber(2), Criteria: []Criterion{{DimensionID: oid(1), Kind: CriterionThreshold}}},
		{ApplicationID: objectids.ApplicationIDFromTestNumber(1), DatasetID: objectids.ObjectIDFromTestNumber(2), Criteria: []Criterion{{DimensionID: oid(1), Kind: CriterionThreshold, MinScore: score(101)}}},
		{ApplicationID: objectids.ApplicationIDFromTestNumber(1), DatasetID: objectids.ObjectIDFromTestNumber(2), Criteria: []Criterion{{DimensionID: oid(1), Kind: CriterionNoWorseThan, MinScore: score(1)}}},
		{ApplicationID: objectids.ApplicationIDFromTestNumber(1), DatasetID: objectids.ObjectIDFromTestNumber(2), Criteria: []Criterion{{DimensionID: oid(1), Kind: "average", MinScore: score(1)}}},
		{ApplicationID: objectids.ApplicationIDFromTestNumber(1), DatasetID: objectids.ObjectIDFromTestNumber(2), Criteria: []Criterion{threshold(oid(1), 1), noWorse(oid(1), 2)}},
		{ApplicationID: objectids.ApplicationIDFromTestNumber(1), DatasetID: objectids.ObjectIDFromTestNumber(2), Criteria: []Criterion{threshold(oid(1), 1)}, ReevaluateEveryDays: &days},
		{ApplicationID: objectids.ApplicationIDFromTestNumber(1), DatasetID: objectids.ObjectIDFromTestNumber(2), Criteria: []Criterion{
			threshold(oid(1), 1), threshold(oid(2), 1), threshold(oid(3), 1), threshold(oid(4), 1), threshold(oid(5), 1), threshold(oid(6), 1),
		}},
	}
	for index, suite := range bad {
		if err := suite.Validate(); !errors.Is(err, ErrInvalidConfig) {
			t.Errorf("config %d: err = %v, want ErrInvalidConfig", index, err)
		}
	}
	good := SuiteConfig{ApplicationID: objectids.ApplicationIDFromTestNumber(1), DatasetID: objectids.ObjectIDFromTestNumber(2), Criteria: []Criterion{threshold(oid(1), 70), noWorse(oid(2), 5)}}
	if err := good.Validate(); err != nil {
		t.Fatalf("valid config: %v", err)
	}
	if !good.NeedsBaseline() {
		t.Error("a no_worse_than criterion needs a baseline")
	}
}

func TestCaseName(t *testing.T) {
	long := ""
	for range 200 {
		long += "a"
	}
	if got := CaseName("  what\n is   Go? "); got != "what is Go?" {
		t.Errorf("CaseName = %q", got)
	}
	if got := []rune(CaseName(long)); len(got) != caseExcerptLength {
		t.Errorf("CaseName length = %d", len(got))
	}
}

func TestLoosens(t *testing.T) {
	current := &SuiteConfig{Regression: true, Criteria: []Criterion{
		{DimensionID: oid(1), Kind: CriterionThreshold, MinScore: score(70)},
		{DimensionID: oid(2), Kind: CriterionNoWorseThan, MaxDrop: score(5)},
	}}
	with := func(edit func(*SuiteConfig)) *SuiteConfig {
		next := *current
		next.Criteria = append([]Criterion(nil), current.Criteria...)
		edit(&next)
		return &next
	}
	for _, c := range []struct {
		name          string
		current, next *SuiteConfig
		want          bool
	}{
		{"new suite", nil, current, false},
		{"unchanged", current, with(func(*SuiteConfig) {}), false},
		{"unmark", current, nil, true},
		{"unset regression", current, with(func(s *SuiteConfig) { s.Regression = false }), true},
		{"remove a criterion", current, with(func(s *SuiteConfig) { s.Criteria = s.Criteria[:1] }), true},
		{"lower min_score", current, with(func(s *SuiteConfig) { s.Criteria[0].MinScore = score(60) }), true},
		{"raise min_score", current, with(func(s *SuiteConfig) { s.Criteria[0].MinScore = score(80) }), false},
		{"raise max_drop", current, with(func(s *SuiteConfig) { s.Criteria[1].MaxDrop = score(10) }), true},
		{"lower max_drop", current, with(func(s *SuiteConfig) { s.Criteria[1].MaxDrop = score(2) }), false},
		{"change a kind", current, with(func(s *SuiteConfig) {
			s.Criteria[0] = Criterion{DimensionID: oid(1), Kind: CriterionNoWorseThan, MaxDrop: score(0)}
		}), true},
		{"add a criterion", current, with(func(s *SuiteConfig) {
			s.Criteria = append(s.Criteria, Criterion{DimensionID: oid(3), Kind: CriterionThreshold, MinScore: score(50)})
		}), false},
		{"drop the schedule", current, with(func(s *SuiteConfig) { s.ReevaluateEveryDays = nil }), false},
	} {
		if got := Loosens(c.current, c.next); got != c.want {
			t.Errorf("%s: Loosens = %v, want %v", c.name, got, c.want)
		}
	}
}

// ISSUE 4164. A gate failure names the dimension a person reads in the library,
// not its numeric id; a dimension no run carries a name for falls back to the
// id. The regressed cases carry the names beside the ids.
func TestGateFailuresNameTheDimensionNotItsID(t *testing.T) {
	named := func(run *RunEvidence) *RunEvidence {
		run.DimensionNames = map[string]string{oid(43): "correct", oid(44): "english"}
		return run
	}
	suite := SuiteConfig{
		DatasetID: objectids.ObjectIDFromTestNumber(4), Regression: true,
		Criteria: []Criterion{threshold(oid(44), 70), noWorse(oid(43), 10)},
	}
	baseline := named(finished(11, ok(oid(1), oid(43), 100, met(true)), ok(oid(1), oid(44), 100, nil)))
	candidate := named(finished(10, ok(oid(1), oid(43), 0, met(false)), ok(oid(1), oid(44), 50, nil)))

	state, _, failures := Evaluate([]SuiteEvidence{{
		Suite: suite, Candidate: candidate, Baseline: baseline, CaseNames: map[string]string{oid(1): "What is the capital of France?"},
	}})
	if state != StateFailed {
		t.Fatalf("state = %s, want failed", state)
	}
	var messages string
	for _, failure := range failures {
		messages += failure.Message + "\n"
		for _, regressed := range failure.Cases {
			if got := strings.Join(regressed.DimensionNames, ","); got != "correct,english" {
				t.Errorf("regressed case names = %v, want [correct english] beside ids %v", regressed.DimensionNames, regressed.DimensionIDs)
			}
		}
	}
	for _, want := range []string{`"english" scored 50.00, below the threshold 70.00`,
		`"correct" scored 0.00, more than 10.00 points below the current release's 100.00`} {
		if !strings.Contains(messages, want) {
			t.Errorf("failure texts do not say %q:\n%s", want, messages)
		}
	}
	if strings.Contains(messages, "dimension "+oid(43)) || strings.Contains(messages, "dimension "+oid(44)) {
		t.Errorf("a failure still names a dimension by id:\n%s", messages)
	}

	// No run carries a name: the id is all there is.
	_, _, failures = Evaluate([]SuiteEvidence{{
		Suite:     SuiteConfig{DatasetID: objectids.ObjectIDFromTestNumber(4), Criteria: []Criterion{threshold(oid(44), 70)}},
		Candidate: finished(10, ok(oid(1), oid(44), 50, nil)),
	}})
	if len(failures) != 1 || !strings.Contains(failures[0].Message, "dimension "+oid(44)+" scored") {
		t.Errorf("without a name the text keeps the id: %v", failures)
	}
}

// The regressed cases stand in the order the runs scored them: the order of
// GUIDs says nothing.
func TestRegressedCasesKeepTheRunOrder(t *testing.T) {
	suite := SuiteConfig{DatasetID: objectids.ObjectIDFromTestNumber(4), Regression: true, Criteria: []Criterion{threshold(oid(1), 0)}}
	_, outcome, _ := Evaluate([]SuiteEvidence{{
		Suite:     suite,
		Candidate: finished(10, ok(oid(9), oid(1), 0, met(false)), ok(oid(2), oid(1), 0, met(false)), ok(oid(5), oid(1), 0, met(false))),
		Baseline:  finished(11, ok(oid(9), oid(1), 100, met(true)), ok(oid(2), oid(1), 100, met(true)), ok(oid(5), oid(1), 100, met(true))),
	}})
	var got []string
	for _, item := range outcome[0].RegressedCases {
		got = append(got, item.CaseID)
	}
	if want := []string{oid(9), oid(2), oid(5)}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("regressed cases = %v, want %v", got, want)
	}
}

// oid is the text of the test object id n.
func oid(n uint64) string { return objectids.ObjectIDFromTestNumber(n).String() }

// Review of issue 4135 (items 1 to 3): a result that is "not applicable" is
// neither unscored nor incomplete in the gate, and a path dimension on which NO
// case has a rule is not a silent pass.
func notApplicable(caseID, dimensionID string) evaluation.RunResult {
	return evaluation.RunResult{DatasetCaseID: caseID, DimensionID: dimensionID, Status: evaluation.ResultStatusNotApplicable}
}

func TestNotApplicableCasesAreNotIncompleteForTheGate(t *testing.T) {
	suite := SuiteConfig{DatasetID: objectids.ObjectIDFromTestNumber(4), Criteria: []Criterion{threshold(oid(1), 50)}}
	// Case 2 has no rule of this group; case 1 scored 100. The mean is the one
	// case that applies, and nothing is incomplete.
	state, _, failures := Evaluate([]SuiteEvidence{{
		Suite: suite, Candidate: finished(10, ok(oid(1), oid(1), 100, nil), notApplicable(oid(2), oid(1))),
	}})
	if state != StatePassed || len(failures) != 0 {
		t.Fatalf("a case with no rule of the group must not make the dimension incomplete: %s %v", state, codes(failures))
	}
	// An error is still incomplete, next to a not applicable case.
	_, _, failures = Evaluate([]SuiteEvidence{{
		Suite: suite, Candidate: finished(10, ok(oid(1), oid(1), 100, nil), notApplicable(oid(2), oid(1)),
			evaluation.RunResult{DatasetCaseID: oid(3), DimensionID: oid(1), Status: evaluation.ResultStatusError}),
	}})
	if len(failures) != 1 || failures[0].Code != FailureDimensionIncomplete {
		t.Fatalf("an errored case stays incomplete: %v", codes(failures))
	}
}

// No case has a rule of the group: the dimension has no score, so a threshold
// on it is not met by default. It fails as unscored, with a message that says
// to add a rule or take the criterion out.
func TestADimensionNoCaseHasARuleForFailsTheGateInsteadOfPassing(t *testing.T) {
	for name, criterion := range map[string]Criterion{"threshold": threshold(oid(1), 0), "no worse than": noWorse(oid(1), 100)} {
		suite := SuiteConfig{DatasetID: objectids.ObjectIDFromTestNumber(4), Criteria: []Criterion{criterion}}
		state, _, failures := Evaluate([]SuiteEvidence{{
			Suite: suite, Candidate: finished(10, notApplicable(oid(1), oid(1)), notApplicable(oid(2), oid(1))),
			Baseline: finished(11, notApplicable(oid(1), oid(1)), notApplicable(oid(2), oid(1))),
		}})
		if state == StatePassed || len(failures) != 1 || failures[0].Code != FailureDimensionUnscored || !strings.Contains(failures[0].Message, "add a rule to a case") {
			t.Errorf("%s: %s %v %+v", name, state, codes(failures), failures)
		}
	}
}

func TestANotApplicableCaseIsNeitherARegressionNorAnImprovement(t *testing.T) {
	suite := SuiteConfig{DatasetID: objectids.ObjectIDFromTestNumber(4), Criteria: []Criterion{noWorse(oid(1), 5)}}
	state, _, failures := Evaluate([]SuiteEvidence{{
		Suite:     suite,
		Baseline:  finished(11, ok(oid(1), oid(1), 100, nil), notApplicable(oid(2), oid(1))),
		Candidate: finished(10, ok(oid(1), oid(1), 100, nil), notApplicable(oid(2), oid(1))),
	}})
	if state != StatePassed || len(failures) != 0 {
		t.Fatalf("not applicable on both sides is no regression: %s %v", state, codes(failures))
	}
}
