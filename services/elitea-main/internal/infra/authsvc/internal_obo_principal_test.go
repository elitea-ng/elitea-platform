package authsvc

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
)

func TestPrincipalValidatorInternalOBOUsesActiveUserLookupAndPreservesCredentialKindRun(t *testing.T) {
	t.Parallel()

	validator := &PrincipalValidator{queries: principalQueriesStub{
		activePAT: func(context.Context, objectids.TokenID) (sqlcgen.GetActivePATPrincipalByIDRow, error) {
			t.Fatal("internal_obo principal with empty TokenID must not query active PAT rows")
			return sqlcgen.GetActivePATPrincipalByIDRow{}, pgx.ErrNoRows
		},
		activeUser: func(_ context.Context, userID objectids.UserID) (sqlcgen.GetActiveUserPrincipalByIDRow, error) {
			if userID == objectids.UserIDFromTestNumber(99) {
				return sqlcgen.GetActiveUserPrincipalByIDRow{}, pgx.ErrNoRows
			}
			return sqlcgen.GetActiveUserPrincipalByIDRow{
				UserID: userID,
				Email:  "builder@example.test",
			}, nil
		},
	}}

	active, err := validator.ValidatePrincipal(context.Background(), auth.User{
		ID:             objectids.UserIDFromTestNumber(42).String(),
		UserID:         objectids.UserIDFromTestNumber(42).String(),
		AuthType:       "internal_obo",
		CredentialKind: auth.CredentialKindRun,
	})
	if err != nil {
		t.Fatalf("active internal_obo principal unexpectedly refused: %v", err)
	}
	if active.ID != objectids.UserIDFromTestNumber(42).String() || active.UserID != objectids.UserIDFromTestNumber(42).String() || active.CredentialKind != auth.CredentialKindRun {
		t.Fatalf("unexpected resolved principal: %+v", active)
	}
	if active.Email != "builder@example.test" {
		t.Fatalf("resolved email = %q, want authoritative email", active.Email)
	}

	// Suspended user fails closed with ErrPrincipalInactive.
	_, err = validator.ValidatePrincipal(context.Background(), auth.User{
		ID:             objectids.UserIDFromTestNumber(99).String(),
		UserID:         objectids.UserIDFromTestNumber(99).String(),
		AuthType:       "internal_obo",
		CredentialKind: auth.CredentialKindRun,
	})
	if !errors.Is(err, ErrPrincipalInactive) {
		t.Fatalf("expected ErrPrincipalInactive for suspended internal_obo user, got %v", err)
	}
}
