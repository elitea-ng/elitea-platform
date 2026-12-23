package profile

// Boot reconcile of the stored mode (ADR-0039 Amendment 2, A2.4).
//
// With the flag on, boot reads the stored state and the three optional
// variables and decides, by the five rules of A2.4, whether the stored mode
// and revision stand or the configuration changes them. The decision is a
// pure function (PlanBoot) so every case of the rules is a table test; the
// store applies the plan in one transaction (ApplyBoot).
//
// The rules, in order:
//
//  1. No state row.
//     - A deployment that never ran governed (no governed pin, no history
//     row) seeds the mode from the mode variable when set, otherwise
//     Enforce. The seed stores the variable's generation, so the next
//     restart with the same value changes nothing.
//     - A deployment with governed pins or history rows seeds Enforce, and
//     the variable's mode applies only when the generation is set and
//     greater than the highest generation recorded in history (0 with no
//     history). A lost row, or an upgrade with a leftover MODE=audit, can
//     therefore never boot below Enforce without a raised generation.
//  2. A state row exists. The stored mode and revision stand, unless the
//     generation is set and greater than the stored one: then the mode
//     variable (when set) and the revision variable apply as a change with
//     source boot and no second person. An older generation, as on a pod of
//     a rolling deploy, changes nothing.
//  3. The lock blocks API changes only. It does not appear here: boot
//     changes follow rules 1 and 2 whatever the lock says.
//  4. A variable that differs from the stored value and is not applied is
//     never silent: the plan lists it, boot logs it, and the state read
//     shows it.
//  5. Validation of the revision runs in Boot, in every mode.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
)

// BootChangeNote is the change note of every change boot applies.
const BootChangeNote = "boot configuration"

// BootStep is one history row boot writes.
type BootStep struct {
	// FromMode and FromRevisionID are empty for the seed row.
	FromMode       Mode
	FromRevisionID string
	ToMode         Mode
	ToRevisionID   string
	// BootGeneration is the generation the step records.
	BootGeneration int64
}

// Seed reports whether the step is the first row of a deployment.
func (s BootStep) Seed() bool { return s.FromMode == "" }

// Weakens reports whether the step lowers the mode.
func (s BootStep) Weakens() bool { return !s.Seed() && s.FromMode.Weaker(s.ToMode) }

// IgnoredVariable is a boot variable that differs from the stored value and
// was not applied (rule 4).
type IgnoredVariable struct {
	// Name is the environment variable.
	Name string
	// Configured is the variable's value and Stored the stored one.
	Configured string
	Stored     string
	// ConfiguredGeneration is the generation variable, StoredGeneration the
	// stored one (or the highest in history, where there is no row).
	ConfiguredGeneration int64
	StoredGeneration     int64
}

// BootFacts is what the plan reads.
type BootFacts struct {
	// State is nil when no row is stored.
	State *ModeState
	// AnyGovernedPin and AnyHistory are the first-boot probes.
	AnyGovernedPin bool
	AnyHistory     bool
	// MaxHistoryGeneration is the highest generation any history row records.
	MaxHistoryGeneration int64
}

// BootPlan is what boot does about the state.
type BootPlan struct {
	// ExpectedVersion is the version of the row the plan was made from; 0
	// when there was none. The store refuses a plan whose row moved.
	ExpectedVersion int64
	// Steps are the history rows to write, in order; the last one is the new
	// state. Empty when nothing changes.
	Steps []BootStep
	// Generation is the generation the state row stores after the plan.
	Generation int64
	// Ignored are the variables not applied.
	Ignored []IgnoredVariable
}

// Changes reports whether the plan writes anything.
func (p BootPlan) Changes() bool { return len(p.Steps) > 0 }

