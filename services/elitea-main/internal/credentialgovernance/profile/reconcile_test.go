package profile

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
)

func cfgOf(mode Mode, generation int64, set bool) Config {
	return Config{Enabled: true, ActivePolicyRevisionID: "r1", BootMode: mode, BootGeneration: generation, BootGenerationSet: set}
}

func stateOf(mode Mode, revision string, version, generation int64) *ModeState {
	return &ModeState{Mode: mode, PolicyRevisionID: revision, Version: version, BootGeneration: generation}
}

func lastStep(t *testing.T, plan BootPlan) BootStep {
	t.Helper()
	if len(plan.Steps) == 0 {
		t.Fatal("the plan has no step")
	}
	return plan.Steps[len(plan.Steps)-1]
}

// Rule 1: no state row.
func TestPlanBootFirstBoot(t *testing.T) {
	type want struct {
		steps   []Mode // the target mode of each step
		ignored int
		stored  int64
	}
	cases := []struct {
		name  string
		cfg   Config
		facts BootFacts
		want  want
	}{
		{"never governed, no variable: enforce", cfgOf("", 0, false), BootFacts{}, want{steps: []Mode{ModeEnforce}}},
		{"never governed, MODE=audit: audit", cfgOf(ModeAudit, 0, false), BootFacts{}, want{steps: []Mode{ModeAudit}}},
		{"never governed, MODE=off with generation: off, generation stored", cfgOf(ModeOff, 4, true), BootFacts{}, want{steps: []Mode{ModeOff}, stored: 4}},
		{"never governed, MODE=enforce", cfgOf(ModeEnforce, 0, false), BootFacts{}, want{steps: []Mode{ModeEnforce}}},
		{"governed pins, no variable: enforce", cfgOf("", 0, false), BootFacts{AnyGovernedPin: true}, want{steps: []Mode{ModeEnforce}}},
		{"governed pins, leftover MODE=audit, generation unset: enforce, ignored", cfgOf(ModeAudit, 0, false), BootFacts{AnyGovernedPin: true}, want{steps: []Mode{ModeEnforce}, ignored: 1}},
		{"governed pins, MODE=audit, generation 0 set: enforce, ignored", cfgOf(ModeAudit, 0, true), BootFacts{AnyGovernedPin: true}, want{steps: []Mode{ModeEnforce}, ignored: 1}},
		{"governed pins, MODE=audit, generation 1 > no history: audit applies", cfgOf(ModeAudit, 1, true), BootFacts{AnyGovernedPin: true}, want{steps: []Mode{ModeEnforce, ModeAudit}, stored: 1}},
		{"history, MODE=off, generation equal to history: ignored", cfgOf(ModeOff, 3, true), BootFacts{AnyHistory: true, MaxHistoryGeneration: 3}, want{steps: []Mode{ModeEnforce}, ignored: 1, stored: 3}},
		{"history, MODE=off, generation lower than history: ignored", cfgOf(ModeOff, 2, true), BootFacts{AnyHistory: true, MaxHistoryGeneration: 3}, want{steps: []Mode{ModeEnforce}, ignored: 1, stored: 2}},
		{"history, MODE=off, generation higher than history: applies", cfgOf(ModeOff, 4, true), BootFacts{AnyHistory: true, MaxHistoryGeneration: 3}, want{steps: []Mode{ModeEnforce, ModeOff}, stored: 4}},
		{"history, MODE=enforce, generation unset: enforce, nothing ignored", cfgOf(ModeEnforce, 0, false), BootFacts{AnyHistory: true, MaxHistoryGeneration: 3}, want{steps: []Mode{ModeEnforce}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan := PlanBoot(tc.cfg, "r1", tc.facts)
			if plan.ExpectedVersion != 0 {
				t.Fatalf("expected version = %d, want 0", plan.ExpectedVersion)
			}
			var got []Mode
			for _, step := range plan.Steps {
				got = append(got, step.ToMode)
			}
			if len(got) != len(tc.want.steps) {
				t.Fatalf("steps = %v, want %v", got, tc.want.steps)
			}
			for i := range got {
				if got[i] != tc.want.steps[i] {
					t.Fatalf("steps = %v, want %v", got, tc.want.steps)
				}
			}
			if len(plan.Ignored) != tc.want.ignored {
				t.Fatalf("ignored = %+v, want %d", plan.Ignored, tc.want.ignored)
			}
			if plan.Generation != tc.want.stored {
				t.Fatalf("stored generation = %d, want %d", plan.Generation, tc.want.stored)
			}
			if !plan.Steps[0].Seed() {
				t.Fatal("the first step of a first boot is the seed")
			}
			for _, step := range plan.Steps {
				if step.ToRevisionID != "r1" {
					t.Fatalf("step revision = %q", step.ToRevisionID)
				}
			}
		})
	}
}

