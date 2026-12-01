package adminaccess

// Form sign-in by an administrator beside single sign-on (ADR-0059 decision
// 5, "Emergency mechanisms that exist today"; decision 7, the credentials
// table; owner decision 12; story R2.15, issue 2529).
//
// In a Form-only deployment Form is the sign-in plane and nothing here
// applies. Beside single sign-on, a Form session of a person who holds an
// administration role is a standing local-password door: no reason, no
// expiry, no review. It keeps working on upgrade, so that nobody is locked
// out, but:
//
//   - each such sign-in writes one admin.elevation event with the action
//     local_admin_signin, in the transaction that creates the session
//     (RecordLocalAdminSignIn); R2.4 derives access.admin_local_signin from
//     it;
//   - the key break_glass.refuse_form_admin (default off) makes a Form
//     session resolve the empty administration set while an identity
//     provider is enabled (FormAdministrationRefused, applied in the
//     resolver, so every gate sees it);
//   - the posture list warns while the key is off, an identity provider is
//     enabled, Form sign-in is on and a sealed credential can be used
//     (checkFormAdminBesideSingleSignOn).
//
// "An identity provider is enabled" is one predicate
// (IdentityProviderEnabled): OIDC configured from the environment, or an
// enabled row of elitea_auth.identity_providers. The row is read per call,
// so enabling or disabling a provider in the console moves the answer with
// no restart.

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// BreakGlassSection is the Configuration section that holds
// BreakGlassRefuseFormAdminKey (platformconfig.SectionBreakGlass).
const BreakGlassSection = "break_glass"

// BreakGlassRefuseFormAdminKey is the key of the break_glass section that
// makes a Form session resolve the empty administration set while an
// identity provider is enabled. Default off (owner decision 12).
const BreakGlassRefuseFormAdminKey = "refuse_form_admin"

// LocalSignInAppenderSource is the security audit source of the
// local_admin_signin event.
const LocalSignInAppenderSource = "elitea-main/form-sign-in"

// SignInPlanes is the sign-in configuration Main started with: what the
// database cannot answer.
type SignInPlanes struct {
	// SingleSignOnFromEnvironment: OIDC is configured from the environment
	// (OIDC_ISSUER_URL).
	SingleSignOnFromEnvironment bool
	// FormSignIn: the Form plane signs people in (ELITEA_FORM_LOGIN_ENABLED).
	FormSignIn bool
}

// signInPlanes is set once by the composition root before Main serves, the
// way provisionalgrants.Enable is: the resolver is built at many call sites
// and has no constructor option for it. The zero value is "no single sign-on
// from the environment, no Form sign-in".
var signInPlanes atomic.Pointer[SignInPlanes]

// SetSignInPlanes records the sign-in configuration Main started with.
func SetSignInPlanes(planes SignInPlanes) { signInPlanes.Store(&planes) }

// CurrentSignInPlanes answers what SetSignInPlanes recorded.
func CurrentSignInPlanes() SignInPlanes {
	if planes := signInPlanes.Load(); planes != nil {
		return *planes
	}
	return SignInPlanes{}
}

// undefinedTable reports PostgreSQL 42P01: a database without a table yet.
func undefinedTable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42P01"
}

// IdentityProviderEnabled answers whether an identity provider is enabled:
// OIDC from the environment, or an enabled row of
// elitea_auth.identity_providers. A database without the table has no
// stored provider (as storedIdentityProvidersAtBoot reads it).
func IdentityProviderEnabled(ctx context.Context, db Querier) (bool, error) {
	if CurrentSignInPlanes().SingleSignOnFromEnvironment {
		return true, nil
	}
	var enabled bool
	err := db.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM elitea_auth.identity_providers WHERE enabled)`).Scan(&enabled)
	if undefinedTable(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("look for an enabled identity provider: %w", err)
	}
	return enabled, nil
}

// refuseFormAdminSet answers the stored break_glass.refuse_form_admin. A
// value that is not true (absent, false, or of another type) is off, as
// platformconfig.Values.Bool reads it. A database without the table never
// saved the key.
func refuseFormAdminSet(ctx context.Context, db Querier) (bool, error) {
	var on bool
	err := db.QueryRow(ctx, `
SELECT COALESCE(bool_or(value = 'true'::jsonb), false)
FROM centry.platform_config WHERE section = $1 AND key = $2`,
		BreakGlassSection, BreakGlassRefuseFormAdminKey).Scan(&on)
	if undefinedTable(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read break_glass.%s: %w", BreakGlassRefuseFormAdminKey, err)
	}
	return on, nil
}

// FormAdministrationRefused answers whether a Form session resolves the
// empty administration set: break_glass.refuse_form_admin is on AND an
// identity provider is enabled. With the key off it reads one row; a
// Form-only deployment keeps its administration set whatever the key says.
func FormAdministrationRefused(ctx context.Context, db Querier) (bool, error) {
	on, err := refuseFormAdminSet(ctx, db)
	if err != nil || !on {
		return false, err
	}
	return IdentityProviderEnabled(ctx, db)
}

// holdsAdministrationRole answers whether the person holds a role of the
// administration mode at this moment.
func holdsAdministrationRole(ctx context.Context, db Querier, userID int64) (bool, error) {
	var holds bool
	if err := db.QueryRow(ctx, `
