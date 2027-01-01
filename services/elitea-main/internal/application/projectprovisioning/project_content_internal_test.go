package projectprovisioning

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

type recordingContentPurger struct {
	projects []objectids.ProjectID
	err      error
}

func (r *recordingContentPurger) PurgeProjectContent(_ context.Context, project objectids.ProjectID) error {
	r.projects = append(r.projects, project)
	return r.err
}

// The content step exists only where an object store is composed, and it comes
// after the base steps, so their places do not change (#4516).
func TestCleanupStepsHaveTheContentStepOnlyWithAPurger(t *testing.T) {
	without := New(nil, nil, nil)
	if names := stepNames(without.cleanupSteps(nil)); !slices.Equal(names, stepNames(cleanupSteps())) {
		t.Fatalf("without a purger the steps are %v", names)
	}
	with := New(nil, nil, nil, WithProjectContent(&recordingContentPurger{}))
	want := append(stepNames(cleanupSteps()), StepProjectContent)
	if got := stepNames(with.cleanupSteps(nil)); !slices.Equal(got, want) {
		t.Fatalf("with a purger the steps are %v, want %v", got, want)
	}
	if got := stepNames(with.cleanupSteps(&deletionCleanup{})); !slices.Equal(got, want) {
		t.Fatalf("with a journal row the steps are %v, want %v", got, want)
	}
}

func TestProjectContentStepPurgesTheProjectAndNamesItsFailure(t *testing.T) {
	purger := &recordingContentPurger{}
	p := New(nil, nil, nil, WithProjectContent(purger))
	project := objectids.ProjectIDFromTestNumber(7)
	step := projectContentStep()
	if _, err := step.run(context.Background(), p, project, &deletionCleanup{}); err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(purger.projects) != 1 || purger.projects[0] != project {
		t.Fatalf("purged %v, want only %v", purger.projects, project)
	}
	cause := errors.New("store down")
	purger.err = cause
	_, err := step.run(context.Background(), p, project, &deletionCleanup{})
	failure := step.failure(err)
	if !errors.Is(failure, ErrProjectContentNotRemoved) || !errors.Is(failure, cause) {
		t.Fatalf("a failed purge is %v, want ErrProjectContentNotRemoved wrapping the cause", failure)
	}
}
