package plans_test

// The credential slots of a plan (ADR-0064 section 6; story M1.4, issue 3824),
// over a real store, resolver and step runner, with a test step kind that takes
// a secret. CI test V14.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/vaultkey"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/slots"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/steprunner"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
)

const (
	slotKindName = "test_slot"
	// typedKind takes a typed secret only.
	typedKind  = "test_slot_typed"
	slotSecret = "SLOT-SECRET-SENTINEL-5e2d"
	ownSecret  = "provider_example_key"
	otherName  = "somebody_elses_key"
)

func slotVault(t *testing.T, fill byte) *slots.Vault {
	t.Helper()
	ring, err := vaultkey.New("v1", map[string][]byte{"v1": []byte(base64.URLEncoding.EncodeToString(bytes.Repeat([]byte{fill}, 32)))})
	if err != nil {
		t.Fatal(err)
	}
	vault, err := slots.New(ring)
	if err != nil {
		t.Fatal(err)
	}
	return vault
}

func (h *harness) slotKind(reference bool) plans.Kind {
	kind := h.kind()
	kind.Name, kind.Slot = slotKindName, &plans.Slot{Sealer: slots.SealerGlobalProvider, Label: "API key"}
	if reference {
		kind.Slot.Reference = &plans.ReferenceRule{
			Exists: func(_ context.Context, name string) (bool, error) { return name == ownSecret || name == otherName, nil },
			CreatedFor: func(_ context.Context, _ json.RawMessage, name string) (bool, error) {
				return name == ownSecret, nil
			},
			ReadPermission: adminaccess.ConfigurationSecretsSecretView,
		}
	} else {
		kind.Name = typedKind
	}
	run := kind.Run
	kind.Run = nil
	kind.RunSlot = func(ctx context.Context, facts steprunner.Facts, params json.RawMessage, value *slots.Value) (plans.StepResult, error) {
		result, err := run(ctx, facts, params)
		if err == nil && value != nil {
			h.storMu.Lock()
			defer h.storMu.Unlock()
			h.stored[result.ID] = value.Reveal()
		}
		return result, err
	}
	return kind
}

func (h *harness) storedFor(label string) string {
	h.storMu.Lock()
	defer h.storMu.Unlock()
	return h.stored["made-"+label]
}

// slotPlan is a plan whose steps wait for a secret, seen on the page.
func (h *harness) slotPlan(p person, steps ...stepSpec) plans.Plan {
	h.t.Helper()
	return h.createWith(p, func(in *plans.NewPlan) {
		for i := range in.Steps {
			in.Steps[i].Kind, in.Steps[i].Slot = slotKindName, true
		}
	}, steps...)
}

func fill(p person, id string, step int, secret string) plans.SlotInput {
	return plans.SlotInput{Person: inBrowser(p), PlanID: id, Step: step, Secret: secret, SignedInRecently: true}
}

func (h *harness) mustFill(p person, id string, step int, secret string) plans.Plan {
	h.t.Helper()
	plan, err := h.svc.FillSlot(context.Background(), fill(p, id, step, secret))
	if err != nil {
		h.t.Fatalf("fill: %v", err)
	}
	return plan
}

func (h *harness) staged(id string) int {
	return h.scalar(`SELECT count(*) FROM elitea_auth.admin_plan_slots WHERE plan_id = $1 AND sealed IS NOT NULL`, id)
}

// slotRows are the audit actions of the staged entries of a plan, as the audit
// trail holds them, in order.
func (h *harness) slotRows(id string) []string {
	h.t.Helper()
	rows, err := h.pool.Query(context.Background(), `
		SELECT action, COALESCE(entity_name, ''), user_guid IS NOT NULL, COALESCE(via, ''), COALESCE(mcp_client, '')
		  FROM centry.audit_events WHERE plan_id = $1 AND entity_type = $2 ORDER BY id`, id, slots.EntityType)
	if err != nil {
		h.t.Fatal(err)
	}
	defer rows.Close()
	var list []string
	for rows.Next() {
		var action, name, via, client string
		var person bool
		if err := rows.Scan(&action, &name, &person, &via, &client); err != nil {
			h.t.Fatal(err)
		}
		if !strings.Contains(name, "fp_") || !person || via != audit.ViaMCP || client != clientID {
			h.t.Fatalf("the row of a staged entry: %q %q %v %q %q", action, name, person, via, client)
		}
		list = append(list, strings.TrimPrefix(action, "Agent plan credential "))
	}
	if err := rows.Err(); err != nil {
		h.t.Fatal(err)
	}
	return list
}