// A lowering of a deployment that ran governed is a change from Enforce, with
// the weakening flag a later story signals.
func TestPlanBootGovernedHistoryLoweringIsAWeakeningStep(t *testing.T) {
	plan := PlanBoot(cfgOf(ModeAudit, 1, true), "r1", BootFacts{AnyGovernedPin: true})
	if len(plan.Steps) != 2 || plan.Steps[0].Weakens() || !plan.Steps[1].Weakens() {
		t.Fatalf("steps = %+v", plan.Steps)
	}
}

// Rule 2: a row exists.
func TestPlanBootWithAStateRow(t *testing.T) {
	cases := []struct {
		name        string
		cfg         Config
		state       *ModeState
		wantApplied bool
		wantMode    Mode
		wantIgnored []string
		wantStored  int64
	}{
		{"no variables: stands", cfgOf("", 0, false), stateOf(ModeAudit, "r1", 2, 5), false, "", nil, 5},
		{"equal generation: stands, differing mode ignored", cfgOf(ModeOff, 5, true), stateOf(ModeAudit, "r1", 2, 5), false, "", []string{EnvMode}, 5},
		{"lower generation (old pod): stands, ignored", cfgOf(ModeEnforce, 4, true), stateOf(ModeAudit, "r1", 2, 5), false, "", []string{EnvMode}, 5},
		{"generation unset: stands, ignored", cfgOf(ModeEnforce, 0, false), stateOf(ModeAudit, "r1", 2, 5), false, "", []string{EnvMode}, 5},
		{"same mode: nothing ignored", cfgOf(ModeAudit, 0, false), stateOf(ModeAudit, "r1", 2, 5), false, "", nil, 5},
		{"revision differs, generation not raised: ignored", cfgOf("", 5, true), stateOf(ModeAudit, "r0", 2, 5), false, "", []string{EnvPolicyRevision}, 5},
		{"higher generation, MODE=enforce: applies", cfgOf(ModeEnforce, 6, true), stateOf(ModeAudit, "r1", 2, 5), true, ModeEnforce, nil, 6},
		{"higher generation, MODE=off: applies (lowering)", cfgOf(ModeOff, 6, true), stateOf(ModeEnforce, "r1", 2, 5), true, ModeOff, nil, 6},
		{"higher generation, no MODE: mode stands, revision applies", cfgOf("", 6, true), stateOf(ModeAudit, "r0", 2, 5), true, ModeAudit, nil, 6},
		{"higher generation, nothing differs: still recorded", cfgOf("", 6, true), stateOf(ModeAudit, "r1", 2, 5), true, ModeAudit, nil, 6},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan := PlanBoot(tc.cfg, "r1", BootFacts{State: tc.state, AnyHistory: true, MaxHistoryGeneration: 5})
			if plan.ExpectedVersion != tc.state.Version {
				t.Fatalf("expected version = %d", plan.ExpectedVersion)
			}
			if plan.Changes() != tc.wantApplied {
				t.Fatalf("changes = %v, want %v", plan.Changes(), tc.wantApplied)
			}
			if tc.wantApplied {
				step := lastStep(t, plan)
				if step.ToMode != tc.wantMode || step.Seed() || step.ToRevisionID != "r1" || step.BootGeneration != tc.cfg.BootGeneration {
					t.Fatalf("step = %+v", step)
				}
			}
			if plan.Generation != tc.wantStored {
				t.Fatalf("stored generation = %d, want %d", plan.Generation, tc.wantStored)
			}
			var names []string
			for _, ignored := range plan.Ignored {
				names = append(names, ignored.Name)
			}
			if len(names) != len(tc.wantIgnored) || (len(names) == 1 && names[0] != tc.wantIgnored[0]) {
				t.Fatalf("ignored = %v, want %v", names, tc.wantIgnored)
			}
		})
	}
}

// memoryModeStore emulates the store's guarantees for ReconcileMode: one row,
// a plan applies only to the version it was made from, history counts.
type memoryModeStore struct {
	state      *ModeState
	history    int
	maxGen     int64
	pins       bool
	applied    []BootPlan
	moveBefore int // moves the row once, before the first ApplyBoot
	readErr    error
}

func (m *memoryModeStore) ReadModeState(context.Context) (ModeState, error) {
	if m.readErr != nil {
		return ModeState{}, m.readErr
	}
	if m.state == nil {
		return ModeState{}, ErrNoModeState
	}
	return *m.state, nil
}

func (m *memoryModeStore) ModeHistory(context.Context) (bool, int64, error) {
	return m.history > 0, m.maxGen, nil
}

func (m *memoryModeStore) AnyGovernedPin(context.Context) (bool, error) { return m.pins, nil }

