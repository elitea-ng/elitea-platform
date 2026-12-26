package evaluation

import "github.com/elitea-ng/elitea-platform/libs/go/faults"

// The verdict of a run (issue 4145). SummarizeRun is the ONE definition: the
// repository attaches its answer to every run it reads, so the run row, the
// scorecard and an export say the same thing, and no client computes it.
//
//   - FAILED: the headline score is below FailedBelow.
//   - WARNING: the score is not below it, but a target was missed or some of
//     the evidence is not there.
//   - PASSED: the score is not below it, every expected result was scored and
//     no target was missed.
//   - NONE: the run has not ended, or nothing in it was scored.
//
// Missing evidence is an errored result, a result that is absent, skipped or
// waiting for a person, a run that ended with an error, and a stopped run. It
// never reads PASSED. It does not hide a FAILED: a score below 50 is stated
// with the gap as a second reason.
//
// A result that is not applicable (a path dimension of a group the case has no
// rule for) is left out of all of this: it is not a gap, not a miss and not a
// score.
//
// A dimension with no target can neither be met nor missed. It counts through
// the score only, and a run with no target at all says so in its reasons.

// FailedBelow is the headline score (0 to 100) under which a run failed.
const FailedBelow = 50.0

// RunSummary is the verdict of a run and the counts it was made from.
//
// Every case is in exactly one of MetAllTargets, Missed, Errors, Unscored and
// NoTargets, so the five add up to Cases.
type RunSummary struct {
	// Verdict is evaluation.verdict_passed, _warning, _failed or _none.
	Verdict faults.Code `json:"verdict"`
	// Reasons says why, the most important first. Empty for a run that passed
	// with targets.
	Reasons []faults.Code `json:"reasons"`
	Cases   int           `json:"cases"`
	// MetAllTargets counts the fully scored cases where each result with a
	// target met it.
	MetAllTargets int `json:"met_all_targets"`
	// Missed counts the cases with at least one missed target.
	Missed int `json:"missed"`
	// Errors counts the other cases with a result that ended with an error.
	Errors int `json:"errors"`
	// Unscored counts the other cases with a result that is absent, skipped or
	// waiting for a person.
	Unscored int `json:"unscored"`
	// NoTargets counts the fully scored cases of a run with no target.
	NoTargets int `json:"no_targets"`
	// Targets is the number of dimensions with a target, TargetsMissed how many
	// of them at least one case missed.
	Targets       int `json:"targets"`
	TargetsMissed int `json:"targets_missed"`
}

// ResultCell is what the verdict needs of one stored result.
type ResultCell struct {
	CaseID      string
	DimensionID string
	Status      string
	TargetMet   *bool
}

// cellOutcome is how one expected result reads for the verdict.
type cellOutcome int

const (
	cellUnscored cellOutcome = iota
	cellErrored
	cellMissed
	cellMet
	cellNoTarget
	// cellNotApplicable is a path dimension that had no rule of its group to
	// judge on the case. It is neither a gap nor a score: the case reads as if
	// the dimension were not bound to it.
	cellNotApplicable
)

func outcomeOf(cell ResultCell, stored, hasTarget bool) cellOutcome {
	switch {
	case !stored:
		return cellUnscored
	case cell.Status == ResultStatusNotApplicable:
		return cellNotApplicable
	case cell.Status == ResultStatusError:
		return cellErrored
	case cell.Status != ResultStatusOK:
		return cellUnscored
	case !hasTarget:
		return cellNoTarget
	case cell.TargetMet == nil:
		// The target was never decided, so it is not met.
		return cellUnscored
	case *cell.TargetMet:
		return cellMet
	default:
		return cellMissed
	}
}

// SummarizeRun states the verdict of a run from its frozen snapshot, its stored
// headline and its stored results. The snapshot says which results the run owes,
// so a result that was never written is seen as missing.
func SummarizeRun(run Run, cells []ResultCell) RunSummary {
	type key struct{ caseID, dimensionID string }
	stored := make(map[key]ResultCell, len(cells))
	for _, cell := range cells {
		stored[key{cell.CaseID, cell.DimensionID}] = cell
	}

	summary := RunSummary{Reasons: []faults.Code{}, Cases: len(run.Snapshot.Cases)}
	for _, binding := range run.Snapshot.Bindings {
		if binding.Target != nil {
			summary.Targets++
		}
	}

	missedDimensions := map[string]bool{}
	var errored, unscored bool
	for _, entry := range run.Snapshot.Cases {
		seen := map[cellOutcome]bool{}
		for _, binding := range run.Snapshot.Bindings {
			cell, found := stored[key{entry.ID, binding.DimensionID}]
			outcome := outcomeOf(cell, found, binding.Target != nil)
			if outcome == cellNotApplicable {
				continue
			}
			seen[outcome] = true
			if outcome == cellMissed {
				missedDimensions[binding.DimensionID] = true
			}
		}
		errored = errored || seen[cellErrored]
		unscored = unscored || seen[cellUnscored]
		switch {
		case seen[cellMissed]:
			summary.Missed++
		case seen[cellErrored]:
			summary.Errors++
		case seen[cellUnscored] || len(run.Snapshot.Bindings) == 0:
			summary.Unscored++
		case summary.Targets == 0:
			summary.NoTargets++
		default:
			summary.MetAllTargets++
		}
	}
	summary.TargetsMissed = len(missedDimensions)
	summary.Verdict, summary.Reasons = verdictOf(run, summary, errored, unscored)
	return summary
}

func verdictOf(run Run, summary RunSummary, errored, unscored bool) (faults.Code, []faults.Code) {
	if !IsRunTerminal(run.Status) {
		return faults.EvaluationVerdictNone, []faults.Code{faults.EvaluationVerdictReasonNotFinished}
	}

	reasons := []faults.Code{}
	add := func(when bool, code faults.Code) {
		if when {
			reasons = append(reasons, code)
		}
	}
	// A score that no case explains is not evidence.
	scored := run.HeadlineScore != nil && summary.Cases > 0
	low := scored && *run.HeadlineScore < FailedBelow
	incomplete := errored || unscored

	add(!scored, faults.EvaluationVerdictReasonNoScore)
	add(low, faults.EvaluationVerdictReasonScoreLow)
	add(summary.Missed > 0, faults.EvaluationVerdictReasonTargetsMissed)
	add(run.Status == RunStatusErrored, faults.EvaluationVerdictReasonRunFailed)
	add(run.Status == RunStatusCancelled, faults.EvaluationVerdictReasonRunStopped)
	// A limit that was only reported left nothing out, so it is no reason.
	add(run.LimitReached != "" && incomplete, faults.EvaluationVerdictReasonLimitReached)
	add(errored, faults.EvaluationVerdictReasonCasesErrored)
	add(unscored, faults.EvaluationVerdictReasonCasesUnscored)
	warned := len(reasons) > 0
	add(scored && summary.Targets == 0, faults.EvaluationVerdictReasonNoTargets)

	switch {
	case !scored:
		return faults.EvaluationVerdictNone, reasons
	case low:
		return faults.EvaluationVerdictFailed, reasons
	case warned:
		return faults.EvaluationVerdictWarning, reasons
	default:
		return faults.EvaluationVerdictPassed, reasons
	}
}
