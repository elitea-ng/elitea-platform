package plans

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/slots"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
)

// StepResult is what a step's function answers when it committed.
type StepResult struct {
	// ID is what the step created or changed ("" when it names none). It goes
	// on the receipt and in the answer of the apply, so it is an identifier
	// and never a secret.
	ID string
}

// Kind is one kind of plan step: a registered operation that a plan tool can
// put in a plan. The plan stores its name and its input, never its code.
type Kind struct {
	Name string
	// State answers the hash of the state the step's preconditions rest on: for
	// a step that changes a row, that row's current values; for a step that
	// creates something, the names that must still be free and the parents that
	// must still exist (ADR-0064 section 5, "The state hash"). It is called when
	// the plan is made, before the apply and again just before the step. It must
	// read, never write, and the hash must hold no secret.
	State func(ctx context.Context, params json.RawMessage) (string, error)
	// Classify answers the classifier input the step's entries are split by
	// (adminaccess.ClassifierInput), the same function the REST handler uses. Nil
	// for a step whose entries are not split.
	Classify func(params json.RawMessage) adminaccess.ClassifierInput
	// Run does the step, in process, as the person. It runs inside the step
	// runner, so the admission gates and the audit row are already decided. An
	// error it returns is never shown or stored: the plan records the registered
	// code the error carries (faults.Error), or the generic one.
	Run func(ctx context.Context, facts steprunner.Facts, params json.RawMessage) (StepResult, error)
	// Slot is the credential slot of a step that needs a secret, nil for none. A
	// kind with one has RunSlot in place of Run: the step gets the value opened,
	// and stores it with the sealer that the console route of the setting uses, in
	// the transaction of the change. value is nil for a step made without a slot
	// (StepSpec.Slot).
	Slot    *Slot
	RunSlot func(ctx context.Context, facts steprunner.Facts, params json.RawMessage, value *slots.Value) (StepResult, error)
	// Project answers the project the step touches (the zero id for none), for the audit
	// row of the step: the row of the REST route carries it, and the trail's
	// project filter must find the plan's. A kind whose routes take a project
	// must set it.
	Project func(params json.RawMessage) objectids.ProjectID
}

func (k Kind) validate() error {
	switch {
	case k.Name == "" || len(k.Name) > 64:
		return fmt.Errorf("a plan step kind has a name of 1 to 64 characters")
	case k.State == nil:
		return fmt.Errorf("plan step kind %q has no state hash", k.Name)
	case k.Slot == nil && (k.Run == nil || k.RunSlot != nil), k.Slot != nil && (k.Run != nil || k.RunSlot == nil):
		return fmt.Errorf("plan step kind %q has no function, or not the one its slot needs", k.Name)
	}
	if k.Slot != nil {
		if err := k.Slot.validate(); err != nil {
			return fmt.Errorf("plan step kind %q: %w", k.Name, err)
		}
	}
	return nil
}

// Kinds is the set of step kinds a deployment's plan tools use.
type Kinds struct{ byName map[string]Kind }

// NewKinds builds the set. A kind that leaves out what the store relies on, and
// a name used twice, are refused.
func NewKinds(kinds ...Kind) (*Kinds, error) {
	set := &Kinds{byName: map[string]Kind{}}
	for _, kind := range kinds {
		if err := kind.validate(); err != nil {
			return nil, err
		}
		if _, twice := set.byName[kind.Name]; twice {
			return nil, fmt.Errorf("plan step kind %q is registered twice", kind.Name)
		}
		set.byName[kind.Name] = kind
	}
	return set, nil
}

func (k *Kinds) lookup(name string) (Kind, bool) {
	if k == nil {
		return Kind{}, false
	}
	kind, ok := k.byName[name]
	return kind, ok
}
