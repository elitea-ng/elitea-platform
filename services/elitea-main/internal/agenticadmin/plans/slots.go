package plans

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/slots"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// The credential slots of a plan (ADR-0064 section 6; story M1.4, issue 3824).
//
// A step that needs a secret has a slot, and its plan waits in `pending_slots`
// until the person filled every one. Only their browser session fills a slot, and
// the gates of the step decide: whoever may do the step may give its secret,
// with no permission of the vault. What the plan records is the fingerprint. It is
// part of the digest a confirmation is about, so a slot that changes voids the
// confirmation.

// Slot is the credential slot of a step kind.
type Slot struct {
	// Sealer is the setting the value is for (slots.Sealer*). The value is bound
	// to it, and RunSlot stores it with that setting's own sealer.
	Sealer string
	// Label names the value on the page, for example "API key".
	Label string
	// Reference is the rule for a secret that is in the vault already. Nil takes
	// none, as the console route of a setting that takes no reference.
	Reference *ReferenceRule
}

// ReferenceRule decides about a reference to an existing secret, as the console
// route of the setting does.
type ReferenceRule struct {
	// Exists reports whether the vault that the sealer uses has the name.
	Exists func(ctx context.Context, name string) (bool, error)
	// CreatedFor reports whether the secret was created for the provider or the
	// setting that the step changes.
	CreatedFor func(ctx context.Context, params json.RawMessage, name string) (bool, error)
	// ReadPermission is the vault's own read permission. Any other secret needs
	// it.
	ReadPermission string
}

func (s *Slot) validate() error {
	switch {
	case !slots.KnownSealer(s.Sealer):
		return errors.New("a slot names a known sealer")
	case s.Label == "" || len(s.Label) > 100:
		return errors.New("a slot has a label of 1 to 100 characters")
	case s.Reference != nil && (s.Reference.Exists == nil || s.Reference.CreatedFor == nil || s.Reference.ReadPermission == ""):
		return errors.New("a slot that takes a reference says whether it exists, whom it was created for and the read permission")
	}
	return nil
}

// SlotInfo is what the record of a step says about its slot.
type SlotInfo struct {
	Sealer string `json:"sealer"`
	Label  string `json:"label"`
	// TakesReference: the page offers the name of a secret of the vault.
	TakesReference bool `json:"takes_reference,omitempty"`
}

// SlotState is a slot of an open plan.
type SlotState struct {
	Step           int
	Label          string
	TakesReference bool
	// URL is the page of the slot in the console.
	URL string
	// Filled, Reference, Fingerprint and ChangedAt are what waits in the slot.
	Filled      bool
	Reference   bool
	Fingerprint string
	ChangedAt   *time.Time
}

// The errors of a slot.
var (
	// ErrSlotsUnavailable: the deployment has no vault key to seal with.
	ErrSlotsUnavailable = errors.New("plans: no vault key to seal a credential with")
	// ErrSlotValue: the value is not one a slot takes.
	ErrSlotValue = errors.New("plans: the value cannot be stored")
	// ErrSlotReference: the reference is not accepted from this person for this
	// step. It does not say whether the secret exists.
	ErrSlotReference = errors.New("plans: the reference is not accepted")
)

func slotKey(step int) string { return strconv.Itoa(step) }

