// Package formsignin records a Form sign-in by an administrator while an
// identity provider is configured (ADR-0059 R2.15, issue 2529): one
// admin.elevation event with the action local_admin_signin, in the
// transaction that creates the session.
//
// It is a package of its own because it reads the roles of the
// administration mode: only the composition root (internal/authcomposition)
// imports it, so the packages the internal listener reaches never name that
// mode (internal/transport TestInternalHandlersNeverResolveTheAdministrationMode).
package formsignin

import (
	"context"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// AppenderSource is the security audit source of the local_admin_signin
// event.
const AppenderSource = "elitea-main/form-sign-in"

// holdsAdministrationRole answers whether the person holds a role of the
// administration mode at this moment.
func holdsAdministrationRole(ctx context.Context, tx pgx.Tx, userID objectids.UserID) (bool, error) {
	var holds bool
	if err := tx.QueryRow(ctx, `
SELECT EXISTS (
    SELECT 1 FROM public.auth_core__user_role AS assignment
    JOIN public.auth_core__role AS role ON role.id = assignment.role_id AND role.mode = $2
    WHERE assignment.user_id = $1)`, userID, adminaccess.ModeAdministration).Scan(&holds); err != nil {
		return false, fmt.Errorf("read the administration roles of the person: %w", err)
	}
	return holds, nil
}

// Record writes the local_admin_signin event of a Form sign-in on tx, the
// transaction that creates the session, when an identity provider is
// configured and the person holds an administration role at this moment.
// Otherwise it writes nothing. An error means the caller rolls the sign-in
// back: the sign-in does not happen without its evidence (decision 5, "Fail
// closed on audit").
func Record(ctx context.Context, tx pgx.Tx, appender securityaudit.Appender, userID objectids.UserID, sessionRef int64) error {
	if !userID.Valid() {
		return nil
	}
	configured, err := adminaccess.IdentityProviderConfigured(ctx, tx)
	if err != nil || !configured {
		return err
	}
	holds, err := holdsAdministrationRole(ctx, tx, userID)
	if err != nil || !holds {
		return err
	}
	event := adminaccess.ElevationEvent{
		Action:      securityaudit.ElevationLocalAdminSignin,
		Source:      securityaudit.ElevationSourceConsole,
		UserID:      userID,
		ActorUserID: userID,
	}
	if sessionRef > 0 {
		event.AuthenticationRef = "browser_session:" + strconv.FormatInt(sessionRef, 10)
	}
	return adminaccess.AppendElevationEvent(ctx, tx, appender, event)
}

// Recorder is Record with a production appender, as the Form session
// store's sign-in hook takes it. An appender that cannot be built fails
// every sign-in it would record, never silently.
func Recorder() func(ctx context.Context, tx pgx.Tx, userID objectids.UserID, sessionRef int64) error {
	var appender securityaudit.Appender
	if postgres, err := securityaudit.NewPostgresAppender(AppenderSource); err == nil {
		appender = postgres
	} else {
		appender = securityaudit.FailingAppender{Err: err}
	}
	return func(ctx context.Context, tx pgx.Tx, userID objectids.UserID, sessionRef int64) error {
		return Record(ctx, tx, appender, userID, sessionRef)
	}
}
