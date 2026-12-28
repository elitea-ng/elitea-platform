package governance

import (
	"context"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/failmode"
)

// A member who has no budget row of their own is admitted: nothing caps them.
func TestCheckBudget_MemberWithoutBudgetRowIsAdmitted(t *testing.T) {
	nc := newFakeNATS()
	gs := newStore(nc, &fakeDB{rowErr: failmode.ErrNoBudgetRow})
	scopeID := failmode.UserScopeID(testProject, objectids.UserIDFromTestNumber(5))

	dec, err := gs.CheckBudget(context.Background(), testProject, failmode.ScopeUser, scopeID, testPeriod, 0)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if dec.Verdict != failmode.Allow || dec.Budgeted {
		t.Fatalf("a member without a budget row got %+v, want Allow and not budgeted", dec)
	}
}

// A member scope id that names no member is not "no budget row": the request
// is not admitted on the strength of it.
func TestCheckBudget_UnreadableMemberScopeIsNeverAdmitted(t *testing.T) {
	for _, scopeID := range []string{
		"not-a-key",
		testProject.String() + ":5",
		testProject.String() + ":0000000A-0000-0000-0000-000000000005",
		testProject.String() + ":00000000-0000-0000-0000-000000000000",
	} {
		gs := newStore(newFakeNATS(), &fakeDB{rowErr: failmode.ErrNoBudgetRow})
		dec, err := gs.CheckBudget(context.Background(), testProject, failmode.ScopeUser, scopeID, testPeriod, 0)
		if err == nil && dec.Verdict == failmode.Allow {
			t.Fatalf("scope id %q was admitted", scopeID)
		}
	}
}