func TestAPlanWaitsForItsSecretAndTheStepStoresIt(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.slotPlan(p, stepSpec{label: "a"}, stepSpec{label: "b"})
	if plan.State != plans.StatePendingSlots || len(plan.Slots) != 2 || plan.Slots[0].Filled || plan.Slots[0].Label != "API key" ||
		!strings.HasSuffix(plan.Slots[1].URL, plan.ID+"/slots/1") {
		t.Fatalf("the plan is shown as %+v", plan)
	}
	if _, err := h.apply(p, plan.ID); !errors.Is(err, plans.ErrNotReady) {
		t.Fatalf("applied with an empty slot: %v", err)
	}
	half := h.mustFill(p, plan.ID, 0, slotSecret)
	if half.State != plans.StatePendingSlots || !half.Slots[0].Filled || half.Slots[1].Filled {
		t.Fatalf("one of two: %+v", half)
	}
	if _, err := h.apply(p, plan.ID); !errors.Is(err, plans.ErrNotReady) {
		t.Fatalf("applied with one empty slot: %v", err)
	}
	full := h.mustFill(p, plan.ID, 1, slotSecret+"-2")
	if full.State != plans.StateReady || full.Slots[0].Fingerprint == full.Slots[1].Fingerprint || full.Fingerprints["0"] != full.Slots[0].Fingerprint {
		t.Fatalf("two of two: %+v", full)
	}
	done, err := h.apply(p, plan.ID)
	if err != nil || done.State != plans.StateApplied || h.storedFor("a") != slotSecret || h.storedFor("b") != slotSecret+"-2" {
		t.Fatalf("apply: %v %s", err, done.State)
	}
	if n := h.scalar(`SELECT count(*) FROM elitea_auth.admin_plan_slots`); n != 0 {
		t.Fatalf("%d entries outlived the plan", n)
	}
	if got := h.slotRows(plan.ID); !slices.Equal(got, []string{"staged", "staged", "promoted", "promoted"}) {
		t.Fatalf("the audit rows: %v", got)
	}
	after, err := h.svc.Show(ctx, p.Person, plan.ID)
	if err != nil {
		t.Fatal(err)
	}
	h.assertNoSecret(slotSecret, plan, half, full, done, after)
}

// The state of the plan row is not the only guard: a slot that is empty refuses
// its step even when the row says ready.
func TestAnEmptySlotRefusesTheStepWhateverTheStateSays(t *testing.T) {
	h := newHarness(t)
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.slotPlan(p, stepSpec{label: "a"})
	h.exec(`UPDATE elitea_auth.admin_plans SET state = 'ready' WHERE id = $1`, plan.ID)
	done, err := h.apply(p, plan.ID)
	if err != nil || done.State != plans.StateFailed || h.effects("a") != 0 {
		t.Fatalf("apply: %v %s, %d effects", err, done.State, h.effects("a"))
	}
}