// PlanBoot applies rules 1, 2 and 4 of A2.4. revisionID is the revision this
// process boots with, the variable's value.
func PlanBoot(cfg Config, revisionID string, facts BootFacts) BootPlan {
	if facts.State == nil {
		return planFirstBoot(cfg, revisionID, facts)
	}
	state := *facts.State
	plan := BootPlan{ExpectedVersion: state.Version, Generation: state.BootGeneration}
	raised := cfg.BootGenerationSet && cfg.BootGeneration > state.BootGeneration
	if raised {
		target := state.Mode
		if cfg.BootMode != "" {
			target = cfg.BootMode
		}
		plan.Steps = []BootStep{{
			FromMode: state.Mode, FromRevisionID: state.PolicyRevisionID,
			ToMode: target, ToRevisionID: revisionID, BootGeneration: cfg.BootGeneration,
		}}
		plan.Generation = cfg.BootGeneration
		return plan
	}
	plan.Ignored = ignored(cfg, revisionID, state.Mode, state.PolicyRevisionID, state.BootGeneration)
	return plan
}

func planFirstBoot(cfg Config, revisionID string, facts BootFacts) BootPlan {
	plan := BootPlan{Generation: cfg.BootGeneration}
	governedBefore := facts.AnyGovernedPin || facts.AnyHistory
	if !governedBefore {
		mode := cfg.BootMode
		if mode == "" {
			mode = ModeEnforce
		}
		plan.Steps = []BootStep{{ToMode: mode, ToRevisionID: revisionID, BootGeneration: cfg.BootGeneration}}
		return plan
	}
	// Governed before: Enforce, and a lower mode only with a raised generation.
	plan.Steps = []BootStep{{ToMode: ModeEnforce, ToRevisionID: revisionID, BootGeneration: cfg.BootGeneration}}
	if cfg.BootMode != "" && cfg.BootMode != ModeEnforce {
		if cfg.BootGenerationSet && cfg.BootGeneration > facts.MaxHistoryGeneration {
			plan.Steps = append(plan.Steps, BootStep{
				FromMode: ModeEnforce, FromRevisionID: revisionID,
				ToMode: cfg.BootMode, ToRevisionID: revisionID, BootGeneration: cfg.BootGeneration,
			})
		} else {
			plan.Ignored = []IgnoredVariable{{
				Name: EnvMode, Configured: string(cfg.BootMode), Stored: string(ModeEnforce),
				ConfiguredGeneration: cfg.BootGeneration, StoredGeneration: facts.MaxHistoryGeneration,
			}}
		}
	}
	return plan
}

// ignored lists the variables that differ from the stored values (rule 4).
func ignored(cfg Config, revisionID string, storedMode Mode, storedRevision string, storedGeneration int64) []IgnoredVariable {
	var out []IgnoredVariable
	if cfg.BootMode != "" && cfg.BootMode != storedMode {
		out = append(out, IgnoredVariable{
			Name: EnvMode, Configured: string(cfg.BootMode), Stored: string(storedMode),
			ConfiguredGeneration: cfg.BootGeneration, StoredGeneration: storedGeneration,
		})
	}
	if revisionID != "" && revisionID != storedRevision {
		out = append(out, IgnoredVariable{
			Name: EnvPolicyRevision, Configured: revisionID, Stored: storedRevision,
			ConfiguredGeneration: cfg.BootGeneration, StoredGeneration: storedGeneration,
		})
	}
	return out
}

// ErrModeStateMoved is a plan whose state row changed since it was made, as
// when two replicas boot together. Reconcile reads and plans again.
var ErrModeStateMoved = errors.New("credential governance mode state moved")

// ModeBootStore is the database side of the reconcile.
type ModeBootStore interface {
	ModeSource
	// ModeHistory answers whether any history row exists and the highest
	// generation they record.
	ModeHistory(ctx context.Context) (anyRow bool, maxGeneration int64, err error)
	// ApplyBoot writes plan in one transaction, with the audit event of each
	// step, and answers the state after it. ErrModeStateMoved when the row
	// is not at plan.ExpectedVersion.
	ApplyBoot(ctx context.Context, plan BootPlan) (ModeState, error)
}

// ModeBoot is the result of the reconcile: the stored state after boot and
// what was ignored. The console reads it as ignored_boot_variables.
type ModeBoot struct {
	State   ModeState
	Ignored []IgnoredVariable
	// Lock is the mode lock variable.
	Lock bool
}

