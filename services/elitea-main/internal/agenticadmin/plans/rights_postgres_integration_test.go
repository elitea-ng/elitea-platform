package plans_test

// Priority 2: no plan runs with rights the person no longer has. The standing
// set hash and the grant hash are checked at show, at apply, and again before
// each step; the state hash against the live state.

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess/rolegrants"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/scimdirectory"
)

func (h *harness) inTx(fn func(tx pgx.Tx) error) {
	h.t.Helper()
	if err := pgx.BeginFunc(context.Background(), h.pool, fn); err != nil {
		h.t.Fatal(err)
	}
}

var operator = rolegrants.Origin{Source: rolegrants.SourceOperator, Reason: "a plan test"}

type pathCase struct {
	name string
	// roles the person holds when the plan is made.
	roles []string
	// change is the role-changing path under test.
	change func(h *harness, p person)
	code   string
}

func rolePaths() []pathCase {
	return []pathCase{
		{"a role is granted", []string{adminaccess.RoleLLMManager}, func(h *harness, p person) {
			h.inTx(func(tx pgx.Tx) error {
				_, err := rolegrants.Grant(context.Background(), tx, p.UserID, adminaccess.ModeAdministration, adminaccess.RoleProjectAdministrator, operator)
				return err
			})
		}, plans.CodeStaleStandingSet},
		{"a role is revoked", []string{adminaccess.RoleLLMManager, adminaccess.RoleProjectAdministrator}, func(h *harness, p person) {
			h.inTx(func(tx pgx.Tx) error {
				_, err := rolegrants.Revoke(context.Background(), tx, p.UserID, adminaccess.ModeAdministration, adminaccess.RoleProjectAdministrator, operator)
				return err
			})
		}, plans.CodeStaleStandingSet},
		{"the roles are replaced", []string{adminaccess.RoleLLMManager}, func(h *harness, p person) {
			h.inTx(func(tx pgx.Tx) error {
				_, err := rolegrants.Replace(context.Background(), tx, p.UserID, adminaccess.ModeAdministration,
					[]string{adminaccess.RoleLLMManager, adminaccess.RoleProjectAdministrator}, operator)
				return err
			})
		}, plans.CodeStaleStandingSet},
		{"every role is revoked", []string{adminaccess.RoleLLMManager}, func(h *harness, p person) {
			h.inTx(func(tx pgx.Tx) error {
				_, err := rolegrants.RevokeAll(context.Background(), tx, p.UserID, operator)
				return err
			})
		}, plans.CodeStaleStandingSet},
		{"a managed role gains a member through SCIM group sync", []string{adminaccess.RoleLLMManager}, func(h *harness, p person) {
			store := scimdirectory.NewStore(h.pool)
			binding, err := store.CreateBindingChecked(context.Background(), scimdirectory.BindingSpec{
				DisplayName: "Project administrators", Mode: scimdirectory.BindingModeAdministration, RoleName: adminaccess.RoleProjectAdministrator}, nil)
			if err != nil {
				h.t.Fatal(err)
			}
			if _, err := store.ReplaceGroupMembers(context.Background(), binding.ID, []objectids.UserID{p.UserID}); err != nil {
				h.t.Fatal(err)
			}
		}, plans.CodeStaleStandingSet},
		{"a role loses the permission the plan needs", []string{adminaccess.RoleLLMManager}, func(h *harness, p person) {
			h.exec(`DELETE FROM public.auth_core__role_permission
			         WHERE permission = $1 AND role_id = (SELECT id FROM public.auth_core__role WHERE name = $2 AND mode = 'administration')`,
				adminaccess.LLMAlertsManage, adminaccess.RoleLLMManager)
		}, plans.CodeStaleStandingSet},
		{"the person is suspended", []string{adminaccess.RoleLLMManager}, func(h *harness, p person) {
			h.exec(`UPDATE public.auth_core__user SET suspended = true WHERE id = $1`, p.UserID)
		}, plans.CodeStaleStandingSet},
		{"the grant is revoked", []string{adminaccess.RoleLLMManager}, func(h *harness, p person) {
			h.exec(`UPDATE elitea_auth.native_sessions SET revoked_at = now(), revoke_reason = 'user', token_id = NULL WHERE id = $1::uuid`, p.session)
		}, plans.CodeStaleGrant},
		{"the grant is narrowed", []string{adminaccess.RoleLLMManager}, func(h *harness, p person) {
			h.exec(`UPDATE elitea_auth.native_sessions SET scopes = scopes[1:1] WHERE id = $1::uuid`, p.session)
		}, plans.CodeStaleGrant},
		{"the client is disabled", []string{adminaccess.RoleLLMManager}, func(h *harness, p person) {
			h.exec(`INSERT INTO elitea_auth.native_clients (client_id, display_name, redirect_uris, enabled, kind)
			        VALUES ($1, $1, ARRAY['http://127.0.0.1:8123/cb'], false, 'app') ON CONFLICT (client_id) DO UPDATE SET enabled = false`, clientID)
		}, plans.CodeStaleGrant},
	}
}

