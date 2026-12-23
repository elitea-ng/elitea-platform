package adminmcp

import (
	"context"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

// AdmitResource is the nativeauth.ResourceAdmission of this endpoint: the
// surface is on, the person is not the reserved break-glass account and holds
// no active elevation (ADR-0064 decision 4). The token endpoint asks it inside
// the transaction that issues, and the endpoint asks it on every call, so an
// elevation that starts closes both at once. A resource other than this one
// has no rule here, so it is refused.
func AdmitResource(ctx context.Context, q nativeauth.Querier, resource nativeauth.Resource, person nativeauth.ResourcePerson) error {
	if resource.Path != nativeauth.AdminMCPPath || !agenticadmin.SettingsIn(ctx, q).Enabled {
		return nativeauth.ErrResourceDisabled
	}
	if adminaccess.IsReservedBreakGlassEmail(person.Email) {
		return nativeauth.ErrReservedAccount
	}
	elevated, err := adminaccess.ActiveElevation(ctx, q, person.UserID, person.At)
	if err != nil {
		return err
	}
	if elevated {
		return nativeauth.ErrElevationActive
	}
	return nil
}