func TestAStagedSecretIsDeletedWhicheverWayThePlanEnds(t *testing.T) {
	past := `UPDATE elitea_auth.admin_plans SET created_at = now() - interval '2 hours', expires_at = now() - interval '1 hour' WHERE id = $1`
	for name, end := range map[string]func(h *harness, p person, id string) error{
		"discard": func(h *harness, p person, id string) error {
			_, err := h.svc.Discard(context.Background(), p.Person, id)
			return err
		},
		"expiry": func(h *harness, p person, id string) error {
			h.exec(past, id)
			_, err := h.svc.Show(context.Background(), p.Person, id)
			return err
		},
		"expiry at apply": func(h *harness, p person, id string) error {
			h.exec(past, id)
			if _, err := h.apply(p, id); !errors.Is(err, plans.ErrStale) {
				return fmt.Errorf("apply: %w", err)
			}
			_, _, err := plans.Housekeep(context.Background(), h.pool)
			return err
		},
		"housekeeping": func(h *harness, _ person, id string) error {
			h.exec(past, id)
			closed, _, err := plans.Housekeep(context.Background(), h.pool)
			if closed != 1 {
				return fmt.Errorf("closed %d: %w", closed, err)
			}
			return err
		},
		"step failure": func(h *harness, p person, id string) error {
			h.hook("a:before", func(context.Context) error { return errors.New("refused: " + slotSecret) })
			done, err := h.apply(p, id)
			if done.State != plans.StateFailed {
				return fmt.Errorf("state %s: %w", done.State, err)
			}
			return err
		},
		"switch off": func(h *harness, _ person, _ string) error {
			if err := plans.ExpireOnSwitchOff(h.pool, nil)(context.Background(), agenticadmin.Narrowing{EnabledOff: true}); err != nil {
				return err
			}
			_, _, err := plans.Housekeep(context.Background(), h.pool)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			p := h.newPerson(adminaccess.RoleLLMManager)
			plan := h.slotPlan(p, stepSpec{label: "a"})
			h.mustFill(p, plan.ID, 0, slotSecret)
			if h.staged(plan.ID) != 1 {
				t.Fatal("nothing was staged")
			}
			if err := end(h, p, plan.ID); err != nil {
				t.Fatal(err)
			}
			if n := h.scalar(`SELECT count(*) FROM elitea_auth.admin_plan_slots`); n != 0 {
				t.Fatalf("%d entries outlived the plan", n)
			}
			if got := h.slotRows(plan.ID); !slices.Equal(got, []string{"staged", "deleted"}) {
				t.Fatalf("the audit rows: %v", got)
			}
			if n := h.scalar(`SELECT count(*) FROM elitea_auth.admin_plan_slot_events`); n != 0 {
				t.Fatalf("%d rows wait in the outbox", n)
			}
			h.assertNoSecret(slotSecret)
		})
	}
}

// Of a plan that stops half way, the value that was stored is promoted and the
// one that was not is deleted.
func TestAFailedStepDeletesTheSecretsOfTheStepsAfterIt(t *testing.T) {
	h := newHarness(t)
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.slotPlan(p, stepSpec{label: "a"}, stepSpec{label: "b"}, stepSpec{label: "c"})
	for i := range 3 {
		h.mustFill(p, plan.ID, i, slotSecret)
	}
	h.hook("b:before", func(context.Context) error { return errors.New("no") })
	done, err := h.apply(p, plan.ID)
	if err != nil || done.State != plans.StatePartiallyApplied {
		t.Fatalf("apply: %v %s", err, done.State)
	}
	if h.scalar(`SELECT count(*) FROM elitea_auth.admin_plan_slots`) != 0 || h.storedFor("c") != "" {
		t.Fatal("a secret outlived the plan")
	}
	got := h.slotRows(plan.ID)
	slices.Sort(got)
	if !slices.Equal(got, []string{"deleted", "deleted", "promoted", "staged", "staged", "staged"}) {
		t.Fatalf("the audit rows: %v", got)
	}
}