func (m *memoryModeStore) ApplyBoot(_ context.Context, plan BootPlan) (ModeState, error) {
	if m.moveBefore > 0 {
		m.moveBefore--
		if m.state == nil {
			m.state = &ModeState{Mode: ModeEnforce, PolicyRevisionID: "r1", Version: 1}
		} else {
			m.state.Version++
		}
	}
	var version int64
	if m.state != nil {
		version = m.state.Version
	}
	if version != plan.ExpectedVersion {
		return ModeState{}, ErrModeStateMoved
	}
	m.applied = append(m.applied, plan)
	last := plan.Steps[len(plan.Steps)-1]
	m.history += len(plan.Steps)
	for _, step := range plan.Steps {
		m.maxGen = max(m.maxGen, step.BootGeneration)
	}
	m.state = &ModeState{Mode: last.ToMode, PolicyRevisionID: last.ToRevisionID, Version: version + 1, BootGeneration: plan.Generation}
	return *m.state, nil
}

func reconcile(t *testing.T, cfg Config, store *memoryModeStore) (ModeBoot, error) {
	t.Helper()
	return ReconcileMode(context.Background(), cfg, "r1", store, store, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

// The seed stores the variable's generation, so a restart with the same
// values changes nothing.
func TestReconcileRestartWithTheSameValuesChangesNothing(t *testing.T) {
	store := &memoryModeStore{}
	cfg := cfgOf(ModeAudit, 2, true)
	first, err := reconcile(t, cfg, store)
	if err != nil || first.State.Mode != ModeAudit || first.State.BootGeneration != 2 {
		t.Fatalf("first boot: %+v err=%v", first, err)
	}
	second, err := reconcile(t, cfg, store)
	if err != nil || len(store.applied) != 1 || second.State != first.State || len(second.Ignored) != 0 {
		t.Fatalf("second boot: %+v err=%v applied=%d", second, err, len(store.applied))
	}
}

// A pod of a rolling deploy that still has an older generation changes
// nothing and cannot put an old mode back.
func TestReconcileOldPodChangesNothing(t *testing.T) {
	store := &memoryModeStore{}
	newPod := cfgOf(ModeAudit, 2, true)
	if _, err := reconcile(t, newPod, store); err != nil {
		t.Fatal(err)
	}
	// An operator raises the generation and lowers the mode to Off.
	if got, err := reconcile(t, cfgOf(ModeOff, 3, true), store); err != nil || got.State.Mode != ModeOff {
		t.Fatalf("raise: %+v err=%v", got, err)
	}
	// The old pod restarts late with MODE=audit and generation 2.
	old, err := reconcile(t, cfgOf(ModeAudit, 2, true), store)
	if err != nil || old.State.Mode != ModeOff || len(old.Ignored) != 1 || len(store.applied) != 2 {
		t.Fatalf("old pod: %+v err=%v applied=%d", old, err, len(store.applied))
	}
}

// A lost row of a deployment that ran governed never boots below Enforce
// without a raised generation.
func TestReconcileLostRowBootsEnforce(t *testing.T) {
	store := &memoryModeStore{history: 2, maxGen: 3}
	got, err := reconcile(t, cfgOf(ModeOff, 3, true), store)
	if err != nil || got.State.Mode != ModeEnforce || len(got.Ignored) != 1 {
		t.Fatalf("lost row: %+v err=%v", got, err)
	}
}

// Two replicas that boot together: the loser of the race plans again.
func TestReconcileRetriesWhenTheRowMoved(t *testing.T) {
	store := &memoryModeStore{moveBefore: 1}
	got, err := reconcile(t, cfgOf(ModeAudit, 0, false), store)
	if err != nil {
		t.Fatal(err)
	}
	// The other replica seeded Enforce first; this one saw a row and, with no
	// raised generation, left it alone.
	if got.State.Mode != ModeEnforce || len(store.applied) != 0 || len(got.Ignored) != 1 {
		t.Fatalf("got %+v applied=%d", got, len(store.applied))
	}
	always := &memoryModeStore{moveBefore: 10, state: stateOf(ModeAudit, "r1", 1, 1)}
	if _, err := reconcile(t, cfgOf(ModeOff, 2, true), always); !errors.Is(err, ErrBootRefused) {
		t.Fatalf("a state that keeps moving must refuse boot: %v", err)
	}
}

func TestReconcileRefusesBootOnAStoreFault(t *testing.T) {
	store := &memoryModeStore{readErr: errors.New("db down")}
	if _, err := reconcile(t, cfgOf("", 0, false), store); !errors.Is(err, ErrBootRefused) {
		t.Fatalf("err = %v, want ErrBootRefused", err)
	}
	// A stored value this release cannot read is not a lower mode: boot refuses.
	store = &memoryModeStore{state: &ModeState{Mode: Mode("weird"), PolicyRevisionID: "r1", Version: 1}}
	if _, err := reconcile(t, cfgOf("", 0, false), store); !errors.Is(err, ErrBootRefused) {
		t.Fatalf("unknown stored mode: err = %v", err)
	}
	if _, err := ReconcileMode(context.Background(), Config{}, "r1", store, store, nil); err == nil {
		t.Fatal("the reconcile needs the flag on")
	}
}