const reconcileAttempts = 3

// ReconcileMode runs the boot rules against the store. It is called with the
// flag on only, after Boot validated the revision. An error refuses boot.
func ReconcileMode(ctx context.Context, cfg Config, revisionID string, store ModeBootStore, probe GovernedPinProbe, logger *slog.Logger) (ModeBoot, error) {
	if !cfg.Enabled {
		return ModeBoot{}, errors.New("credential governance mode reconcile needs the flag on")
	}
	if store == nil || probe == nil {
		return ModeBoot{}, fmt.Errorf("%w: mode store and governed pin probe are required", ErrBootRefused)
	}
	if logger == nil {
		logger = slog.Default()
	}
	for range reconcileAttempts {
		facts, err := readBootFacts(ctx, store, probe)
		if err != nil {
			return ModeBoot{}, fmt.Errorf("%w: read the credential governance mode: %w", ErrBootRefused, err)
		}
		plan := PlanBoot(cfg, revisionID, facts)
		state, err := applyPlan(ctx, store, plan, facts)
		if errors.Is(err, ErrModeStateMoved) {
			continue
		}
		if err != nil {
			return ModeBoot{}, fmt.Errorf("%w: apply the credential governance mode: %w", ErrBootRefused, err)
		}
		logPlan(logger, plan, state)
		return ModeBoot{State: state, Ignored: plan.Ignored, Lock: cfg.ModeLock}, nil
	}
	return ModeBoot{}, fmt.Errorf("%w: the credential governance mode state kept moving", ErrBootRefused)
}

func readBootFacts(ctx context.Context, store ModeBootStore, probe GovernedPinProbe) (BootFacts, error) {
	var facts BootFacts
	state, err := store.ReadModeState(ctx)
	switch {
	case errors.Is(err, ErrNoModeState):
	case err != nil:
		return BootFacts{}, err
	default:
		if _, err := ParseMode(string(state.Mode)); err != nil {
			// A row this release cannot read is a lost row, not a lower mode:
			// the plan seeds Enforce again only through the first-boot rules.
			return BootFacts{}, err
		}
		facts.State = &state
	}
	if facts.AnyHistory, facts.MaxHistoryGeneration, err = store.ModeHistory(ctx); err != nil {
		return BootFacts{}, err
	}
	if facts.State == nil {
		if facts.AnyGovernedPin, err = probe.AnyGovernedPin(ctx); err != nil {
			return BootFacts{}, err
		}
	}
	return facts, nil
}

func applyPlan(ctx context.Context, store ModeBootStore, plan BootPlan, facts BootFacts) (ModeState, error) {
	if plan.Changes() {
		return store.ApplyBoot(ctx, plan)
	}
	if facts.State == nil {
		return ModeState{}, errors.New("credential governance mode plan has no state and no step")
	}
	return *facts.State, nil
}

func logPlan(logger *slog.Logger, plan BootPlan, state ModeState) {
	for _, step := range plan.Steps {
		attrs := []any{
			"to_mode", string(step.ToMode), "to_revision", step.ToRevisionID,
			"boot_generation", step.BootGeneration, "seed", step.Seed(),
		}
		if !step.Seed() {
			attrs = append(attrs, "from_mode", string(step.FromMode), "from_revision", step.FromRevisionID)
		}
		if step.Weakens() {
			logger.Warn("credential governance mode lowered by the boot configuration", attrs...)
			continue
		}
		logger.Info("credential governance mode set by the boot configuration", attrs...)
	}
	for _, variable := range plan.Ignored {
		logger.Warn("credential_governance_boot_variable_ignored",
			"variable", variable.Name, "configured", variable.Configured, "stored", variable.Stored,
			"configured_generation", variable.ConfiguredGeneration, "stored_generation", variable.StoredGeneration)
	}
	logger.Info("credential governance mode resolved",
		"mode", string(state.Mode), "version", state.Version, "boot_generation", state.BootGeneration)
}
