package projectprovisioning

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

type recordingShredder struct {
	calls     []objectids.ProjectID
	destroyed int
	err       error
}

func (r *recordingShredder) ShredProject(_ context.Context, project objectids.ProjectID) (int, int, error) {
	r.calls = append(r.calls, project)
	return r.destroyed, r.destroyed, r.err
}

func (r *recordingShredder) FinishSettled(context.Context) (int64, error) { return 0, nil }

// A delete of a project without keys has no key step, and one with keys has it
// as the last step, after the engines (ADR-0063, issue 4522).
func TestTheKeyStepIsOnlyOnARowThatRecordedKeysAndIsLast(t *testing.T) {
	p := New(nil, nil, nil, WithProjectContent(&recordingContentPurger{}), WithKeyShredder(&recordingShredder{}))
	without := stepNames(p.cleanupSteps(&deletionCleanup{Apps: []string{AppVector}}))
	if slices.Contains(without, StepKeyShred) {
		t.Fatalf("a row with no keys has the step: %v", without)
	}
	with := stepNames(p.cleanupSteps(&deletionCleanup{Apps: []string{AppVector}, HadProjectKeys: true}))
	if with[len(with)-1] != StepKeyShred {
		t.Fatalf("the key step is not last: %v", with)
	}
	// A replica without a shredder still puts the step on the row: it cannot
	// complete over a key.
	bare := New(nil, nil, nil)
	if got := stepNames(bare.cleanupSteps(&deletionCleanup{HadProjectKeys: true})); got[len(got)-1] != StepKeyShred {
		t.Fatalf("a replica without a shredder drops the step: %v", got)
	}
}

func TestTheKeyStepWaitsForEveryOtherStep(t *testing.T) {
	shredder := &recordingShredder{destroyed: 1}
	p := New(nil, nil, nil, WithProjectContent(&recordingContentPurger{}), WithKeyShredder(shredder))
	project := objectids.ProjectIDFromTestNumber(3)
	cleanup := &deletionCleanup{HadProjectKeys: true, Done: map[string]bool{}}
	for _, step := range p.cleanupSteps(cleanup) {
		if step.name != StepKeyShred && step.name != StepProjectContent {
			cleanup.Done[step.name] = true
		}
	}
	step := keyShredStep()
	_, err := step.run(context.Background(), p, project, cleanup)
	var wait plannedWait
	if !errors.As(err, &wait) || wait.remaining <= 0 {
		t.Fatalf("with a step not done the key step is %v, want a planned wait", err)
	}
	if len(shredder.calls) != 0 {
		t.Fatal("the keys were destroyed while a step was not done")
	}

	cleanup.Done[StepProjectContent] = true
	note, err := step.run(context.Background(), p, project, cleanup)
	if err != nil || note == "" {
		t.Fatalf("every step done: note %q, err %v", note, err)
	}
	if len(shredder.calls) != 1 || shredder.calls[0] != project {
		t.Fatalf("shredder calls = %v", shredder.calls)
	}
}

func TestTheKeyStepWithoutAShredderStaysPending(t *testing.T) {
	p := New(nil, nil, nil)
	cleanup := &deletionCleanup{HadProjectKeys: true, Done: map[string]bool{}}
	for _, step := range p.cleanupSteps(cleanup) {
		cleanup.Done[step.name] = true
	}
	delete(cleanup.Done, StepKeyShred)
	_, err := keyShredStep().run(context.Background(), p, objectids.ProjectIDFromTestNumber(3), cleanup)
	var notWired notWiredError
	if !errors.As(err, &notWired) {
		t.Fatalf("err = %v, want notWiredError", err)
	}
}

func TestAFailedShredIsNamedByTheStep(t *testing.T) {
	cause := errors.New("the database is down")
	p := New(nil, nil, nil, WithKeyShredder(&recordingShredder{err: cause}))
	cleanup := &deletionCleanup{HadProjectKeys: true, Done: map[string]bool{}}
	for _, step := range p.cleanupSteps(cleanup) {
		cleanup.Done[step.name] = true
	}
	delete(cleanup.Done, StepKeyShred)
	step := keyShredStep()
	_, err := step.run(context.Background(), p, objectids.ProjectIDFromTestNumber(3), cleanup)
	if failure := step.failure(err); !errors.Is(failure, ErrKeysNotDestroyed) || !errors.Is(failure, cause) {
		t.Fatalf("failure = %v", failure)
	}
}

func TestAProjectHeldErrorIsErrProjectOnHold(t *testing.T) {
	err := error(&ProjectHeldError{HoldID: "h1"})
	if !errors.Is(err, ErrProjectOnHold) {
		t.Fatal("a held error is not ErrProjectOnHold")
	}
}
