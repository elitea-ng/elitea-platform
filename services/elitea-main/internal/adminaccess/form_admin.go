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
//   - each Form sign-in of such a person while an identity provider is
//     configured writes one admin.elevation event with the action
//     local_admin_signin, in the transaction that creates the session
//     (RecordLocalAdminSignIn); R2.4 derives access.admin_local_signin from
//     it;
//   - the key break_glass.refuse_form_admin (default off) makes a Form
//     session resolve the empty administration set while single sign-on
//     serves (FormAdministrationRefused, applied in the resolver, so every
//     gate sees it);
//   - the posture list warns in the same state, with the key off and a
//     sealed credential that can repair the identity provider
//     (checkFormAdminBesideSingleSignOn).
//
// Which plane owns /auth is a boot decision (internal/api
// production_router.go): when the single sign-on plane is mounted, the Form
// sign-in routes are not, and only Form sessions issued before the restart
// still authenticate. When Main boots Form-only and a provider is enabled
// later in the console, Form keeps serving sign-ins and single sign-on is
// not served until a restart. So there are two predicates:
//
//   - IdentityProviderConfigured: OIDC from the environment, or an enabled
//     row of elitea_auth.identity_providers (read per call). The sign-in
//     record uses it: a Form sign-in of an administrator while a provider is
//     configured is the reachable "beside single sign-on" case.
//   - SingleSignOnServing: configured AND the single sign-on plane mounted at
//     boot. The refusal and the posture check use it, so the first provider
//     enabled at run time never takes administration away from the only
//     plane that signs people in.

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
// makes a Form session resolve the empty administration set while single
// sign-on serves. Default off (owner decision 12).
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
	// SingleSignOnMounted: the single sign-on plane (OIDC and SAML routes,
	// server-side sessions, the sealed sign-in page) was mounted at boot. It
	// then owns /auth, and the Form sign-in routes are not mounted.
	SingleSignOnMounted bool
	// FormSignIn: Form sign-in is enabled (ELITEA_FORM_LOGIN_ENABLED): Form
	// sessions authenticate, and the Form sign-in routes are mounted unless
	// the single sign-on plane is.
	FormSignIn bool
}

// FormSignInServed reports whether the Form sign-in routes are mounted.
func (p SignInPlanes) FormSignInServed() bool { return p.FormSignIn && !p.SingleSignOnMounted }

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

// IdentityProviderConfigured answers whether an identity provider is
// configured: OIDC from the environment, or an enabled row of
// elitea_auth.identity_providers. A database without the table has no
// stored provider (as storedIdentityProvidersAtBoot reads it); the table is
// probed first, so the read is safe on a caller's transaction.
func IdentityProviderConfigured(ctx context.Context, db Querier) (bool, error) {
	if CurrentSignInPlanes().SingleSignOnFromEnvironment {
		return true, nil
	}
	var enabled bool
	if err := db.QueryRow(ctx, `
SELECT to_regclass('elitea_auth.identity_providers') IS NOT NULL`).Scan(&enabled); err != nil {
		return false, fmt.Errorf("look for the identity provider table: %w", err)
	}
	if !enabled {
		return false, nil
	}
	if err := db.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM elitea_auth.identity_providers WHERE enabled)`).Scan(&enabled); err != nil {
		return false, fmt.Errorf("look for an enabled identity provider: %w", err)
	}
	return enabled, nil
}

// SingleSignOnServing answers whether single sign-on signs people in now:
// the plane was mounted at boot and an identity provider is configured.
func SingleSignOnServing(ctx context.Context, db Querier) (bool, error) {
	if !CurrentSignInPlanes().SingleSignOnMounted {
		return false, nil
	}
	return IdentityProviderConfigured(ctx, db)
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
// empty administration set: break_glass.refuse_form_admin is on AND single
// sign-on serves. With the key off it reads one row. A Form-only boot keeps
// its administration set whatever the key says, also after a provider is
// enabled in the console and until a restart mounts single sign-on.
func FormAdministrationRefused(ctx context.Context, db Querier) (bool, error) {
	on, err := refuseFormAdminSet(ctx, db)
	if err != nil || !on {
		return false, err
	}
	return SingleSignOnServing(ctx, db)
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
// provider is configured and the person holds an administration role at this
// moment. Otherwise it writes nothing. An error means the caller rolls the
// sign-in back: the sign-in does not happen without its evidence (decision
// 5, "Fail closed on audit").
func RecordLocalAdminSignIn(ctx context.Context, tx pgx.Tx, appender securityaudit.Appender, userID, sessionRef int64) error {
	if userID <= 0 {
		return nil
	}
	configured, err := IdentityProviderConfigured(ctx, tx)
	if err != nil || !configured {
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

// repairCredentials counts the sealed credentials that can repair an
// identity provider now: level super_admin (an admin-level elevation cannot
// change identity trust, decision 5), not used, not revoked, not expired,
// and an account that exists and is not suspended (the sealed sign-in's own
// test). A database without the table has none; the table is probed first.
func repairCredentials(ctx context.Context, s PostureSources) (int, error) {
	var present bool
	if err := s.DB.QueryRow(ctx, `SELECT to_regclass('elitea_auth.sealed_credentials') IS NOT NULL`).Scan(&present); err != nil {
		return 0, fmt.Errorf("look for the sealed credential table: %w", err)
	}
	if !present {
		return 0, nil
	}
	var count int
	if err := s.DB.QueryRow(ctx, `