// An entry that is copied to another plan, step or person does not open there.
func TestAStagedSecretServesItsPlanStepAndPersonOnly(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	p, stranger := h.newPerson(adminaccess.RoleLLMManager), h.newPerson(adminaccess.RoleLLMManager)
	source := h.slotPlan(p, stepSpec{label: "source-1"}, stepSpec{label: "source-2"})
	h.mustFill(p, source.ID, 0, slotSecret)

	copyTo := func(plan plans.Plan, step int, person objectids.UserID) {
		h.exec(`INSERT INTO elitea_auth.admin_plan_slots (plan_id, step_index, person_id, sealer, is_reference, sealed, fingerprint)
		        SELECT $1, $2, $3, sealer, is_reference, sealed, fingerprint FROM elitea_auth.admin_plan_slots WHERE plan_id = $4 AND step_index = 0`,
			plan.ID, step, person, source.ID)
		h.exec(`UPDATE elitea_auth.admin_plans SET state = 'ready' WHERE id = $1`, plan.ID)
	}
	refused := func(name string, by person, plan plans.Plan, label string) {
		t.Helper()
		done, err := h.apply(by, plan.ID)
		if err != nil || (done.State != plans.StateFailed && done.State != plans.StatePartiallyApplied) || h.effects(label) != 0 {
			t.Fatalf("%s: %v %s, %d effects", name, err, done.State, h.effects(label))
		}
	}
	other := h.slotPlan(p, stepSpec{label: "other-plan"})
	copyTo(other, 0, p.UserID)
	refused("another plan", p, other, "other-plan")
	theirs := h.slotPlan(stranger, stepSpec{label: "other-person"})
	copyTo(theirs, 0, stranger.UserID)
	refused("another person", stranger, theirs, "other-person")
	mixed := h.slotPlan(stranger, stepSpec{label: "wrong-owner"})
	copyTo(mixed, 0, p.UserID)
	refused("the entry of another person", stranger, mixed, "wrong-owner")
	copyTo(source, 1, p.UserID)
	refused("another step", p, source, "source-2")

	// And nobody but the person of the plan reaches a slot at all.
	mine := h.slotPlan(p, stepSpec{label: "mine"})
	if _, err := h.svc.ShowSlot(ctx, inBrowser(stranger), mine.ID, 0); !errors.Is(err, plans.ErrNotFound) {
		t.Fatalf("another person read the slot: %v", err)
	}
	if _, err := h.svc.FillSlot(ctx, fill(stranger, mine.ID, 0, slotSecret)); !errors.Is(err, plans.ErrNotFound) {
		t.Fatalf("another person filled the slot: %v", err)
	}
	if _, err := h.svc.EmptySlot(ctx, inBrowser(stranger), mine.ID, 0); !errors.Is(err, plans.ErrNotFound) {
		t.Fatalf("another person emptied the slot: %v", err)
	}
	for _, step := range []int{-1, 1, 99} {
		if _, err := h.svc.FillSlot(ctx, fill(p, mine.ID, step, slotSecret)); !errors.Is(err, plans.ErrNotFound) {
			t.Fatalf("step %d: %v", step, err)
		}
	}
	if h.staged(mine.ID) != 0 {
		t.Fatal("a refused fill staged something")
	}
}

func TestOnlyTheBrowserSessionOfThePersonFillsASlotUnderTheGatesOfTheStep(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.slotPlan(p, stepSpec{label: "a", critical: true})

	in := fill(p, plan.ID, 0, slotSecret)
	in.Person = p.Person
	if _, err := h.svc.FillSlot(ctx, in); !errors.Is(err, plans.ErrNotConfirmable) {
		t.Fatalf("a client filled the slot: %v", err)
	}
	var refused *steprunner.Refused
	in = fill(p, plan.ID, 0, slotSecret)
	in.SignedInRecently = false
	if _, err := h.svc.FillSlot(ctx, in); !errors.As(err, &refused) || refused.Code != adminaccess.CodeReauthenticationRequired {
		t.Fatalf("a critical slot without a recent sign-in: %v", err)
	}
	if _, err := h.svc.ShowSlot(ctx, inBrowser(p), plan.ID, 0); err != nil {
		t.Fatalf("the page asks for a sign-in: %v", err)
	}
	h.elevated.Store(true)
	if _, err := h.svc.FillSlot(ctx, fill(p, plan.ID, 0, slotSecret)); !errors.As(err, &refused) || refused.Reason != steprunner.ReasonElevationActive {
		t.Fatalf("filled by an elevated person: %v", err)
	}
	h.elevated.Store(false)
	h.set(func(s *agenticadmin.State) { s.WritesEnabled = false })
	if _, err := h.svc.FillSlot(ctx, fill(p, plan.ID, 0, slotSecret)); !errors.Is(err, plans.ErrWritesDisabled) {
		t.Fatalf("filled with writes off: %v", err)
	}
	h.set(func(s *agenticadmin.State) { s.WritesEnabled = true })
	if h.staged(plan.ID) != 0 {
		t.Fatal("a refused fill staged something")
	}

	// The person of a provider step holds no permission of the vault, and needs
	// none.
	h.mustFill(p, plan.ID, 0, slotSecret)

	// Whoever lost the permission of the step no longer fills it.
	h.exec(`DELETE FROM public.auth_core__user_role WHERE user_id = $1`, p.UserID)
	if got, err := h.svc.FillSlot(ctx, fill(p, plan.ID, 0, slotSecret)); err == nil {
		t.Fatalf("filled without the permission of the step: %+v", got)
	}
	if h.staged(plan.ID) != 0 {
		t.Fatal("the secret outlived the rights of its person")
	}
}

