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

func TestInactiveErrorUsesStorageNeutralAuthContract(t *testing.T) {
	t.Parallel()

	if ErrPrincipalInactive != auth.ErrPrincipalInactive {
		t.Fatalf("ErrPrincipalInactive = %v, want storage-neutral %v", ErrPrincipalInactive, auth.ErrPrincipalInactive)
	}
}

type principalQueriesStub struct {
	activePAT  func(context.Context, objectids.TokenID) (sqlcgen.GetActivePATPrincipalByIDRow, error)
	activeUser func(context.Context, objectids.UserID) (sqlcgen.GetActiveUserPrincipalByIDRow, error)
}

func (s principalQueriesStub) GetActivePATPrincipalByID(
	ctx context.Context,
	tokenID objectids.TokenID,
) (sqlcgen.GetActivePATPrincipalByIDRow, error) {
	if s.activePAT == nil {
		return sqlcgen.GetActivePATPrincipalByIDRow{}, pgx.ErrNoRows
	}
	return s.activePAT(ctx, tokenID)
}

func (s principalQueriesStub) GetActiveUserPrincipalByID(
	ctx context.Context,
	userID objectids.UserID,
) (sqlcgen.GetActiveUserPrincipalByIDRow, error) {
	if s.activeUser == nil {
		return sqlcgen.GetActiveUserPrincipalByIDRow{}, pgx.ErrNoRows
	}
	return s.activeUser(ctx, userID)
}

