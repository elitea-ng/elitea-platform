package adminaccess_test

// The break-glass checks of the access posture on PostgreSQL (ADR-0059
// R2.14b, issue 2607): each one failing and passing from fixtures, through
// the route, with its severity.

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	registry "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	console "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/identityrepo"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// breakGlassClock is the posture's clock in these tests.
var breakGlassClock = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

// wellKept is the configuration of a deployment that passes every
// configuration check: a mailer, a trusted proxy list, a sealed range.
func wellKept() registry.BreakGlassPostureSources {
	return registry.BreakGlassPostureSources{
		TrustedProxyCIDRsConfigured: true,
		SealedSourceRangeConfigured: true,
		MailerConfigured:            func(context.Context) bool { return true },
	}
}

// breakGlassPosture reads the list through the route at now, over the
// break_glass section stored in pool and the configuration of sources.
func breakGlassPosture(t *testing.T, pool *pgxpool.Pool, now time.Time, sources registry.BreakGlassPostureSources) postureResponse {
	t.Helper()
	sources.Approval = postureBreakGlassSources(pool).Approval
	handler := console.NewPostureHandler(registry.PostureSources{
		DB: pool,
		GlobalAdministratorExists: func(ctx context.Context) (bool, error) {
			return identityrepo.GlobalAdministratorExists(ctx, pool)
		},
		Now:        func() time.Time { return now },
		BreakGlass: sources,
	})
	return decodePosture(t, servePosture(t, handler, postureDirectory(), auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()}))
}

// facts answers the facts of one check.
func (p postureResponse) facts(t *testing.T, id string) (credentials []string, elevations []string, people []objectids.UserID) {
	t.Helper()
	for _, c := range p.Checks {
		if c.ID != id {
			continue
		}
		for _, credential := range c.Facts.Credentials {
			credentials = append(credentials, credential.ID)
		}
		for _, person := range c.Facts.People {
			people = append(people, person.ID)
		}
		return credentials, c.Facts.Elevations, people
	}
	t.Fatalf("the list has no check %s", id)
	return nil, nil, nil
}

// issueSealed writes an unused, unrevoked credential row for user. The
// digest has the stored shape; no test here signs in with it.
func issueSealed(t *testing.T, pool *pgxpool.Pool, user objectids.UserID, level, label string, issued, expires time.Time) string {
	t.Helper()
	var id uuid.UUID
	selector := strings.ReplaceAll(uuid.NewString(), "-", "")[:24]
	if err := pool.QueryRow(t.Context(), `
INSERT INTO elitea_auth.sealed_credentials (selector, verifier_digest, label, level, user_id, issued_at, expires_at)
VALUES ($1, '$argon2id$v=19$m=65536,t=3,p=4$c2FsdHNhbHQ$aGFzaGhhc2g', $2, $3, $4, $5, $6)
RETURNING id`, selector, label, level, user, issued, expires).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id.String()
}