func TestASlotThatChangesVoidsTheConfirmation(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.slotPlan(p, stepSpec{label: "a", dangerous: true})
	if _, err := h.svc.Confirm(ctx, h.confirmation(p, plan)); err == nil {
		t.Fatal("a plan with an empty slot was confirmed")
	}
	ready := h.mustFill(p, plan.ID, 0, slotSecret)
	if _, err := h.svc.Confirm(ctx, h.confirmation(p, ready)); err != nil {
		t.Fatal(err)
	}
	changed := h.mustFill(p, plan.ID, 0, slotSecret+"-new")
	if changed.Digest == ready.Digest || changed.Confirmation != nil || h.confirmed(plan.ID) != 0 {
		t.Fatalf("the confirmation outlived the change: %+v", changed.Confirmation)
	}
	if _, err := h.svc.Confirm(ctx, h.confirmation(p, ready)); !errors.Is(err, plans.ErrChanged) {
		t.Fatalf("confirmed what the page showed before: %v", err)
	}
	if _, err := h.apply(p, plan.ID); !errors.Is(err, plans.ErrConfirmationRequired) {
		t.Fatalf("applied on the old confirmation: %v", err)
	}
	empty, err := h.svc.EmptySlot(ctx, inBrowser(p), plan.ID, 0)
	if err != nil || empty.State != plans.StatePendingSlots || empty.Slots[0].Filled || len(empty.Fingerprints) != 0 || h.staged(plan.ID) != 0 {
		t.Fatalf("empty: %v %+v", err, empty)
	}
	if got := h.slotRows(plan.ID); !slices.Equal(got, []string{"staged", "deleted", "staged", "deleted"}) {
		t.Fatalf("the audit rows: %v", got)
	}
}

func TestAReferenceNeedsASecretOfTheSettingOrThePermissionToReadSecrets(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	manager := h.newPerson(adminaccess.RoleLLMManager)
	super := h.newPerson(adminaccess.RoleSuperAdmin)
	by := func(p person, id, name string) error {
		_, err := h.svc.FillSlot(ctx, plans.SlotInput{Person: inBrowser(p), PlanID: id, Reference: name, SignedInRecently: true})
		return err
	}
	plan := h.slotPlan(manager, stepSpec{label: "a"})
	// The two refusals are one, so the page does not say which names exist.
	for _, name := range []string{otherName, "no_such_secret", "}} {{secret.x", strings.Repeat("a", 200)} {
		if err := by(manager, plan.ID, name); !errors.Is(err, plans.ErrSlotReference) {
			t.Fatalf("%q: %v", name, err)
		}
	}
	// A typed text is never a reference.
	if err := func() error {
		_, err := h.svc.FillSlot(ctx, fill(manager, plan.ID, 0, "{{secret."+otherName+"}}"))
		return err
	}(); !errors.Is(err, plans.ErrSlotValue) {
		t.Fatalf("a typed reference: %v", err)
	}
	both := fill(manager, plan.ID, 0, slotSecret)
	both.Reference = ownSecret
	if _, err := h.svc.FillSlot(ctx, both); !errors.Is(err, plans.ErrSlotValue) {
		t.Fatalf("a secret and a reference: %v", err)
	}
	if h.staged(plan.ID) != 0 {
		t.Fatal("a refused reference was staged")
	}
	if err := by(manager, plan.ID, ownSecret); err != nil {
		t.Fatalf("the secret of this provider: %v", err)
	}
	if done, err := h.apply(manager, plan.ID); err != nil || h.storedFor("a") != "{{secret."+ownSecret+"}}" {
		t.Fatalf("apply: %v %s", err, done.State)
	}
	theirs := h.slotPlan(super, stepSpec{label: "b"})
	if err := by(super, theirs.ID, "no_such_secret"); !errors.Is(err, plans.ErrSlotReference) {
		t.Fatalf("a name that does not exist: %v", err)
	}
	if err := by(super, theirs.ID, otherName); err != nil {
		t.Fatalf("a person who may read secrets: %v", err)
	}
	// A setting whose console route takes no reference takes none here.
	typed := h.createWith(super, func(in *plans.NewPlan) { in.Steps[0].Kind, in.Steps[0].Slot = typedKind, true }, stepSpec{label: "c"})
	if err := by(super, typed.ID, ownSecret); !errors.Is(err, plans.ErrSlotReference) {
		t.Fatalf("a reference for a setting that takes none: %v", err)
	}
}