// slotStates are the slots of a plan in the order of its steps.
func slotStates(ctx context.Context, q querier, plan Plan) ([]SlotState, error) {
	var list []SlotState
	for _, step := range plan.Steps {
		if step.Slot != nil {
			list = append(list, SlotState{Step: step.Index, Label: step.Slot.Label, TakesReference: step.Slot.TakesReference})
		}
	}
	if len(list) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		SELECT step_index, is_reference, fingerprint, created_at FROM elitea_auth.admin_plan_slots
		 WHERE plan_id = $1 AND person_id = $2`, plan.ID, plan.PersonID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var state SlotState
		var at time.Time
		if err := rows.Scan(&state.Step, &state.Reference, &state.Fingerprint, &at); err != nil {
			return nil, err
		}
		for i := range list {
			if list[i].Step == state.Step {
				list[i].Filled, list[i].Reference, list[i].Fingerprint, list[i].ChangedAt = true, state.Reference, state.Fingerprint, &at
			}
		}
	}
	return list, rows.Err()
}

// OpenSlot is the first slot of the plan that is empty.
func (p Plan) OpenSlot() (SlotState, bool) {
	for _, slot := range p.Slots {
		if !slot.Filled {
			return slot, true
		}
	}
	return SlotState{}, false
}

func (p Plan) hasSlots() bool {
	return slices.ContainsFunc(p.Steps, func(step StepInfo) bool { return step.Slot != nil })
}

// slotOf is the open plan of the person and the slot of a step, after the gates
// of the step admitted the person. A step without a slot is not found. It does not
// ask for `writes_enabled`: a person may look at a slot and empty it with writes
// off, and FillSlot refuses.
func (s *Service) slotOf(ctx context.Context, person steprunner.Person, id string, step int, recent func() bool) (Plan, payload, Slot, error) {
	none := func(err error) (Plan, payload, Slot, error) { return Plan{}, payload{}, Slot{}, err }
	if !isConsole(person) {
		return none(ErrNotConfirmable)
	}
	plan, err := s.Show(ctx, person, id)
	if err != nil {
		return none(err)
	}
	if step < 0 || step >= len(plan.Steps) || plan.Steps[step].Slot == nil {
		return none(ErrNotFound)
	}
	switch plan.State {
	case StatePendingSlots, StateReady:
	case StateExpired:
		return none(ErrStale)
	case StateApplying:
		return none(ErrApplying)
	default:
		return none(ErrTerminal)
	}
	if s.cfg.Slots == nil {
		return none(ErrSlotsUnavailable)
	}
	inputs, err := loadPayload(ctx, s.cfg.Pool, plan.ID)
	if err != nil || step >= len(inputs) {
		return none(errors.Join(ErrStale, err))
	}
	person.ClientID = plan.ClientID
	runner, kind, ok := s.runnerStep(ApplyInput{Person: person, SignedInRecently: recent, Via: plan.via()}, plan, step, inputs[step])
	if !ok || kind.Slot == nil {
		return none(ErrStale)
	}
	// A value that waits changes nothing, so it needs no reason. The person gives
	// one with the confirmation or the apply.
	runner.Entries = slices.Clone(runner.Entries)
	for i := range runner.Entries {
		runner.Entries[i].Reason = false
	}
	runner.Ref.Op = steprunner.OpSlot
	if err := s.cfg.Runner.Check(ctx, person, runner); err != nil {
		return none(err)
	}
	return plan, inputs[step], *kind.Slot, nil
}

// ShowSlot answers the plan of a slot page. A person who could not do the step
// is refused, as on the console page of the setting. The recent sign-in is asked
// when the slot is filled.
func (s *Service) ShowSlot(ctx context.Context, person steprunner.Person, id string, step int) (Plan, error) {
	plan, _, _, err := s.slotOf(ctx, person, id, step, func() bool { return true })
	return plan, err
}

// SlotInput fills a slot: a typed secret, or the name of a secret of the vault.
type SlotInput struct {
	Person           steprunner.Person
	PlanID           string
	Step             int
	Secret           string
	Reference        string
	SignedInRecently bool
}

// FillSlot seals the value for the step, in place of the one before it, and
// voids the confirmation of the plan. The plan is ready once every slot is
// filled.
func (s *Service) FillSlot(ctx context.Context, in SlotInput) (Plan, error) {
	if !s.cfg.Settings(ctx).WritesEnabled {
		return Plan{}, ErrWritesDisabled
	}
	plan, step, slot, err := s.slotOf(ctx, in.Person, in.PlanID, in.Step, func() bool { return in.SignedInRecently })
	if err != nil {
		return Plan{}, err
	}
	var value slots.Value
	if (in.Secret == "") == (in.Reference == "") {
		return Plan{}, ErrSlotValue
	}
	if in.Reference != "" {
		if value, err = s.reference(ctx, in.Person, slot, step.Params, in.Reference); err != nil {
			return Plan{}, err
		}
	} else if value, err = slots.NewValue(in.Secret); err != nil {
		return Plan{}, ErrSlotValue
	}
	binding := slots.Binding{PlanID: plan.ID, Step: in.Step, PersonID: plan.PersonID, Sealer: slot.Sealer}
	sealed, fingerprint := s.cfg.Slots.Seal(binding, value)
	err = s.changeSlot(ctx, plan, in.Step, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO elitea_auth.admin_plan_slots (plan_id, step_index, person_id, sealer, is_reference, sealed, fingerprint)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			plan.ID, in.Step, plan.PersonID, slot.Sealer, value.IsReference(), sealed, fingerprint)
		return err
	})
	if err != nil {
		return Plan{}, err
	}
	return s.Show(ctx, in.Person, in.PlanID)
}

// EmptySlot deletes the value of a slot; the plan waits for one again. It works
// with `writes_enabled` off too: it only deletes, and a person can always take back
// a secret they entered.
func (s *Service) EmptySlot(ctx context.Context, person steprunner.Person, id string, step int) (Plan, error) {
	plan, _, _, err := s.slotOf(ctx, person, id, step, func() bool { return true })
	if err != nil {
		return Plan{}, err
	}
	if err := s.changeSlot(ctx, plan, step, func(pgx.Tx) error { return nil }); err != nil {
		return Plan{}, err
	}
	return s.Show(ctx, person, id)
}

// reference admits the name of a secret that is in the vault. One answer covers
// every refusal, so that the page does not say which names exist.
func (s *Service) reference(ctx context.Context, person steprunner.Person, slot Slot, params json.RawMessage, name string) (slots.Value, error) {
	value, err := slots.NewReference(name)
	if err != nil || slot.Reference == nil {
		return slots.Value{}, ErrSlotReference
	}
	exists, err := slot.Reference.Exists(ctx, name)
	if err != nil {
		return slots.Value{}, fmt.Errorf("look up the reference: %w", err)
	}
	own, err := slot.Reference.CreatedFor(ctx, params, name)
	if err != nil {
		return slots.Value{}, fmt.Errorf("read what the secret was created for: %w", err)
	}
	if exists && own {
		return value, nil
	}
	held, err := s.holds(ctx, person, slot.Reference.ReadPermission)
	if err != nil {
		return slots.Value{}, err
	}
	if !exists || !held {
		return slots.Value{}, ErrSlotReference
	}
	return value, nil
}

func (s *Service) holds(ctx context.Context, person steprunner.Person, permission string) (bool, error) {
	user, err := person.User()
	if err != nil {
		return false, err
	}
	resolution, err := auth.ResolveStandingAdministration(ctx, s.cfg.Resolver, user)
	if errors.Is(err, auth.ErrPermissionDenied) {
		return false, nil
	}
	return err == nil && slices.Contains(resolution.Permissions, permission), err
}

// changeSlot replaces the entry of a step under the lock of the plan row: the
// old entry goes, put writes the new one (or none), the fingerprint and the
// state follow, and a confirmation is void.
func (s *Service) changeSlot(ctx context.Context, plan Plan, step int, put func(tx pgx.Tx) error) error {
	tx, err := s.cfg.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var state State
	var due bool
	err = tx.QueryRow(ctx, `
		SELECT state, expires_at <= now() FROM elitea_auth.admin_plans WHERE id = $1 AND person_id = $2 FOR UPDATE`,
		plan.ID, plan.PersonID).Scan(&state, &due)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	switch {
	case state == StateApplying:
		return ErrApplying
	case state != StatePendingSlots && state != StateReady:
		return ErrTerminal
	case due:
		return ErrStale
	}
	if _, err := tx.Exec(ctx, `DELETE FROM elitea_auth.admin_plan_slots WHERE plan_id = $1 AND step_index = $2`, plan.ID, step); err != nil {
		return err
	}
	if err := put(tx); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM elitea_auth.admin_plan_confirmations WHERE plan_id = $1`, plan.ID); err != nil {
		return err
	}
	needed := 0
	for _, info := range plan.Steps {
		if info.Slot != nil {
			needed++
		}
	}
	if _, err := tx.Exec(ctx, `
		UPDATE elitea_auth.admin_plans AS p
		   SET fingerprints = (p.fingerprints - $2::text) || COALESCE((
		           SELECT jsonb_build_object($2::text, s.fingerprint) FROM elitea_auth.admin_plan_slots AS s
		            WHERE s.plan_id = p.id AND s.step_index = $3), '{}'::jsonb),
		       state = CASE WHEN (SELECT count(*) FROM elitea_auth.admin_plan_slots AS s WHERE s.plan_id = p.id) >= $4
		                    THEN 'ready' ELSE 'pending_slots' END
		 WHERE p.id = $1`, plan.ID, slotKey(step), step, needed); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.writeSlotRows(ctx)
	return nil
}