SELECT EXISTS (
    SELECT 1 FROM public.auth_core__user_role AS assignment
    JOIN public.auth_core__role AS role ON role.id = assignment.role_id AND role.mode = $2
    WHERE assignment.user_id = $1)`, userID, ModeAdministration).Scan(&holds); err != nil {
		return false, fmt.Errorf("read the administration roles of the person: %w", err)
	}
	return holds, nil
}

// RecordLocalAdminSignIn writes the local_admin_signin event of a Form
// sign-in on tx, the transaction that creates the session, when an identity
// provider is enabled and the person holds an administration role at this
// moment. Otherwise it writes nothing. An error means the caller rolls the
// sign-in back: the sign-in does not happen without its evidence (decision
// 5, "Fail closed on audit").
func RecordLocalAdminSignIn(ctx context.Context, tx pgx.Tx, appender securityaudit.Appender, userID, sessionRef int64) error {
	if userID <= 0 {
		return nil
	}
	enabled, err := IdentityProviderEnabled(ctx, tx)
	if err != nil || !enabled {
		return err
	}
	holds, err := holdsAdministrationRole(ctx, tx, userID)
	if err != nil || !holds {
		return err
	}
	return AppendElevationEvent(ctx, tx, appender, ElevationEvent{
		Action:            securityaudit.ElevationLocalAdminSignin,
		Source:            securityaudit.ElevationSourceConsole,
		UserID:            userID,
		ActorUserID:       userID,
		AuthenticationRef: sessionAuthenticationRef(sessionRef),
	})
}

// LocalAdminSignInRecorder is RecordLocalAdminSignIn with a production
// appender, as the Form session store's sign-in hook takes it. An appender
// that cannot be built fails every sign-in it would record, never silently.
func LocalAdminSignInRecorder() func(ctx context.Context, tx pgx.Tx, userID, sessionRef int64) error {
	var appender securityaudit.Appender
	if postgres, err := securityaudit.NewPostgresAppender(LocalSignInAppenderSource); err == nil {
		appender = postgres
	} else {
		appender = securityaudit.FailingAppender{Err: err}
	}
	return func(ctx context.Context, tx pgx.Tx, userID, sessionRef int64) error {
		return RecordLocalAdminSignIn(ctx, tx, appender, userID, sessionRef)
	}
}

// PostureFormAdminBesideSingleSignOn is the id of the posture check of R2.15.
const PostureFormAdminBesideSingleSignOn = "form_admin_beside_single_sign_on"

// usableSealedCredentials counts the sealed credentials the sealed sign-in
// could take now: not used, not revoked, not expired. A database without
// the table has none.
func usableSealedCredentials(ctx context.Context, s PostureSources) (int, error) {
	var count int
	err := s.DB.QueryRow(ctx, `
SELECT count(*) FROM elitea_auth.sealed_credentials
WHERE used_at IS NULL AND revoked_at IS NULL AND expires_at > $1::timestamptz`, s.now().UTC()).Scan(&count)
	if undefinedTable(err) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("count the usable sealed credentials: %w", err)
	}
	return count, nil
}

// warn: Form sign-in is on, an identity provider is enabled,
// break_glass.refuse_form_admin is off and a sealed credential can be used.
// The local password of an administrator is then a standing door beside a
// governed emergency path. Without a sealed credential the check passes:
// Form may be the only way in when the identity provider is down, so the
// list does not recommend closing it (owner decision 12).
func checkFormAdminBesideSingleSignOn(ctx context.Context, s PostureSources) (PostureFinding, error) {
	if !CurrentSignInPlanes().FormSignIn {
		return PostureFinding{Pass: true, Text: "Form sign-in is off."}, nil
	}
	enabled, err := IdentityProviderEnabled(ctx, s.DB)
	if err != nil {
		return PostureFinding{}, err
	}
	if !enabled {
		return PostureFinding{Pass: true, Text: "No identity provider is enabled: Form sign-in is the sign-in plane."}, nil
	}
	refused, err := refuseFormAdminSet(ctx, s.DB)
	if err != nil {
		return PostureFinding{}, err
	}
	if refused {
		return PostureFinding{Pass: true, Text: "break_glass.refuse_form_admin is on: a Form session holds no " +
			"administration permission while an identity provider is enabled."}, nil
	}
	sealed, err := usableSealedCredentials(ctx, s)
	if err != nil {
		return PostureFinding{}, err
	}
	finding := PostureFinding{Pass: sealed == 0, Facts: PostureFacts{Count: sealed}}
	if finding.Pass {
		finding.Text = "Form sign-in is open to administrators beside single sign-on, and no sealed credential " +
			"can be used: Form may be the way in when the identity provider is down. Every such sign-in is recorded."
		return finding, nil
	}
	finding.Text = "Form sign-in is open to administrators beside single sign-on while " +
		counted(sealed, "sealed credential can", "sealed credentials can") + " be used: an administrator's local " +
		"password is a standing door with no reason, no expiry and no review. Switch on Refuse Form Administration " +
		"(break_glass.refuse_form_admin) in Configuration, Break-glass. Form sessions then keep working without " +
		"administration permissions, and the sealed path is the way in when the identity provider is down."
	return finding, nil
}