func TestADeploymentWithoutAVaultKeyMakesNoPlanThatNeedsASecret(t *testing.T) {
	h := newHarness(t)
	p := h.newPerson(adminaccess.RoleLLMManager)
	h.slots = nil
	svc := h.service(h.pool)
	in := h.newPlan(p, stepSpec{label: "a"})
	in.Steps[0].Kind, in.Steps[0].Slot = slotKindName, true
	if _, _, err := svc.Create(context.Background(), in); !errors.Is(err, plans.ErrSlotsUnavailable) {
		t.Fatalf("create: %v", err)
	}
	in = h.newPlan(p, stepSpec{label: "a"})
	in.Steps[0].Slot = true
	if _, _, err := h.svc.Create(context.Background(), in); !errors.Is(err, plans.ErrInvalid) {
		t.Fatalf("a slot on a kind without one: %v", err)
	}
}

// Neither a database that refuses the audit row, nor one that stops between the
// row and the end of the pass, loses an event or writes it twice.
func TestTheEventOfAStagedSecretLeavesTheOutboxOnlyWithItsAuditRow(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.slotPlan(p, stepSpec{label: "a"})
	h.exec(`CREATE FUNCTION public.test_refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$`)
	waiting := func() int { return h.scalar(`SELECT count(*) FROM elitea_auth.admin_plan_slot_events`) }

	// The audit insert is refused: the fill and the clear stand, their events wait.
	h.exec(`CREATE TRIGGER test_refuse BEFORE INSERT ON centry.audit_events FOR EACH ROW EXECUTE FUNCTION public.test_refuse()`)
	h.mustFill(p, plan.ID, 0, slotSecret)
	if _, err := h.svc.EmptySlot(ctx, inBrowser(p), plan.ID, 0); err != nil {
		t.Fatal(err)
	}
	if n, err := slots.WriteAuditRows(ctx, h.pool, 10); err == nil || n != 0 {
		t.Fatalf("a refused audit row counts as stored: %d %v", n, err)
	}
	if n := waiting(); n != 2 || len(h.slotRows(plan.ID)) != 0 {
		t.Fatalf("%d events wait", n)
	}
	h.exec(`DROP TRIGGER test_refuse ON centry.audit_events`)

	// The pass ends after the insert and before the outbox lets go: no row stays.
	h.exec(`CREATE TRIGGER test_refuse BEFORE DELETE ON elitea_auth.admin_plan_slot_events FOR EACH ROW EXECUTE FUNCTION public.test_refuse()`)
	if _, err := slots.WriteAuditRows(ctx, h.pool, 10); err == nil {
		t.Fatal("a pass that could not end counts as done")
	}
	if n := waiting(); n != 2 || len(h.slotRows(plan.ID)) != 0 {
		t.Fatalf("%d events wait, the trail has %v", n, h.slotRows(plan.ID))
	}
	h.exec(`DROP TRIGGER test_refuse ON elitea_auth.admin_plan_slot_events`)

	// The next pass stores each once, in order, and a pass after it nothing.
	if n, err := slots.WriteAuditRows(ctx, h.pool, 10); err != nil || n != 2 {
		t.Fatalf("the next pass: %d %v", n, err)
	}
	if n, err := slots.WriteAuditRows(ctx, h.pool, 10); err != nil || n != 0 {
		t.Fatalf("a pass over nothing: %d %v", n, err)
	}
	if got := h.slotRows(plan.ID); waiting() != 0 || !slices.Equal(got, []string{"staged", "deleted"}) {
		t.Fatalf("the audit rows: %v", got)
	}
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// The two audit rows are in the chain the switch went on in; it is linked
	// to the closed old chain.
	series, err := audit.VerifyChainSeries(ctx, tx, 0, nil)
	if err != nil || series.Break != nil || !series.Linked || len(series.Reports) != 2 || series.Reports[1].Checked < 2 {
		t.Fatalf("the hash chain: %+v %v", series, err)
	}
}

