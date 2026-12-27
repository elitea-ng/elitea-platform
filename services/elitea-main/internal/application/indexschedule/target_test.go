package indexschedule

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func emptyUser() objectids.UserID { return objectids.UserID{} }

// scheduledWithTarget is an executor whose toolkit has the given settings on
// top of its credential keys, and whose index stored the given target.
func scheduledWithTarget(t *testing.T, extra map[string]any, index ScheduledIndex) (*CurrentExecutor, *currentExecutorDependencies) {
	t.Helper()
	candidate := scheduledExecutorCandidate(emptyUser())
	executor, dependencies := validCurrentExecutor(t, candidate)
	for key, value := range extra {
		dependencies.toolkits.toolkit.Settings[key] = value
	}
	dependencies.inspector.index = index
	return executor, dependencies
}

func run(t *testing.T, executor *CurrentExecutor) ExecutionOutcome {
	t.Helper()
	candidate := scheduledExecutorCandidate(emptyUser())
	outcome, err := executor.ExecuteScheduled(context.Background(), candidate, time.Now(), "index-schedule-v1:target")
	if err != nil {
		t.Fatal(err)
	}
	return outcome
}

func TestAScheduledIndexWhoseTargetLeftTheListFailsTargetNotAllowed(t *testing.T) {
	cases := map[string]map[string]any{
		"the list holds other repositories": {
			"repository": "acme/other", "allowed_targets": []any{"acme/other"},
		},
		"the list cannot be read": {
			"repository": "acme/other", "allowed_targets": "acme/widgets",
		},
	}
	for name, settings := range cases {
		t.Run(name, func(t *testing.T) {
			index := validScheduledIndex()
			index.Target, index.Branch = "acme/widgets", "dev"
			executor, dependencies := scheduledWithTarget(t, settings, index)

			outcome := run(t, executor)

			if outcome.Disposition != ExecutionInitializationFailed ||
				!strings.HasPrefix(outcome.SafeReason, "target_not_allowed") {
				t.Fatalf("outcome=%+v, want an initialization failure target_not_allowed", outcome)
			}
			if strings.Contains(outcome.SafeReason, "acme") {
				t.Fatalf("the reason names the target: %q", outcome.SafeReason)
			}
			if dependencies.inputs.calls != 0 || dependencies.start.calls != 0 {
				t.Fatalf("the run was prepared or started: inputs=%d start=%d",
					dependencies.inputs.calls, dependencies.start.calls)
			}
		})
	}
}

func TestAScheduledRunReadsTheTargetItsIndexStored(t *testing.T) {
	index := validScheduledIndex()
	index.Target, index.Branch = "acme/widgets", "dev"
	// The owner has since pointed the toolkit at another repository; the list
	// still holds the stored one.
	executor, dependencies := scheduledWithTarget(t, map[string]any{
		"repository": "acme/other", "allowed_targets": []any{"acme/*"},
	}, index)

	outcome := run(t, executor)

	if outcome.Disposition != ExecutionAdmitted || dependencies.start.calls != 1 {
		t.Fatalf("outcome=%+v start calls=%d", outcome, dependencies.start.calls)
	}
	if got := dependencies.inputs.toolkit.Settings["repository"]; got != "acme/widgets" {
		t.Fatalf("the run was frozen with repository %v, want the stored one", got)
	}
	var parameters map[string]any
	if err := json.Unmarshal(dependencies.inputs.request.ToolParameters, &parameters); err != nil {
		t.Fatal(err)
	}
	if parameters["branch"] != "dev" || parameters["index_name"] != "docs" {
		t.Fatalf("parameters=%v, want the stored branch beside the index's own", parameters)
	}
	// The toolkit's own settings are not changed by a run.
	if got := dependencies.toolkits.toolkit.Settings["repository"]; got != "acme/other" {
		t.Fatalf("the toolkit's own repository became %v", got)
	}
}

func TestAScheduledRunKeepsABranchTheIndexDataNames(t *testing.T) {
	index := validScheduledIndex()
	index.Configuration = map[string]any{"index_name": "docs", "branch": "release"}
	index.Target, index.Branch = "acme/widgets", "dev"
	executor, dependencies := scheduledWithTarget(t, map[string]any{"repository": "acme/widgets"}, index)

	run(t, executor)

	var parameters map[string]any
	if err := json.Unmarshal(dependencies.inputs.request.ToolParameters, &parameters); err != nil {
		t.Fatal(err)
	}
	if parameters["branch"] != "release" {
		t.Fatalf("branch=%v, want the one the arguments name", parameters["branch"])
	}
}

func TestAnIndexThatStoredNoTargetRunsAsItDid(t *testing.T) {
	executor, dependencies := scheduledWithTarget(t, map[string]any{
		"repository": "acme/other", "allowed_targets": []any{"acme/other"},
	}, validScheduledIndex())

	outcome := run(t, executor)

	if outcome.Disposition != ExecutionAdmitted {
		t.Fatalf("outcome=%+v", outcome)
	}
	if got := dependencies.inputs.toolkit.Settings["repository"]; got != "acme/other" {
		t.Fatalf("repository=%v, want the toolkit's own", got)
	}
}
