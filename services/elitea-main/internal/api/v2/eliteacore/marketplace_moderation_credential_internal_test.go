package eliteacore

import (
	"context"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacyrbac"
)

// moderationCredentialResolver is the production rule
// (legacyrbac.AdministrationSet) over an owner who holds `admin`.
type moderationCredentialResolver struct{}

func (moderationCredentialResolver) ResolvePermissions(
	_ context.Context, principal auth.User, _ string, _ string,
) (auth.PermissionResolution, error) {
	owner := []string{adminaccess.AdminAuthUsers, adminaccess.RuntimeAdminPublishedAgents, adminaccess.PlatformMaintenanceManage}
	return auth.PermissionResolution{
		UserID:      objectids.UserIDFromTestNumber(1),
		Permissions: legacyrbac.AdministrationSet(principal.CredentialKind, legacyrbac.TokenAdminAccess{}, owner),
	}, nil
}

// A native device session of an administrator keeps Marketplace moderation
// (ADR-0059 decision 7, "Native sessions"; R1.2a); a run token, a `none`
// token and a principal no authenticating site built do not.
func TestANativeSessionOfAnAdministratorKeepsMarketplaceModeration(t *testing.T) {
	handler := NewHandler(nil, WithPermissionResolver(moderationCredentialResolver{}))
	for _, tc := range []struct {
		user auth.User
		want bool
	}{
		{auth.User{ID: objectids.TokenIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String(), TokenID: objectids.TokenIDFromTestNumber(5).String(), NativeClientID: "mobile", CredentialKind: auth.CredentialKindNative}, true},
		{auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String(), CredentialKind: auth.CredentialKindForm}, true},
		{auth.User{ID: objectids.TokenIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String(), TokenID: objectids.TokenIDFromTestNumber(6).String(), CredentialKind: auth.CredentialKindRun}, false},
		{auth.User{ID: objectids.TokenIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String(), TokenID: objectids.TokenIDFromTestNumber(7).String(), CredentialKind: auth.CredentialKindToken}, false},
		{auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()}, false},
	} {
		ctx := auth.ContextWithUser(context.Background(), tc.user)
		if got := handler.holdsModerationPermission(ctx); got != tc.want {
			t.Errorf("kind %q: moderation %v, want %v", tc.user.CredentialKind, got, tc.want)
		}
	}
}