// openSlot opens the entry of a step for its apply: the plan's own, the step's
// own and its person's own, with the sealer the step kind has now. An empty slot
// refuses the step, whatever the state of the plan says.
func (s *Service) openSlot(ctx context.Context, plan Plan, step int, slot Slot) (slots.Value, error) {
	if s.cfg.Slots == nil {
		return slots.Value{}, ErrSlotsUnavailable
	}
	var sealed []byte
	var reference bool
	err := s.cfg.Pool.QueryRow(ctx, `
		SELECT sealed, is_reference FROM elitea_auth.admin_plan_slots
		 WHERE plan_id = $1 AND step_index = $2 AND person_id = $3 AND sealer = $4 AND promoted_at IS NULL`,
		plan.ID, step, plan.PersonID, slot.Sealer).Scan(&sealed, &reference)
	if errors.Is(err, pgx.ErrNoRows) {
		return slots.Value{}, ErrNotReady
	}
	if err != nil {
		return slots.Value{}, err
	}
	return s.cfg.Slots.Open(slots.Binding{PlanID: plan.ID, Step: step, PersonID: plan.PersonID, Sealer: slot.Sealer}, sealed, reference)
}

// promoteSQL ends the staged entry of a step that stored its value.
const promoteSQL = `
	UPDATE elitea_auth.admin_plan_slots SET sealed = NULL, promoted_at = now()
	 WHERE plan_id = $1 AND step_index = $2 AND promoted_at IS NULL`

// writeSlotRows writes the audit rows of what just happened to a slot. What it
// cannot write now stays in the outbox for the next pass (Housekeep).
func (s *Service) writeSlotRows(ctx context.Context) {
	if _, err := slots.WriteAuditRows(context.WithoutCancel(ctx), s.cfg.Pool, slotRowsPerPass); err != nil {
		s.cfg.Log.WarnContext(ctx, "the audit rows of staged credentials wait for the next pass", "error", err)
	}
}

const slotRowsPerPass = 200

// Housekeep closes the plans that ran out of time, which deletes their staged
// entries, and writes the audit rows of the staged entries that any server or the
// scheduler left in the outbox.
func Housekeep(ctx context.Context, pool *pgxpool.Pool) (closed int64, rows int, err error) {
	if closed, err = CloseDue(ctx, pool, slotRowsPerPass); err != nil {
		return 0, 0, fmt.Errorf("close the plans that ran out of time: %w", err)
	}
	if rows, err = slots.WriteAuditRows(ctx, pool, slotRowsPerPass); err != nil {
		return closed, 0, fmt.Errorf("write the audit rows of staged credentials: %w", err)
	}
	return closed, rows, nil
}