// V8: every role-changing path (a role granted or revoked, the roles replaced,
// SCIM group sync, a permission taken from a role, a suspension, a revoked or
// narrowed grant) is followed by a show_plan that expires the plan, and by an
// apply_plan that refuses it and runs nothing.
func TestEveryRoleChangingPathExpiresThePlanAtShowAndAtApply(t *testing.T) {
	for _, tc := range rolePaths() {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			p := h.newPerson(tc.roles...)
			shown := h.make(p, "s")
			applied := h.make(p, "t")
			tc.change(h, p)

			got, err := h.svc.Show(context.Background(), p.Person, shown.ID)
			if err != nil || got.State != plans.StateExpired || got.OutcomeCode != tc.code {
				t.Fatalf("show: %v state %s code %s, want expired %s", err, got.State, got.OutcomeCode, tc.code)
			}
			if h.scalar(`SELECT count(*) FROM elitea_auth.admin_plan_payloads WHERE plan_id = $1`, shown.ID) != 0 {
				t.Fatal("the payload of the expired plan stays")
			}

			// The apply reads the same hashes, without a show before it.
			done, err := h.apply(p, applied.ID)
			if err != nil && !errors.Is(err, plans.ErrStale) {
				t.Fatalf("apply: %v", err)
			}
			if err == nil && done.State != plans.StateExpired {
				t.Fatalf("apply of a plan the person no longer may apply: %s", done.State)
			}
			if h.effects("t") != 0 || h.effects("s") != 0 {
				t.Fatal("a step ran with rights the person no longer has")
			}
			if h.state0(applied.ID) != "expired" {
				t.Fatalf("state %s", h.state0(applied.ID))
			}
			// V12: an expired plan stays refused.
			if _, err := h.apply(p, applied.ID); !errors.Is(err, plans.ErrStale) {
				t.Fatalf("apply of an expired plan: %v", err)
			}
		})
	}
}

// A plan that ran out of time is expired when shown and refused when applied
// (V12), and its record stays.
func TestAPlanThatRanOutOfTimeIsRefused(t *testing.T) {
	h := newHarness(t)
	p := h.newPerson(adminaccess.RoleLLMManager)
	shown, applied := h.make(p, "a"), h.make(p, "b")
	h.exec(`UPDATE elitea_auth.admin_plans SET created_at = now() - interval '2 hours', expires_at = now() - interval '1 hour'`)
	got, err := h.svc.Show(context.Background(), p.Person, shown.ID)
	if err != nil || got.State != plans.StateExpired || got.OutcomeCode != plans.CodePlanExpired {
		t.Fatalf("show: %v %s %s", err, got.State, got.OutcomeCode)
	}
	if _, err := h.apply(p, applied.ID); !errors.Is(err, plans.ErrStale) {
		t.Fatalf("apply: %v", err)
	}
	if h.effects("b") != 0 {
		t.Fatal("an expired plan ran")
	}
	if h.state0(applied.ID) != "expired" || h.scalar(`SELECT count(*) FROM elitea_auth.admin_plans`) != 2 {
		t.Fatal("the record of an expired plan was not kept")
	}
}

// The state hash: the thing a step rests on changed since the plan was made.
func TestAPlanWhoseStateChangedIsStaleAtShowAndAtApply(t *testing.T) {
	h := newHarness(t)
	p := h.newPerson(adminaccess.RoleLLMManager)
	h.exec(`INSERT INTO public.test_plan_world VALUES ('k', 'v1')`)
	make1 := func(label string) plans.Plan {
		plan, _, err := h.svc.Create(context.Background(), h.newPlan(p, stepSpec{label: label, watch: "k"}))
		if err != nil {
			t.Fatal(err)
		}
		return plan
	}
	shown, applied := make1("s"), make1("t")
	h.exec(`UPDATE public.test_plan_world SET value = 'v2' WHERE key = 'k'`)
	got, err := h.svc.Show(context.Background(), p.Person, shown.ID)
	if err != nil || got.State != plans.StateExpired || got.OutcomeCode != plans.CodeStaleState {
		t.Fatalf("show: %v %s %s", err, got.State, got.OutcomeCode)
	}
	done, err := h.apply(p, applied.ID)
	if err != nil || done.State != plans.StateExpired || done.OutcomeCode != plans.CodeStaleState {
		t.Fatalf("apply: %v %s %s", err, done.State, done.OutcomeCode)
	}
	if h.effects("s")+h.effects("t") != 0 {
		t.Fatal("a stale plan ran")
	}
}

