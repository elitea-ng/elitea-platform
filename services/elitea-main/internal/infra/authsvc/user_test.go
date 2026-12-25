package authsvc

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
)

type currentUserQueriesStub struct {
	get func(context.Context, objectids.UserID) (sqlcgen.GetCurrentActiveAuthUserRow, error)
}

func (s currentUserQueriesStub) GetCurrentActiveAuthUser(
	ctx context.Context,
	userID objectids.UserID,
) (sqlcgen.GetCurrentActiveAuthUserRow, error) {
	if s.get == nil {
		return sqlcgen.GetCurrentActiveAuthUserRow{}, pgx.ErrNoRows
	}
	return s.get(ctx, userID)
}

func TestCurrentUserResolverUsesOwningUserAndPreservesNullableFields(t *testing.T) {
	lastLogin := time.Date(2026, time.July, 19, 12, 30, 0, 0, time.UTC)
	resolver := &CurrentUserResolver{queries: currentUserQueriesStub{
		get: func(_ context.Context, userID objectids.UserID) (sqlcgen.GetCurrentActiveAuthUserRow, error) {
			if userID != objectids.UserIDFromTestNumber(7) {
				t.Fatalf("user ID = %s, want 7", userID)
			}
			return sqlcgen.GetCurrentActiveAuthUserRow{
				ID:        objectids.UserIDFromTestNumber(7),
				Email:     stringPointer("owner@example.test"),
				Name:      nil,
				LastLogin: pgtype.Timestamp{Time: lastLogin, Valid: true},
				Suspended: false,
			}, nil
		},
	}}

	got, err := resolver.Resolve(context.Background(), auth.User{
		ID:       objectids.TokenIDFromTestNumber(42).String(),
		TokenID:  objectids.TokenIDFromTestNumber(42).String(),
		UserID:   objectids.UserIDFromTestNumber(7).String(),
		Email:    "untrusted@example.test",
		AuthType: "token",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != objectids.UserIDFromTestNumber(7) || got.Email == nil || *got.Email != "owner@example.test" || got.Name != nil {
		t.Fatalf("current user = %+v", got)
	}
	if got.LastLogin == nil || !got.LastLogin.Equal(lastLogin) {
		t.Fatalf("last login = %v, want %v", got.LastLogin, lastLogin)
	}
}

func TestCurrentUserResolverPreservesNullLastLogin(t *testing.T) {
	resolver := &CurrentUserResolver{queries: currentUserQueriesStub{
		get: func(context.Context, objectids.UserID) (sqlcgen.GetCurrentActiveAuthUserRow, error) {
			return sqlcgen.GetCurrentActiveAuthUserRow{ID: objectids.UserIDFromTestNumber(7)}, nil
		},
	}}

	got, err := resolver.Resolve(
		context.Background(),
		auth.User{ID: objectids.UserIDFromTestNumber(7).String(), UserID: objectids.UserIDFromTestNumber(7).String(), AuthType: "session"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if got.Email != nil || got.Name != nil || got.LastLogin != nil {
		t.Fatalf("nullable fields = email:%v name:%v last_login:%v", got.Email, got.Name, got.LastLogin)
	}
}

func TestCurrentUserResolverRejectsIncompleteTokenIdentityBeforeLookup(t *testing.T) {
	calls := 0
	resolver := &CurrentUserResolver{queries: currentUserQueriesStub{
		get: func(context.Context, objectids.UserID) (sqlcgen.GetCurrentActiveAuthUserRow, error) {
			calls++
			return sqlcgen.GetCurrentActiveAuthUserRow{}, nil
		},
	}}

	_, err := resolver.Resolve(
		context.Background(),
		auth.User{ID: objectids.TokenIDFromTestNumber(42).String(), TokenID: objectids.TokenIDFromTestNumber(42).String(), AuthType: "token"},
	)
	if !errors.Is(err, ErrCurrentUserUnavailable) {
		t.Fatalf("error = %v, want ErrCurrentUserUnavailable", err)
	}
	if calls != 0 {
		t.Fatalf("database lookups = %d, want 0", calls)
	}
}

func TestCurrentUserResolverRejectsMissingSuspendedOrMismatchedRows(t *testing.T) {
	for _, test := range []struct {
		name string
		row  sqlcgen.GetCurrentActiveAuthUserRow
		err  error
	}{
		{name: "missing", err: pgx.ErrNoRows},
		{name: "suspended", row: sqlcgen.GetCurrentActiveAuthUserRow{ID: objectids.UserIDFromTestNumber(7), Suspended: true}},
		{name: "mismatched row", row: sqlcgen.GetCurrentActiveAuthUserRow{ID: objectids.UserIDFromTestNumber(8)}},
	} {
		t.Run(test.name, func(t *testing.T) {
			resolver := &CurrentUserResolver{queries: currentUserQueriesStub{
				get: func(context.Context, objectids.UserID) (sqlcgen.GetCurrentActiveAuthUserRow, error) {
					return test.row, test.err
				},
			}}

			_, err := resolver.Resolve(
				context.Background(),
				auth.User{ID: objectids.UserIDFromTestNumber(7).String(), UserID: objectids.UserIDFromTestNumber(7).String(), AuthType: "session"},
			)
			if !errors.Is(err, ErrCurrentUserUnavailable) {
				t.Fatalf("error = %v, want ErrCurrentUserUnavailable", err)
			}
		})
	}
}

func TestCurrentUserResolverWrapsDatabaseFailure(t *testing.T) {
	databaseErr := errors.New("database unavailable")
	resolver := &CurrentUserResolver{queries: currentUserQueriesStub{
		get: func(context.Context, objectids.UserID) (sqlcgen.GetCurrentActiveAuthUserRow, error) {
			return sqlcgen.GetCurrentActiveAuthUserRow{}, databaseErr
		},
	}}

	_, err := resolver.Resolve(
		context.Background(),
		auth.User{ID: objectids.UserIDFromTestNumber(7).String(), UserID: objectids.UserIDFromTestNumber(7).String(), AuthType: "session"},
	)
	if !errors.Is(err, databaseErr) {
		t.Fatalf("error = %v, want wrapped database error", err)
	}
}

func TestCurrentUserResolverRejectsIDsOutsideBaselineDatabaseRange(t *testing.T) {
	resolver := &CurrentUserResolver{queries: currentUserQueriesStub{
		get: func(context.Context, objectids.UserID) (sqlcgen.GetCurrentActiveAuthUserRow, error) {
			t.Fatal("database lookup must not run")
			return sqlcgen.GetCurrentActiveAuthUserRow{}, nil
		},
	}}

	_, err := resolver.Resolve(
		context.Background(),
		auth.User{ID: "00000000-0000-0000-0000-002147483648", UserID: "00000000-0000-0000-0000-002147483648", AuthType: "session"},
	)
	if !errors.Is(err, ErrCurrentUserUnavailable) {
		t.Fatalf("error = %v, want ErrCurrentUserUnavailable", err)
	}
}

func stringPointer(value string) *string {
	return &value
}