// reservedAccount creates the reserved break-glass account.
func reservedAccount(t *testing.T, pool *pgxpool.Pool) objectids.UserID {
	t.Helper()
	var id objectids.UserID
	if err := pool.QueryRow(t.Context(), `
INSERT INTO public.auth_core__user (email, name) VALUES ($1, 'Break-glass account') RETURNING id`,
		registry.ReservedBreakGlassEmail).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// switchApprovalOff stores a switch-off of approval that takes effect at
// from, as the save path of R2.2a does.
func switchApprovalOff(t *testing.T, pool *pgxpool.Pool, from time.Time) {
	t.Helper()
	for key, value := range map[string]string{
		platformconfig.KeyBreakGlassApprovalRequired:         `false`,
		platformconfig.KeyBreakGlassApprovalOffEffectiveFrom: `"` + from.UTC().Format(time.RFC3339Nano) + `"`,
	} {
		exec(t, pool, `
INSERT INTO centry.platform_config (section, key, value, updated_at) VALUES ($1, $2, $3::jsonb, now() AT TIME ZONE 'utc')
ON CONFLICT (section, key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at`, platformconfig.SectionBreakGlass, key, value)
	}
}

// signInPlanes records the sign-in planes Main started with for one test
// and restores the previous record after it. The tests that call it do not
// run in parallel: the record is process-wide.
func signInPlanes(t *testing.T, planes registry.SignInPlanes) {
	t.Helper()
	previous := registry.CurrentSignInPlanes()
	t.Cleanup(func() { registry.SetSignInPlanes(previous) })
	registry.SetSignInPlanes(planes)
}

// no_emergency_path fails while single sign-on is the only way in and no
// usable super_admin sealed credential exists. Form serving sign-ins, or no
// provider at all, passes. The single sign-on plane mounted at boot owns
// /auth, so Form enabled beside it is no way in, and a mounted plane whose
// last provider was disabled still fails. A provider configured after a boot
// without the plane fails even with a credential: the sealed page is not
// mounted until Main restarts.
func TestThePostureFailsWithNoEmergencyPath(t *testing.T) {
	pool := newRequestDatabase(t)
	sources := wellKept()
	signInPlanes(t, registry.SignInPlanes{})
	expect(t, breakGlassPosture(t, pool, breakGlassClock, sources), registry.PostureNoEmergencyPath, "fail",
		registry.PostureStatePass)

	registry.SetSignInPlanes(registry.SignInPlanes{FormSignIn: true, SingleSignOnFromEnvironment: true})
	expect(t, breakGlassPosture(t, pool, breakGlassClock, sources), registry.PostureNoEmergencyPath, "fail",
		registry.PostureStatePass)

	registry.SetSignInPlanes(registry.SignInPlanes{FormSignIn: true, SingleSignOnFromEnvironment: true, SingleSignOnMounted: true})
	body := breakGlassPosture(t, pool, breakGlassClock, sources)
	text, _, _ := expect(t, body, registry.PostureNoEmergencyPath, "fail", registry.PostureStateAttention)
	if !strings.Contains(text, "inherit") || !strings.Contains(text, "break-glass issue --level super_admin") {
		t.Fatalf("the text names neither the inherit token nor the command: %s", text)
	}
	if body.Failures < 1 {
		t.Fatalf("a failing fail check is not counted: %d", body.Failures)
	}

	registry.SetSignInPlanes(registry.SignInPlanes{SingleSignOnMounted: true})
	expect(t, breakGlassPosture(t, pool, breakGlassClock, sources), registry.PostureNoEmergencyPath, "fail",
		registry.PostureStateAttention)

	registry.SetSignInPlanes(registry.SignInPlanes{})
	exec(t, pool, `
INSERT INTO elitea_auth.identity_providers (provider_key, kind, display_name, enabled, config)
VALUES ('corporate', 'oidc', 'Corporate', true,
        jsonb_build_object('issuer', 'https://idp.example', 'client_id', 'elitea', 'redirect_uri', 'https://e/cb'))`)
	expect(t, breakGlassPosture(t, pool, breakGlassClock, sources), registry.PostureNoEmergencyPath, "fail",
		registry.PostureStateAttention)

	person, _ := seedAccount(t, pool, registry.RoleSuperAdmin)
	id := issueSealed(t, pool, person, registry.ElevationLevelSuperAdmin, "envelope A",
		breakGlassClock.Add(-24*time.Hour), breakGlassClock.Add(200*24*time.Hour))
	text, _, _ = expect(t, breakGlassPosture(t, pool, breakGlassClock, sources), registry.PostureNoEmergencyPath, "fail",
		registry.PostureStateAttention)
	if !strings.Contains(text, "restarts") {
		t.Fatalf("a provider without the mounted plane does not say the sealed page waits for a restart: %s", text)
	}

	registry.SetSignInPlanes(registry.SignInPlanes{SingleSignOnMounted: true})
	body = breakGlassPosture(t, pool, breakGlassClock, sources)
	expect(t, body, registry.PostureNoEmergencyPath, "fail", registry.PostureStatePass)
	if credentials, _, _ := body.facts(t, registry.PostureNoEmergencyPath); !slices.Equal(credentials, []string{id}) {
		t.Fatalf("the emergency path names %v, want %s", credentials, id)
	}
}

// An expired credential, an admin-level one, a super_admin one bound to a
// suspended person and one whose account was deleted by hand are no
// emergency path; a used or revoked one is none.
func TestOnlyAUsableSuperAdminCredentialIsAnEmergencyPath(t *testing.T) {
	pool := newRequestDatabase(t)
	sources := wellKept()
	signInPlanes(t, registry.SignInPlanes{SingleSignOnFromEnvironment: true, SingleSignOnMounted: true})
	person, _ := seedAccount(t, pool, registry.RoleSuperAdmin)
	suspended, _ := seedAccount(t, pool, registry.RoleSuperAdmin)
	issued := breakGlassClock.Add(-300 * 24 * time.Hour)

	issueSealed(t, pool, person, registry.ElevationLevelSuperAdmin, "expired", issued, breakGlassClock.Add(-time.Hour))
	issueSealed(t, pool, person, registry.ElevationLevelAdmin, "admin level", issued, breakGlassClock.Add(60*24*time.Hour))
	issueSealed(t, pool, suspended, registry.ElevationLevelSuperAdmin, "suspended person", issued, breakGlassClock.Add(60*24*time.Hour))
	exec(t, pool, `UPDATE public.auth_core__user SET suspended = true WHERE id = $1`, suspended)
	// The table has no foreign key: a credential outlives an account deleted
	// by hand, and the sealed sign-in then refuses it.
	var deleted objectids.UserID
	if err := pool.QueryRow(t.Context(), `SELECT COALESCE(max(id), 0) + 1000 FROM public.auth_core__user`).Scan(&deleted); err != nil {
		t.Fatal(err)
	}
	issueSealed(t, pool, deleted, registry.ElevationLevelSuperAdmin, "deleted account", issued, breakGlassClock.Add(60*24*time.Hour))
	used := issueSealed(t, pool, person, registry.ElevationLevelSuperAdmin, "used", issued, breakGlassClock.Add(60*24*time.Hour))
	exec(t, pool, `UPDATE elitea_auth.sealed_credentials SET used_at = $2 WHERE id = $1::uuid`, used, issued.Add(time.Hour))
	revoked := issueSealed(t, pool, person, registry.ElevationLevelSuperAdmin, "revoked", issued, breakGlassClock.Add(60*24*time.Hour))
	exec(t, pool, `UPDATE elitea_auth.sealed_credentials SET revoked_at = $2 WHERE id = $1::uuid`, revoked, issued.Add(time.Hour))

	sources.TrustedProxyCIDRsConfigured = false
	sources.SealedSourceRangeConfigured = false
	body := breakGlassPosture(t, pool, breakGlassClock, sources)
	if _, count, _ := expect(t, body, registry.PostureNoEmergencyPath, "fail", registry.PostureStateAttention); count != 0 {
		t.Fatalf("%d usable credentials, want 0", count)
	}
	// The admin-level credential is the only one the sealed sign-in would
	// take: the other checks count it alone.
	for _, id := range []string{registry.PostureSealedWithoutTrustedProxies, registry.PostureSealedWithoutNetworkRange} {
		if credentials, _, _ := body.facts(t, id); len(credentials) != 1 {
			t.Errorf("%s counts %v, want only the admin-level credential", id, credentials)
		}
	}
}

// fail: approval off fails, approval scheduled to go off (inside the delay
// of R2.2a) fails as well; on passes.
func TestThePostureFailsWhenApprovalIsOffOrScheduledToGoOff(t *testing.T) {
	pool := newRequestDatabase(t)
	expect(t, breakGlassPosture(t, pool, breakGlassClock, wellKept()), registry.PostureBreakGlassApprovalOff, "fail",
		registry.PostureStatePass)

	from := breakGlassClock.Add(6 * time.Hour)
	switchApprovalOff(t, pool, from)
	body := breakGlassPosture(t, pool, breakGlassClock, wellKept())
	text, _, _ := expect(t, body, registry.PostureBreakGlassApprovalOff, "fail", registry.PostureStateAttention)
	if !strings.Contains(text, "scheduled") || !strings.Contains(text, from.Format(time.RFC3339)) {
		t.Fatalf("the scheduled switch-off does not say when: %s", text)
	}
	if body.Failures < 1 {
		t.Fatalf("approval scheduled to go off is not counted as a failure: %d", body.Failures)
	}

	text, _, _ = expect(t, breakGlassPosture(t, pool, from.Add(time.Minute), wellKept()),
		registry.PostureBreakGlassApprovalOff, "fail", registry.PostureStateAttention)
	if strings.Contains(text, "scheduled") {
		t.Fatalf("approval that is off reads as scheduled: %s", text)
	}
}

// fail: a usable sealed credential and an empty trusted proxy list. No
// usable credential passes; a list passes. The text names the lock-out.
func TestThePostureFailsASealedCredentialWithoutTrustedProxies(t *testing.T) {
	pool := newRequestDatabase(t)
	sources := wellKept()
	sources.TrustedProxyCIDRsConfigured = false
	expect(t, breakGlassPosture(t, pool, breakGlassClock, sources), registry.PostureSealedWithoutTrustedProxies, "fail",
		registry.PostureStatePass)

	person, _ := seedAccount(t, pool, registry.RoleAdmin)
	issueSealed(t, pool, person, registry.ElevationLevelAdmin, "", breakGlassClock.Add(-time.Hour), breakGlassClock.Add(90*24*time.Hour))
	text, count, _ := expect(t, breakGlassPosture(t, pool, breakGlassClock, sources),
		registry.PostureSealedWithoutTrustedProxies, "fail", registry.PostureStateAttention)
	if count != 1 || !strings.Contains(text, "lock the operator out") {
		t.Fatalf("%d credentials, text %s", count, text)
	}

	sources.TrustedProxyCIDRsConfigured = true
	expect(t, breakGlassPosture(t, pool, breakGlassClock, sources), registry.PostureSealedWithoutTrustedProxies, "fail",
		registry.PostureStatePass)
}

// A credential 29 days from its expiry warns; an expired one fails and
// does not satisfy no_emergency_path.
func TestThePostureWarnsBeforeASealedCredentialExpiresAndFailsAfter(t *testing.T) {
	pool := newRequestDatabase(t)
	sources := wellKept()
	signInPlanes(t, registry.SignInPlanes{SingleSignOnFromEnvironment: true, SingleSignOnMounted: true})
	person, _ := seedAccount(t, pool, registry.RoleSuperAdmin)
	expect(t, breakGlassPosture(t, pool, breakGlassClock, sources), registry.PostureSealedCredentialExpiring, "warn",
		registry.PostureStatePass)
	expect(t, breakGlassPosture(t, pool, breakGlassClock, sources), registry.PostureSealedCredentialExpired, "fail",
		registry.PostureStatePass)

	issued := breakGlassClock.Add(-300 * 24 * time.Hour)
	far := issueSealed(t, pool, person, registry.ElevationLevelSuperAdmin, "far", issued, breakGlassClock.Add(31*24*time.Hour))
	expect(t, breakGlassPosture(t, pool, breakGlassClock, sources), registry.PostureSealedCredentialExpiring, "warn",
		registry.PostureStatePass)
	near := issueSealed(t, pool, person, registry.ElevationLevelSuperAdmin, "near", issued, breakGlassClock.Add(29*24*time.Hour))
	body := breakGlassPosture(t, pool, breakGlassClock, sources)
	text, _, _ := expect(t, body, registry.PostureSealedCredentialExpiring, "warn", registry.PostureStateAttention)
	if credentials, _, _ := body.facts(t, registry.PostureSealedCredentialExpiring); !slices.Equal(credentials, []string{near}) {
		t.Fatalf("the expiring credentials are %v, want only %s (not %s)", credentials, near, far)
	}
	if !strings.Contains(text, "near") {
		t.Fatalf("the text does not name the credential by its label: %s", text)
	}
	if body.Failures != 0 {
		t.Fatalf("a credential about to expire counts as %d failures", body.Failures)
	}

	// 32 days later both have expired: the expired check fails, and neither
	// is an emergency path any more.
	later := breakGlassClock.Add(32 * 24 * time.Hour)
	body = breakGlassPosture(t, pool, later, sources)
	text, _, _ = expect(t, body, registry.PostureSealedCredentialExpired, "fail", registry.PostureStateAttention)
	if credentials, _, _ := body.facts(t, registry.PostureSealedCredentialExpired); len(credentials) != 2 {
		t.Fatalf("the expired credentials are %v, want two", credentials)
	}
	for _, id := range []string{far, near} {
		if !strings.Contains(text, "`elitea-main break-glass revoke "+id+"`") {
			t.Errorf("the text does not give the revoke command of %s: %s", id, text)
		}
	}
	expect(t, body, registry.PostureNoEmergencyPath, "fail", registry.PostureStateAttention)
	expect(t, body, registry.PostureSealedCredentialExpiring, "warn", registry.PostureStatePass)
}

// fail: no mailer and no webhook. Either one passes.
func TestThePostureFailsWithNoNoticeChannel(t *testing.T) {
	pool := newRequestDatabase(t)
	sources := wellKept()
	sources.MailerConfigured = nil
	expect(t, breakGlassPosture(t, pool, breakGlassClock, sources), registry.PostureNoNoticeChannel, "fail",
		registry.PostureStateAttention)
	sources.MailerConfigured = func(context.Context) bool { return false }
	expect(t, breakGlassPosture(t, pool, breakGlassClock, sources), registry.PostureNoNoticeChannel, "fail",
		registry.PostureStateAttention)
	sources.NoticeWebhookConfigured = true
	expect(t, breakGlassPosture(t, pool, breakGlassClock, sources), registry.PostureNoNoticeChannel, "fail",
		registry.PostureStatePass)
	sources = wellKept()
	expect(t, breakGlassPosture(t, pool, breakGlassClock, sources), registry.PostureNoNoticeChannel, "fail",
		registry.PostureStatePass)
}

// warn: approval on and one unsuspended holder of access.breakglass.approve;
// two pass. A suspended holder does not count. Approval off needs no
// approver (its own check fails).
func TestThePostureWarnsOfTooFewApprovers(t *testing.T) {
	pool := newRequestDatabase(t)
	seedAccount(t, pool, registry.RoleAdmin)
	gone, _ := seedAccount(t, pool, registry.RoleAdmin)
	exec(t, pool, `UPDATE public.auth_core__user SET suspended = true WHERE id = $1`, gone)
	body := breakGlassPosture(t, pool, breakGlassClock, wellKept())
	if _, count, _ := expect(t, body, registry.PostureTooFewApprovers, "warn", registry.PostureStateAttention); count != 1 {
		t.Fatalf("%d approvers, want 1", count)
	}
	if body.Failures != 0 {
		t.Fatalf("too few approvers counts as %d failures", body.Failures)
	}
	seedAccount(t, pool, registry.RoleSuperAdmin)
	expect(t, breakGlassPosture(t, pool, breakGlassClock, wellKept()), registry.PostureTooFewApprovers, "warn",
		registry.PostureStatePass)

	exec(t, pool, `UPDATE public.auth_core__user SET suspended = true WHERE suspended IS NOT TRUE`)
	switchApprovalOff(t, pool, breakGlassClock.Add(-time.Hour))
	expect(t, breakGlassPosture(t, pool, breakGlassClock, wellKept()), registry.PostureTooFewApprovers, "warn",
		registry.PostureStatePass)
}

// warn: no holder of access.breakglass.review outside the administrators.
// An admin who holds it does not count; a security auditor does.
func TestThePostureWarnsWhenNoReviewerIsIndependent(t *testing.T) {
	pool := newRequestDatabase(t)
	seedAccount(t, pool, registry.RoleAdmin)
	both, _ := seedAccount(t, pool, registry.RoleSecurityAuditor, registry.RoleSuperAdmin)
	expect(t, breakGlassPosture(t, pool, breakGlassClock, wellKept()), registry.PostureNoIndependentReviewer, "warn",
		registry.PostureStateAttention)
	auditor, _ := seedAccount(t, pool, registry.RoleSecurityAuditor)
	body := breakGlassPosture(t, pool, breakGlassClock, wellKept())
	expect(t, body, registry.PostureNoIndependentReviewer, "warn", registry.PostureStatePass)
	if _, _, people := body.facts(t, registry.PostureNoIndependentReviewer); !slices.Equal(people, []objectids.UserID{auditor}) {
		t.Fatalf("the independent reviewers are %v, want only %s (not %s)", people, auditor, both)
	}
}

// warn: an unreviewed_no_reviewer elevation moved within 90 days and not
// acknowledged. One that moved more than 90 days ago, or is acknowledged,
// is not listed.
func TestThePostureListsUnacknowledgedUnreviewedElevationsOfNinetyDays(t *testing.T) {
	h := newReviewHarness(t)
	pool := h.pool
	unreviewed := func(movedAt time.Time) string {
		t.Helper()
		elevation := h.ended(t, registry.ElevationPathApproved)
		exec(t, pool, `UPDATE elitea_auth.admin_elevations SET review_state = $2 WHERE id = $1`,
			elevation.ID, registry.ElevationUnreviewedNoReviewer)
		exec(t, pool, `INSERT INTO elitea_auth.admin_elevation_items (elevation_id, kind, created_at) VALUES ($1, $2, $3)`,
			elevation.ID, registry.ReviewItemUnreviewed, movedAt)
		return elevation.ID.String()
	}
	now := ledgerClock.Add(200 * 24 * time.Hour)
	expect(t, breakGlassPosture(t, pool, now, wellKept()), registry.PostureUnreviewedElevations, "warn",
		registry.PostureStatePass)

	old := unreviewed(now.Add(-91 * 24 * time.Hour))
	recent := unreviewed(now.Add(-89 * 24 * time.Hour))
	acknowledged := unreviewed(now.Add(-10 * 24 * time.Hour))
	// Moved by a replica older than shared 0289: no item, so no date. It is
	// listed until it is acknowledged, never dropped.
	undated := h.ended(t, registry.ElevationPathApproved)
	exec(t, pool, `UPDATE elitea_auth.admin_elevations SET review_state = $2 WHERE id = $1`,
		undated.ID, registry.ElevationUnreviewedNoReviewer)
	exec(t, pool, `
INSERT INTO elitea_auth.admin_elevation_items (elevation_id, kind, user_id, note, note_source, acknowledgement, created_at)
VALUES ($1::uuid, 'note', $2, 'read the record', 'console', true, $3)`, acknowledged, h.approver, now.Add(-time.Hour))

	body := breakGlassPosture(t, pool, now, wellKept())
	text, count, _ := expect(t, body, registry.PostureUnreviewedElevations, "warn", registry.PostureStateAttention)
	if _, elevations, _ := body.facts(t, registry.PostureUnreviewedElevations); count != 2 ||
		!slices.Equal(elevations, []string{undated.ID.String(), recent}) {
		t.Fatalf("listed %v (%d), want %s and %s (not %s or %s)", elevations, count, undated.ID, recent, old, acknowledged)
	}
	if !strings.Contains(text, recent) {
		t.Fatalf("the text does not name the elevation: %s", text)
	}
}

// warn: an unbound credential (the reserved account's) is listed with its
// age and custodian label; a bound one is not.
func TestThePostureWarnsOfAnUnboundSealedCredential(t *testing.T) {
	pool := newRequestDatabase(t)
	person, _ := seedAccount(t, pool, registry.RoleAdmin)
	issueSealed(t, pool, person, registry.ElevationLevelAdmin, "bound", breakGlassClock.Add(-time.Hour), breakGlassClock.Add(90*24*time.Hour))
	expect(t, breakGlassPosture(t, pool, breakGlassClock, wellKept()), registry.PostureUnboundSealedCredential, "warn",
		registry.PostureStatePass)

	reserved := reservedAccount(t, pool)
	id := issueSealed(t, pool, reserved, registry.ElevationLevelSuperAdmin, "envelope B, safe 2 `elitea-main x`",
		breakGlassClock.Add(-40*24*time.Hour), breakGlassClock.Add(300*24*time.Hour))
	body := breakGlassPosture(t, pool, breakGlassClock, wellKept())
	text, _, _ := expect(t, body, registry.PostureUnboundSealedCredential, "warn", registry.PostureStateAttention)
	if credentials, _, _ := body.facts(t, registry.PostureUnboundSealedCredential); !slices.Equal(credentials, []string{id}) {
		t.Fatalf("the unbound credentials are %v, want %s", credentials, id)
	}
	if !strings.Contains(text, "envelope B, safe 2 'elitea-main x' ["+id+"]") || !strings.Contains(text, "issued 40 days ago") {
		t.Fatalf("the text does not carry the label (with its back quotes neutralised), the id and the age: %s", text)
	}
	if strings.Count(text, "`") != 0 {
		t.Fatalf("a back quote of the label reached the text: %s", text)
	}
	for _, c := range body.Checks {
		if c.ID == registry.PostureUnboundSealedCredential && (len(c.Facts.Credentials) != 1 || !c.Facts.Credentials[0].Unbound ||
			c.Facts.Credentials[0].Label != "envelope B, safe 2 `elitea-main x`") {
			t.Fatalf("the credential facts are %+v", c.Facts.Credentials)
		}
	}
}

// info: a usable credential and no network range. It is a notice, never a
// failure; with no usable credential, or a range, it passes.
func TestThePostureNotesASealedPathWithoutANetworkRange(t *testing.T) {
	pool := newRequestDatabase(t)
	sources := wellKept()
	sources.SealedSourceRangeConfigured = false
	expect(t, breakGlassPosture(t, pool, breakGlassClock, sources), registry.PostureSealedWithoutNetworkRange, "info",
		registry.PostureStatePass)

	person, _ := seedAccount(t, pool, registry.RoleAdmin)
	issueSealed(t, pool, person, registry.ElevationLevelAdmin, "", breakGlassClock.Add(-time.Hour), breakGlassClock.Add(90*24*time.Hour))
	body := breakGlassPosture(t, pool, breakGlassClock, sources)
	expect(t, body, registry.PostureSealedWithoutNetworkRange, "info", registry.PostureStateAttention)
	for _, c := range body.Checks {
		if c.State == registry.PostureStateAttention && c.Severity == "fail" {
			t.Errorf("%s fails beside the range notice", c.ID)
		}
	}
	if body.Failures != 0 || body.Notices < 1 {
		t.Fatalf("the range notice is %d failures, %d notices", body.Failures, body.Notices)
	}

	sources.SealedSourceRangeConfigured = true
	expect(t, breakGlassPosture(t, pool, breakGlassClock, sources), registry.PostureSealedWithoutNetworkRange, "info",
		registry.PostureStatePass)
}

// A well-kept deployment passes every break-glass check: single sign-on with
// a super_admin credential, approval on, two approvers, an auditor, a
// mailer, a trusted proxy list and a range.
func TestAWellKeptBreakGlassDeploymentPassesEveryCheck(t *testing.T) {
	pool := newRequestDatabase(t)
	sources := wellKept()
	signInPlanes(t, registry.SignInPlanes{SingleSignOnFromEnvironment: true, SingleSignOnMounted: true})
	root, _ := seedAccount(t, pool, registry.RoleSuperAdmin)
	seedAccount(t, pool, registry.RoleAdmin)
	seedAccount(t, pool, registry.RoleSecurityAuditor)
	issueSealed(t, pool, root, registry.ElevationLevelSuperAdmin, "envelope A",
		breakGlassClock.Add(-time.Hour), breakGlassClock.Add(300*24*time.Hour))
	body := breakGlassPosture(t, pool, breakGlassClock, sources)
	for _, id := range []string{
		registry.PostureNoEmergencyPath, registry.PostureBreakGlassApprovalOff, registry.PostureSealedWithoutTrustedProxies,
		registry.PostureSealedCredentialExpired, registry.PostureNoNoticeChannel, registry.PostureTooFewApprovers,
		registry.PostureNoIndependentReviewer, registry.PostureUnreviewedElevations, registry.PostureSealedCredentialExpiring,
		registry.PostureUnboundSealedCredential, registry.PostureSealedWithoutNetworkRange,
	} {
		if state := body.state(t, id); state != registry.PostureStatePass {
			t.Errorf("%s does not pass on a well-kept deployment", id)
		}
	}
}