// Between steps: the rights are read again before each step. A role taken away
// while step a runs stops the plan before step b; the plan is partially applied
// with the code of what changed, and b never ran.
func TestTheStandingSetIsCheckedAgainBeforeEachStep(t *testing.T) {
	h := newHarness(t)
	p := h.newPerson(adminaccess.RoleLLMManager, adminaccess.RoleProjectAdministrator)
	plan := h.make(p, "a", "b")
	h.hook("a:after", func(context.Context) error {
		h.inTx(func(tx pgx.Tx) error {
			_, err := rolegrants.Revoke(context.Background(), tx, p.UserID, adminaccess.ModeAdministration, adminaccess.RoleProjectAdministrator, operator)
			return err
		})
		return nil
	})
	done, err := h.apply(p, plan.ID)
	if err != nil || done.State != plans.StatePartiallyApplied || done.OutcomeCode != plans.CodeStaleStandingSet {
		t.Fatalf("apply: %v %s %s", err, done.State, done.OutcomeCode)
	}
	if h.effects("a") != 1 || h.effects("b") != 0 {
		t.Fatalf("a=%d b=%d", h.effects("a"), h.effects("b"))
	}
}

// Between steps, for the grant: a revoked grant stops the plan after the step
// that ran.
func TestTheGrantIsCheckedAgainBeforeEachStep(t *testing.T) {
	h := newHarness(t)
	p := h.newPerson(adminaccess.RoleLLMManager)
	plan := h.make(p, "a", "b")
	h.hook("a:after", func(context.Context) error {
		h.exec(`UPDATE elitea_auth.native_sessions SET revoked_at = now(), revoke_reason = 'user', token_id = NULL WHERE id = $1::uuid`, p.session)
		return nil
	})
	done, err := h.apply(p, plan.ID)
	if err != nil || done.State != plans.StatePartiallyApplied || done.OutcomeCode != plans.CodeStaleGrant {
		t.Fatalf("apply: %v %s %s", err, done.State, done.OutcomeCode)
	}
	if h.effects("b") != 0 {
		t.Fatal("a step ran under a revoked grant")
	}
}

// Between steps, for the state hash: the state step b rests on changed while
// step a ran. A step that depends on an earlier one is checked only when it is
// reached; one that does not is checked before the first step as well.
func TestTheStateOfAStepIsCheckedAgainJustBeforeIt(t *testing.T) {
	h := newHarness(t)
	p := h.newPerson(adminaccess.RoleLLMManager)
	h.exec(`INSERT INTO public.test_plan_world VALUES ('k', 'v1')`)
	spec := h.newPlan(p, stepSpec{label: "a"}, stepSpec{label: "b", watch: "k"})
	spec.Steps[1].DependsOnEarlier = true
	plan, _, err := h.svc.Create(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	h.hook("a:after", func(context.Context) error {
		h.exec(`UPDATE public.test_plan_world SET value = 'v2' WHERE key = 'k'`)
		return nil
	})
	done, err := h.apply(p, plan.ID)
	if err != nil || done.State != plans.StatePartiallyApplied || done.OutcomeCode != plans.CodeStaleState {
		t.Fatalf("apply: %v %s %s", err, done.State, done.OutcomeCode)
	}
	if h.effects("a") != 1 || h.effects("b") != 0 {
		t.Fatalf("a=%d b=%d", h.effects("a"), h.effects("b"))
	}
}

// A plan is made only for a person who holds, now, what every step needs.
func TestAPlanIsRefusedForAPersonWhoLacksWhatAStepNeeds(t *testing.T) {
	h := newHarness(t)
	p := h.newPerson(adminaccess.RoleProjectAdministrator)
	_, _, err := h.svc.Create(context.Background(), h.newPlan(p, stepSpec{label: "a"}))
	if !errors.Is(err, plans.ErrNoAccess) {
		t.Fatalf("create without the permission: %v", err)
	}
	if h.scalar(`SELECT count(*) FROM elitea_auth.admin_plans`) != 0 {
		t.Fatal("a plan was stored")
	}
}