SELECT count(*) FROM elitea_auth.sealed_credentials AS credential
JOIN public.auth_core__user AS account ON account.id = credential.user_id AND account.suspended = false
WHERE credential.used_at IS NULL AND credential.revoked_at IS NULL
  AND credential.expires_at > $1::timestamptz AND credential.level = $2`,
		s.now().UTC(), ElevationLevelSuperAdmin).Scan(&count); err != nil {
		return 0, fmt.Errorf("count the sealed credentials that can repair an identity provider: %w", err)
	}
	return count, nil
}

// warn: Form sign-in is enabled, single sign-on serves (the same predicate
// as the refusal), break_glass.refuse_form_admin is off, and a sealed
// credential can repair the identity provider. The Form sessions of
// administrators then keep their administration set beside a governed
// emergency path. While single sign-on serves, the Form sign-in routes are
// not mounted, so these are the Form sessions issued before the restart
// that mounted it. Without such a credential the check passes: the list
// recommends the setting once a sealed credential exists (owner decision 12).
func checkFormAdminBesideSingleSignOn(ctx context.Context, s PostureSources) (PostureFinding, error) {
	if !CurrentSignInPlanes().FormSignIn {
		return PostureFinding{Pass: true, Text: "Form sign-in is off."}, nil
	}
	serving, err := SingleSignOnServing(ctx, s.DB)
	if err != nil {
		return PostureFinding{}, err
	}
	if !serving {
		return PostureFinding{Pass: true, Text: "Single sign-on does not serve sign-ins: Form sign-in is the " +
			"sign-in plane, and Refuse Form Administration has no effect."}, nil
	}
	refused, err := refuseFormAdminSet(ctx, s.DB)
	if err != nil {
		return PostureFinding{}, err
	}
	if refused {
		return PostureFinding{Pass: true, Text: "break_glass.refuse_form_admin is on: a Form session holds no " +
			"administration permission while single sign-on serves."}, nil
	}
	sealed, err := repairCredentials(ctx, s)
	if err != nil {
		return PostureFinding{}, err
	}
	finding := PostureFinding{Pass: sealed == 0, Facts: PostureFacts{Count: sealed}}
	if finding.Pass {
		finding.Text = "Form sign-in is enabled beside single sign-on, and no sealed credential of the level " +
			"super_admin can be used. Issue one before you switch on Refuse Form Administration."
		return finding, nil
	}
	finding.Text = "Form sign-in is enabled beside single sign-on while " +
		counted(sealed, "sealed credential of the level super_admin can", "sealed credentials of the level super_admin can") +
		" be used. A Form session of an administrator keeps its administration permissions: a local password " +
		"with no reason, no expiry and no review. Single sign-on owns the sign-in routes, so these are Form " +
		"sessions issued before the restart that mounted it. Switch on Refuse Form Administration " +
		"(break_glass.refuse_form_admin) in Configuration, Break-glass: the sealed path is the way in when " +
		"the identity provider is down."
	return finding, nil
}