// Servers that work the outbox at the same moment store each event once.
func TestTwoServersStoreAnEventOfAStagedSecretOnce(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.slotPlan(p, stepSpec{label: "a"})
	h.exec(`INSERT INTO elitea_auth.admin_plan_slot_events (event, plan_id, step_index, person_id, sealer, fingerprint)
	        SELECT 'deleted', $1, 0, $2, 'email', 'fp_0123456789abcdef' FROM generate_series(1, 40)`, plan.ID, p.UserID)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 10 {
				if _, err := slots.WriteAuditRows(ctx, h.pool, 5); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	if n := len(h.slotRows(plan.ID)); n != 40 {
		t.Fatalf("%d audit rows of 40 events", n)
	}
}

// With writes off a person still takes back what they entered; nothing else moves.
func TestWithWritesOffAPersonStillDeletesTheirSecret(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	p, stranger := h.newPerson(adminaccess.RoleLLMManager), h.newPerson(adminaccess.RoleLLMManager)
	emptied, discarded, declined := h.slotPlan(p, stepSpec{label: "a"}), h.slotPlan(p, stepSpec{label: "b"}), h.slotPlan(p, stepSpec{label: "c"})
	for _, plan := range []plans.Plan{emptied, discarded, declined} {
		h.mustFill(p, plan.ID, 0, slotSecret)
	}
	ready, err := h.svc.Show(ctx, p.Person, emptied.ID)
	if err != nil {
		t.Fatal(err)
	}
	h.set(func(s *agenticadmin.State) { s.WritesEnabled = false })

	// The page of the slot opens, for its person only.
	if got, err := h.svc.ShowSlot(ctx, inBrowser(p), emptied.ID, 0); err != nil || !got.Slots[0].Filled {
		t.Fatalf("show: %v", err)
	}
	if _, err := h.svc.EmptySlot(ctx, inBrowser(stranger), emptied.ID, 0); !errors.Is(err, plans.ErrNotFound) {
		t.Fatalf("emptied by another person: %v", err)
	}
	if _, err := h.svc.Discard(ctx, stranger.Person, discarded.ID); !errors.Is(err, plans.ErrNotFound) {
		t.Fatalf("discarded by another person: %v", err)
	}
	// What stores or applies is refused, and leaves the secret as it was.
	if _, err := h.svc.FillSlot(ctx, fill(p, emptied.ID, 0, slotSecret+"-new")); !errors.Is(err, plans.ErrWritesDisabled) {
		t.Fatalf("filled: %v", err)
	}
	if _, err := h.svc.Confirm(ctx, h.confirmation(p, ready)); !errors.Is(err, plans.ErrWritesDisabled) {
		t.Fatalf("confirmed: %v", err)
	}
	if _, err := h.apply(p, emptied.ID); !errors.Is(err, plans.ErrWritesDisabled) {
		t.Fatalf("applied: %v", err)
	}
	if h.staged(emptied.ID) != 1 || h.staged(discarded.ID) != 1 {
		t.Fatal("a refused call changed a secret")
	}

	if got, err := h.svc.EmptySlot(ctx, inBrowser(p), emptied.ID, 0); err != nil || got.State != plans.StatePendingSlots {
		t.Fatalf("empty: %v %s", err, got.State)
	}
	if got, err := h.svc.Discard(ctx, p.Person, discarded.ID); err != nil || got.State != plans.StateDiscarded {
		t.Fatalf("discard: %v %s", err, got.State)
	}
	if got, err := h.svc.Decline(ctx, inBrowser(p), declined.ID); err != nil || got.State != plans.StateDiscarded {
		t.Fatalf("decline: %v %s", err, got.State)
	}
	if n := h.scalar(`SELECT count(*) FROM elitea_auth.admin_plan_slots`); n != 0 {
		t.Fatalf("%d secrets stayed", n)
	}
	for _, plan := range []plans.Plan{emptied, discarded, declined} {
		if got := h.slotRows(plan.ID); !slices.Equal(got, []string{"staged", "deleted"}) {
			t.Fatalf("the audit rows: %v", got)
		}
	}
}

// The value of a slot prints as a placeholder in every form a step could log it.
func TestAnOpenedValueDoesNotPrint(t *testing.T) {
	value, err := slots.NewValue(slotSecret)
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	slog.New(slog.NewJSONHandler(&log, nil)).Info("step", "value", value, "pointer", &value)
	raw, _ := json.Marshal(map[string]any{"v": value})
	for _, text := range []string{fmt.Sprintf("%v %+v %#v %s %q %x %v", value, value, value, value, value, value, &value), log.String(), string(raw)} {
		if strings.Contains(text, slotSecret) || strings.Contains(text, fmt.Sprintf("%x", slotSecret)) {
			t.Fatalf("printed: %s", text)
		}
	}
}

func TestTheFingerprintIsKeyed(t *testing.T) {
	value, err := slots.NewValue(slotSecret)
	if err != nil {
		t.Fatal(err)
	}
	one, same, two := slotVault(t, 1), slotVault(t, 1), slotVault(t, 2)
	if one.Fingerprint(value) != same.Fingerprint(value) {
		t.Fatal("two servers with one key disagree")
	}
	if one.Fingerprint(value) == two.Fingerprint(value) {
		t.Fatal("the fingerprint does not depend on the key")
	}
	if len(one.Fingerprint(value)) != len("fp_")+16 {
		t.Fatalf("not truncated: %s", one.Fingerprint(value))
	}
}

// CI test V14: fill every slot, run every plan tool over MCP and every action of
// the page, end plans in each way, and look for the value in what a client reads,
// in the log, in the audit rows, in the signals and in every table of a plan.
func TestNoSecretOfASlotIsInAnyToolResultLogOrAuditRow(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	p := h.newPerson(adminaccess.RoleLLMManager)
	e := h.endpoint()
	token := e.bearer("token-a", p)
	var answers []any
	call := func(tool, id string) mcpAnswer {
		answer := e.call(tool, token, id, nil)
		answers = append(answers, answer.body)
		return answer
	}

	applied := h.slotPlan(p, stepSpec{label: "applied"})
	waiting := call("apply_plan", applied.ID)
	request := waiting.Result.InputRequests[applied.ID].Params
	if url, _ := request["url"].(string); request["mode"] != "url" || !strings.HasSuffix(url, applied.ID+"/slots/0") {
		t.Fatalf("a plan that waits for a secret: %s", waiting.body)
	}
	discarded := h.slotPlan(p, stepSpec{label: "discarded"})
	failed := h.slotPlan(p, stepSpec{label: "failed"})
	console := h.slotPlan(p, stepSpec{label: "console", critical: true})
	for _, plan := range []plans.Plan{applied, discarded, failed, console} {
		answers = append(answers, h.mustFill(p, plan.ID, 0, slotSecret))
		call("show_plan", plan.ID)
	}
	h.hook("failed:after", func(context.Context) error { return errors.New("the provider said: " + slotSecret) })
	for _, id := range []string{applied.ID, failed.ID} {
		call("apply_plan", id)
		call("show_plan", id)
		call("apply_plan", id)
	}
	call("discard_plan", discarded.ID)
	done, err := h.svc.ApplyInConsole(ctx, h.consoleApply(p, h.show(inBrowser(p), console.ID)))
	answers = append(answers, done)
	if err != nil || h.storedFor("applied") != slotSecret || h.storedFor("console") != slotSecret {
		t.Fatalf("the steps did not get the secret: %v", err)
	}
	for id, want := range map[string]string{applied.ID: "applied", failed.ID: "failed", discarded.ID: "discarded", console.ID: "applied"} {
		if got := h.state0(id); got != want {
			t.Fatalf("a plan is %s, want %s", got, want)
		}
	}
	if n := h.scalar(`SELECT count(*) FROM elitea_auth.admin_plan_slots`); n != 0 {
		t.Fatalf("%d entries outlived their plans", n)
	}
	h.assertNoSecret(slotSecret, answers...)
	for _, answer := range answers {
		if text, ok := answer.(string); ok && strings.Contains(text, slotSecret) {
			t.Fatalf("a client read the secret: %s", text)
		}
	}
}
