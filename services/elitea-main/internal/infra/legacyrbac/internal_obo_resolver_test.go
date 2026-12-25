package legacyrbac

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

type oboProjectStore struct {
	suspended bool
}

type oboIntRow struct {
	val int64
	err error
}

func (r oboIntRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	switch d := dest[0].(type) {
	case *int64:
		*d = r.val
	case *bool:
		*d = false
	default:
		return errors.New("unexpected scan target")
	}
	return nil
}

func (s *oboProjectStore) Query(_ context.Context, statement string, args ...any) (pgx.Rows, error) {
	if strings.Contains(statement, "auth_core__token") {
		return nil, errors.New("internal_obo principal with empty TokenID must not query auth_core__token")
	}
	return &stringRows{rows: [][]*string{{text("models.applications.version.update")}}}, nil
}

func (s *oboProjectStore) QueryRow(_ context.Context, statement string, args ...any) pgx.Row {
	if strings.Contains(statement, "auth_core__token") {
		return oboIntRow{err: errors.New("internal_obo must not query auth_core__token")}
	}
	if strings.Contains(statement, "auth_core__user") {
		if s.suspended {
			return oboIntRow{err: pgx.ErrNoRows}
		}
		return activeUserRow{id: objectids.UserIDFromTestNumber(42)}
	}
	// project active check
	return oboIntRow{val: 7}
}

func TestPostgresResolverInternalOBOResolvesProjectAndEmptyAdmin(t *testing.T) {
	t.Parallel()

	principal := auth.User{
		ID:             objectids.UserIDFromTestNumber(42).String(),
		UserID:         objectids.UserIDFromTestNumber(42).String(),
		AuthType:       "internal_obo",
		CredentialKind: auth.CredentialKindRun,
	}

	resolver := &PostgresResolver{store: &oboProjectStore{}}
	res, err := resolver.ResolvePermissions(context.Background(), principal, auth.PermissionModeDefault, "00000000-0000-0000-0000-000000000007")
	if err != nil {
		t.Fatalf("ResolvePermissions(default) for internal_obo failed: %v", err)
	}
	if !slices.Contains(res.Permissions, "models.applications.version.update") {
		t.Fatalf("expected project permissions for active internal_obo user, got %v", res.Permissions)
	}

	adminRes, err := resolver.ResolvePermissions(context.Background(), principal, auth.PermissionModeAdministration, "")
	if err != nil {
		t.Fatalf("ResolvePermissions(admin) failed: %v", err)
	}
	if len(adminRes.Permissions) != 0 {
		t.Fatalf("CredentialKindRun must keep empty admin permissions, got %v", adminRes.Permissions)
	}

	suspended := &PostgresResolver{store: &oboProjectStore{suspended: true}}
	if _, err := suspended.ResolvePermissions(context.Background(), principal, auth.PermissionModeDefault, "00000000-0000-0000-0000-000000000007"); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("expected ErrPermissionDenied for suspended internal_obo user, got %v", err)
	}
}
