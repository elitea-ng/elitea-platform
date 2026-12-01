package api

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

// nativeFormApprovalRefused is the rule of the native consent page for a
// Form session (ADR-0059 R2.15): while break_glass.refuse_form_admin applies,
// a Form session does not approve a native sign-in. Nil without a pool.
func nativeFormApprovalRefused(pool *pgxpool.Pool) func(context.Context) (bool, error) {
	if pool == nil {
		return nil
	}
	return func(ctx context.Context) (bool, error) {
		return adminaccess.FormAdministrationRefused(ctx, pool)
	}
}