func TestPrincipalValidatorTokenCrossChecksOwnerDespiteNumericIDCollision(t *testing.T) {
	validator := &PrincipalValidator{queries: principalQueriesStub{
		activePAT: func(_ context.Context, tokenID objectids.TokenID) (sqlcgen.GetActivePATPrincipalByIDRow, error) {
			if tokenID != objectids.TokenIDFromTestNumber(42) {
				t.Fatalf("token row ID = %s, want 42", tokenID)
			}
			// Token row 42 deliberately belongs to user 7. The user table may
			// also contain row 42; it must never be inferred as this token's owner.
			return sqlcgen.GetActivePATPrincipalByIDRow{
				TokenID: objectids.TokenIDFromTestNumber(42),
				UserID:  objectids.UserIDFromTestNumber(7),
				Email:   "owner@example.test",
			}, nil
		},
	}}

	got, err := validator.ValidatePrincipal(context.Background(), auth.User{
		ID:       objectids.TokenIDFromTestNumber(42).String(),
		TokenID:  objectids.TokenIDFromTestNumber(42).String(),
		UserID:   objectids.UserIDFromTestNumber(7).String(),
		Email:    "-",
		AuthType: "token",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != objectids.UserIDFromTestNumber(7).String() || got.TokenID != objectids.TokenIDFromTestNumber(42).String() || got.UserID != objectids.UserIDFromTestNumber(7).String() {
		t.Fatalf("resolved principal = %+v", got)
	}
	if got.Email != "owner@example.test" {
		t.Fatalf("resolved email = %q, want authoritative database email", got.Email)
	}
}

func TestPrincipalValidatorRejectsMismatchedClaimedTokenOwner(t *testing.T) {
	validator := &PrincipalValidator{queries: principalQueriesStub{
		activePAT: func(context.Context, objectids.TokenID) (sqlcgen.GetActivePATPrincipalByIDRow, error) {
			return sqlcgen.GetActivePATPrincipalByIDRow{
				TokenID: objectids.TokenIDFromTestNumber(42),
				UserID:  objectids.UserIDFromTestNumber(7),
				Email:   "owner@example.test",
			}, nil
		},
	}}

	_, err := validator.ValidatePrincipal(context.Background(), auth.User{
		ID:       objectids.TokenIDFromTestNumber(42).String(),
		TokenID:  objectids.TokenIDFromTestNumber(42).String(),
		UserID:   objectids.UserIDFromTestNumber(42).String(),
		AuthType: "token",
	})
	if !errors.Is(err, ErrPrincipalInactive) {
		t.Fatalf("error = %v, want ErrPrincipalInactive", err)
	}
}

func TestPrincipalValidatorRejectsIncompleteCachedTokenBeforeLookup(t *testing.T) {
	// Row 42 may exist in both auth_core__token and auth_core__user. An old
	// cache entry containing only the compatibility ID must not select either
	// interpretation, and a partially upgraded entry is equally untrusted.
	for _, test := range []struct {
		name      string
		principal auth.User
	}{
		{
			name:      "ID-only stale cache with numeric collision",
			principal: auth.User{ID: objectids.TokenIDFromTestNumber(42).String(), AuthType: "token"},
		},
		{
			name:      "owner ID without token ID",
			principal: auth.User{ID: objectids.TokenIDFromTestNumber(42).String(), UserID: objectids.UserIDFromTestNumber(42).String(), AuthType: "token"},
		},
		{
			name:      "token ID without owner ID",
			principal: auth.User{ID: objectids.TokenIDFromTestNumber(42).String(), TokenID: objectids.TokenIDFromTestNumber(42).String(), AuthType: "token"},
		},
		{
			name:      "typed token ID without auth type or owner ID",
			principal: auth.User{ID: objectids.TokenIDFromTestNumber(42).String(), TokenID: objectids.TokenIDFromTestNumber(42).String()},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			validator := &PrincipalValidator{queries: principalQueriesStub{
				activePAT: func(context.Context, objectids.TokenID) (sqlcgen.GetActivePATPrincipalByIDRow, error) {
					calls++
					return sqlcgen.GetActivePATPrincipalByIDRow{}, pgx.ErrNoRows
				},
				activeUser: func(context.Context, objectids.UserID) (sqlcgen.GetActiveUserPrincipalByIDRow, error) {
					calls++
					return sqlcgen.GetActiveUserPrincipalByIDRow{}, pgx.ErrNoRows
				},
			}}

			_, err := validator.ValidatePrincipal(context.Background(), test.principal)
			if !errors.Is(err, ErrPrincipalInactive) {
				t.Fatalf("error = %v, want ErrPrincipalInactive", err)
			}
			if calls != 0 {
				t.Fatalf("database lookups = %d, want 0 for incomplete token principal", calls)
			}
		})
	}
}

func TestPrincipalValidatorUsesAuthoritativeActiveUserAttributes(t *testing.T) {
	validator := &PrincipalValidator{queries: principalQueriesStub{
		activeUser: func(_ context.Context, userID objectids.UserID) (sqlcgen.GetActiveUserPrincipalByIDRow, error) {
			if userID != objectids.UserIDFromTestNumber(7) {
				t.Fatalf("user ID = %s, want 7", userID)
			}
			return sqlcgen.GetActiveUserPrincipalByIDRow{
				UserID: objectids.UserIDFromTestNumber(7),
				Email:  "owner@example.test",
			}, nil
		},
	}}

	got, err := validator.ValidatePrincipal(context.Background(), auth.User{
		ID:       objectids.UserIDFromTestNumber(42).String(),
		UserID:   objectids.UserIDFromTestNumber(7).String(),
		Email:    "untrusted@example.test",
		AuthType: "session",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != objectids.UserIDFromTestNumber(7).String() || got.UserID != objectids.UserIDFromTestNumber(7).String() || got.Email != "owner@example.test" {
		t.Fatalf("resolved principal = %+v", got)
	}
}

func TestPrincipalValidatorRejectsSuspendedOrMissingUser(t *testing.T) {
	validator := &PrincipalValidator{queries: principalQueriesStub{}}

	_, err := validator.ValidatePrincipal(
		context.Background(),
		auth.User{ID: objectids.UserIDFromTestNumber(7).String(), UserID: objectids.UserIDFromTestNumber(7).String(), AuthType: "session"},
	)
	if !errors.Is(err, ErrPrincipalInactive) {
		t.Fatalf("error = %v, want ErrPrincipalInactive", err)
	}
}

func TestPrincipalValidatorRejectsIDsOutsideBaselineDatabaseRangeBeforeLookup(t *testing.T) {
	calls := 0
	validator := &PrincipalValidator{queries: principalQueriesStub{
		activeUser: func(context.Context, objectids.UserID) (sqlcgen.GetActiveUserPrincipalByIDRow, error) {
			calls++
			return sqlcgen.GetActiveUserPrincipalByIDRow{}, nil
		},
	}}

	_, err := validator.ValidatePrincipal(
		context.Background(),
		auth.User{ID: "00000000-0000-0000-0000-002147483648", UserID: "00000000-0000-0000-0000-002147483648", AuthType: "session"},
	)
	if !errors.Is(err, ErrPrincipalInactive) {
		t.Fatalf("error = %v, want ErrPrincipalInactive", err)
	}
	if calls != 0 {
		t.Fatalf("database lookups = %d, want 0", calls)
	}
}

// The token's project binding is reloaded with the principal, so a token
// authenticated through a forwarded projection carries the same binding as the
// same token presented as a bearer. Storage is the only source: a binding the
// incoming principal claims is replaced by what the row says.
func TestPrincipalValidatorReloadsTokenProjectBinding(t *testing.T) {
	bound := objectids.PGOpt(projectIDAddress(5))
	cases := []struct {
		name       string
		row        sqlcgen.GetActivePATPrincipalByIDRow
		claimed    *objectids.ProjectID
		wantID     *objectids.ProjectID
		wantActive *bool
	}{
		{
			name:       "bound to an active project",
			row:        sqlcgen.GetActivePATPrincipalByIDRow{TokenID: objectids.TokenIDFromTestNumber(42), UserID: objectids.UserIDFromTestNumber(7), ProjectID: bound, BoundProjectActive: true},
			wantID:     ptr(objectids.ProjectIDFromTestNumber(5)),
			wantActive: ptr(true),
		},
		{
			name:       "bound to a suspended project",
			row:        sqlcgen.GetActivePATPrincipalByIDRow{TokenID: objectids.TokenIDFromTestNumber(42), UserID: objectids.UserIDFromTestNumber(7), ProjectID: bound, BoundProjectActive: false},
			wantID:     ptr(objectids.ProjectIDFromTestNumber(5)),
			wantActive: ptr(false),
		},
		{
			name:    "unbound row replaces a claimed binding",
			row:     sqlcgen.GetActivePATPrincipalByIDRow{TokenID: objectids.TokenIDFromTestNumber(42), UserID: objectids.UserIDFromTestNumber(7)},
			claimed: ptr(objectids.ProjectIDFromTestNumber(9)),
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			validator := &PrincipalValidator{queries: principalQueriesStub{
				activePAT: func(context.Context, objectids.TokenID) (sqlcgen.GetActivePATPrincipalByIDRow, error) {
					return testCase.row, nil
				},
			}}
			got, err := validator.ValidatePrincipal(context.Background(), auth.User{
				ID: objectids.TokenIDFromTestNumber(42).String(), TokenID: objectids.TokenIDFromTestNumber(42).String(), UserID: objectids.UserIDFromTestNumber(7).String(), AuthType: "token", TokenProjectID: testCase.claimed,
			})
			if err != nil {
				t.Fatal(err)
			}
			if !equalPointer(got.TokenProjectID, testCase.wantID) || !equalPointer(got.TokenProjectActive, testCase.wantActive) {
				t.Fatalf("binding = (%v, %v), want (%v, %v)",
					deref(got.TokenProjectID), deref(got.TokenProjectActive), deref(testCase.wantID), deref(testCase.wantActive))
			}
			if want := testCase.wantActive != nil && !*testCase.wantActive; got.BoundProjectRefused() != want {
				t.Fatalf("BoundProjectRefused() = %v, want %v", got.BoundProjectRefused(), want)
			}
		})
	}
}

func ptr[T any](value T) *T { return &value }

func equalPointer[T comparable](left, right *T) bool {
	if left == nil || right == nil {
		return left == right
	}
	return *left == *right
}

func deref[T any](value *T) any {
	if value == nil {
		return nil
	}
	return *value
}
