package evaluation

import (
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

// What a suite changes for ITSELF (issues 4140 and 4148).
//
// A suite is the one object a person saves and runs with. Besides the run
// settings it can state, for runs of this suite only, the weight and target of
// a dimension and the cases it leaves out. The library row, the dataset's own
// `excluded` flag and every other suite are untouched. The run start copies the
// result into the run's snapshot (bindings, cases and SnapshotSuiteOverrides)
// and never reads the suite again.

// Bounds, so a body always fits the columns and a typo is refused.
const (
	MaxSuiteOverrides      = 50
	MaxSuiteExcludedCases  = 200
	MaxOverrideWeight      = 1000.0
	maxOverrideTargetAbs   = 1e9
	suiteOverridesFieldMsg = "dimension_overrides"
)

// DimensionOverride is the weight and target of one dimension for one suite.
// An absent field inherits the library value. Target and operator go together.
type DimensionOverride struct {
	Weight         *float64 `json:"weight,omitempty"`
	Target         *float64 `json:"target,omitempty"`
	TargetOperator *string  `json:"target_operator,omitempty"`
}

// DimensionOverrides is keyed by library dimension id.
type DimensionOverrides map[string]DimensionOverride

// Normalize drops an override that says nothing, so a stored suite holds only
// real changes.
func (o DimensionOverrides) Normalize() DimensionOverrides {
	out := make(DimensionOverrides, len(o))
	for id, override := range o {
		if override.Weight == nil && override.Target == nil && override.TargetOperator == nil {
			continue
		}
		out[id] = override
	}
	return out
}

// Validate refuses what cannot be stored or applied. The scale of a target is
// known only at the run start, which checks it there (ApplySuite).
func (o DimensionOverrides) Validate() error {
	if len(o) > MaxSuiteOverrides {
		return apierr.BadRequest(fmt.Sprintf("%s holds at most %d dimensions", suiteOverridesFieldMsg, MaxSuiteOverrides))
	}
	for id, override := range o {
		if n, err := strconv.Atoi(id); err != nil || n <= 0 {
			return apierr.BadRequest(fmt.Sprintf("%s: %q is not a dimension id", suiteOverridesFieldMsg, id))
		}
		if override.Weight != nil && (math.IsNaN(*override.Weight) || math.IsInf(*override.Weight, 0) || *override.Weight <= 0 || *override.Weight > MaxOverrideWeight) {
			return apierr.BadRequest(fmt.Sprintf("%s: the weight of dimension %s is above 0 and at most %g", suiteOverridesFieldMsg, id, MaxOverrideWeight))
		}
		if (override.Target == nil) != (override.TargetOperator == nil) {
			return apierr.BadRequest(fmt.Sprintf("%s: give both target and target_operator for dimension %s, or neither", suiteOverridesFieldMsg, id))
		}
		if override.Target != nil {
			if math.IsNaN(*override.Target) || math.IsInf(*override.Target, 0) || math.Abs(*override.Target) > maxOverrideTargetAbs {
				return apierr.BadRequest(fmt.Sprintf("%s: the target of dimension %s is not a usable number", suiteOverridesFieldMsg, id))
			}
			if !knownOperators[*override.TargetOperator] {
				return apierr.BadRequest(fmt.Sprintf("%s: target_operator of dimension %s must be one of >=, >, <=, <, ==", suiteOverridesFieldMsg, id))
			}
		}
	}
	return nil
}

// NormalizeCaseIDs trims, drops blanks and repeats and sorts the ids.
func NormalizeCaseIDs(ids []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool {
		a, errA := strconv.Atoi(out[i])
		b, errB := strconv.Atoi(out[j])
		if errA == nil && errB == nil {
			return a < b
		}
		return out[i] < out[j]
	})
	return out
}

// ValidateCaseIDs refuses an id that is not a case id and a list that is too long.
func ValidateCaseIDs(ids []string) error {
	if len(ids) > MaxSuiteExcludedCases {
		return apierr.BadRequest(fmt.Sprintf("excluded_case_ids holds at most %d cases", MaxSuiteExcludedCases))
	}
	for _, id := range ids {
		if n, err := strconv.Atoi(id); err != nil || n <= 0 {
			return apierr.BadRequest(fmt.Sprintf("excluded_case_ids: %q is not a case id", id))
		}
	}
	return nil
}

// SnapshotSuiteOverrides records what a suite changed for one run, frozen at
// start, so a reader (the scorecard, a comparison) can say that the run used
// suite-specific scoring without diffing against the library. The run's own
// bindings and cases already carry the result.
type SnapshotSuiteOverrides struct {
	// Dimensions are the dimensions of the run whose weight or target the suite
	// overrode, in binding order.
	Dimensions []string `json:"dimensions,omitempty"`
	// ExcludedCases are the cases of the run's dataset the suite left out.
	ExcludedCases []string `json:"excluded_cases,omitempty"`
}

// IsEmpty reports whether the suite changed nothing for the run.
func (s *SnapshotSuiteOverrides) IsEmpty() bool {
	return s == nil || (len(s.Dimensions) == 0 && len(s.ExcludedCases) == 0)
}

// errSuiteLeavesNoCase is the 422 for a suite that leaves out every active
// case of the dataset it runs on, like errAllCasesExcluded for the dataset.
var errSuiteLeavesNoCase error = &apierr.APIError{
	Status:  http.StatusUnprocessableEntity,
	Code:    "unprocessable_entity",
	Message: "this suite leaves out every active case of the dataset, so there is nothing to run: include a case in the suite or choose another dataset",
}

// withoutSuiteCases drops the cases a suite leaves out. It answers the cases
// that remain and the ids that were actually dropped.
func withoutSuiteCases(cases []DatasetCase, excluded []string) ([]DatasetCase, []string) {
	if len(excluded) == 0 {
		return cases, nil
	}
	left := make(map[string]bool, len(excluded))
	for _, id := range excluded {
		left[id] = true
	}
	kept := make([]DatasetCase, 0, len(cases))
	var dropped []string
	for _, testCase := range cases {
		if left[testCase.ID] {
			dropped = append(dropped, testCase.ID)
			continue
		}
		kept = append(kept, testCase)
	}
	return kept, dropped
}

// applyDimensionOverrides writes a suite's weight and target into the run's
// bindings. A dimension the run does not score is ignored (a suite is used with
// different selections). A target must lie on the dimension's scale. It answers
// the ids it applied, in binding order.
func applyDimensionOverrides(snapshot *RunSnapshot, overrides DimensionOverrides) ([]string, error) {
	var applied []string
	for index, binding := range snapshot.Bindings {
		override, ok := overrides[binding.DimensionID]
		if !ok {
			continue
		}
		dimension := snapshot.Dimensions[binding.DimensionID]
		if override.Weight != nil {
			binding.Weight = *override.Weight
		}
		if override.Target != nil && override.TargetOperator != nil {
			if *override.Target < dimension.ScaleMin || *override.Target > dimension.ScaleMax {
				return nil, apierr.BadRequest(fmt.Sprintf(
					"the suite's target for %s (%g) must lie on the dimension's scale, %g to %g",
					dimension.Name, *override.Target, dimension.ScaleMin, dimension.ScaleMax))
			}
			target := *override.Target
			binding.Target, binding.TargetOperator = &target, *override.TargetOperator
		}
		snapshot.Bindings[index] = binding
		applied = append(applied, binding.DimensionID)
	}
	return applied, nil
}
