package plans_test

// The end of a person closes the person's open plans and nobody else's
// (ADR-0064 section 11): through the leaf the plan store and the end of an account
// share, and through every way an account ends.

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/planexpiry"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
)

func TestExpiringOnePersonsPlansLeavesAnotherPersonsOpen(t *testing.T) {
	h := newHarness(t)
	a, b := h.newPerson(adminaccess.RoleLLMManager), h.newPerson(adminaccess.RoleLLMManager)
	planA, planB := h.make(a, "a"), h.make(b, "b")
	n, err := planexpiry.ExpireOpen(context.Background(), h.pool, plans.CodePersonSuspended, a.UserID.String())
	if err != nil || n != 1 {
		t.Fatalf("expired %d plans: %v", n, err)
	}
	if h.state0(planA.ID) != "expired" || h.text(`SELECT outcome_code FROM elitea_auth.admin_plans WHERE id = $1`, planA.ID) != plans.CodePersonSuspended {
		t.Fatalf("the plan of the person is %s", h.state0(planA.ID))
	}
	if h.state0(planB.ID) != "ready" {
		t.Fatalf("the plan of another person is %s", h.state0(planB.ID))
	}
	if h.scalar(`SELECT count(*) FROM elitea_auth.admin_plan_payloads WHERE plan_id = $1`, planA.ID) != 0 ||
		h.scalar(`SELECT count(*) FROM elitea_auth.admin_plan_payloads WHERE plan_id = $1`, planB.ID) != 1 {
		t.Fatal("the payloads are not those of the plans that closed")
	}
}

// A suspension, a removal and a SCIM deactivation all end the person's open
// plans with person_suspended; another person's plan stays open.
func TestEveryEndOfAnAccountExpiresThatPersonsOpenPlans(t *testing.T) {
	for _, reason := range []string{adminaccess.ElevationEndUserSuspended, adminaccess.ElevationEndUserDeleted, adminaccess.ElevationEndSCIMDeactivated} {
		t.Run(reason, func(t *testing.T) {
			h := newHarness(t)
			a, b := h.newPerson(adminaccess.RoleLLMManager), h.newPerson(adminaccess.RoleLLMManager)
			planA, planB := h.make(a, "a"), h.make(b, "b")
			if err := pgx.BeginFunc(context.Background(), h.pool, func(tx pgx.Tx) error {
				_, err := adminaccess.RevokePersonAccess(context.Background(), tx, a.UserID, adminaccess.PersonAccessEnd{ElevationEnd: reason})
				return err
			}); err != nil {
				t.Fatalf("end the account: %v", err)
			}
			if h.state0(planA.ID) != "expired" || h.text(`SELECT outcome_code FROM elitea_auth.admin_plans WHERE id = $1`, planA.ID) != plans.CodePersonSuspended {
				t.Fatalf("after %s the plan of the person is %s", reason, h.state0(planA.ID))
			}
			if h.state0(planB.ID) != "ready" {
				t.Fatalf("after %s the plan of another person is %s", reason, h.state0(planB.ID))
			}
		})
	}
}
