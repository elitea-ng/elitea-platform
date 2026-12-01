package adminaccess

// The break-glass checks of the access posture (ADR-0059 decision 8,
// "Posture"; decision 5, "Path 2"; owner decisions 2 and 9; story R2.14b,
// issue 2607).
//
// Break-glass can be configured so that it will not work on the day (no
// emergency path, nobody to approve, nobody told), or so that it works too
// easily (approval off, a credential nobody looked at for a year). These
// checks say so before the day. Each reads the database once or reads a value
// the composition root resolved at start; the open sealed credentials are
// read once per list and shared by the six checks that are about them.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// The ids of the checks of R2.14b.
const (
	PostureNoEmergencyPath             = "no_emergency_path"
	PostureBreakGlassApprovalOff       = "break_glass_approval_off"
	PostureSealedWithoutTrustedProxies = "sealed_without_trusted_proxies"
	PostureSealedCredentialExpired     = "sealed_credential_expired"
	PostureNoNoticeChannel             = "no_notice_channel"
	PostureTooFewApprovers             = "break_glass_too_few_approvers"
	PostureNoIndependentReviewer       = "break_glass_no_independent_reviewer"
	PostureUnreviewedElevations        = "unreviewed_elevations"
	PostureSealedCredentialExpiring    = "sealed_credential_expiring"
	PostureUnboundSealedCredential     = "unbound_sealed_credential"
	PostureSealedWithoutNetworkRange   = "sealed_without_network_range"
)

// The approval states of the break_glass section at a time (R2.2a). The
// section's reader (platformconfig.BreakGlassPolicy.ApprovalState) answers
// these same values.
const (
	BreakGlassApprovalOn           = "on"
	BreakGlassApprovalOffScheduled = "off_scheduled"
	BreakGlassApprovalOff          = "off"
)

// The windows of the checks (decision 5 and decision 8).
const (
	// SealedExpiryWarning: a credential that expires within it warns.
	SealedExpiryWarning = 30 * 24 * time.Hour
	// UnreviewedListingWindow: a move to unreviewed_no_reviewer is listed
	// for this long, or until it is acknowledged.
	UnreviewedListingWindow = 90 * 24 * time.Hour
)

// BreakGlassApproval is the approval switch of the break_glass section at a
// time: its state and, for off_scheduled and off, when the switch-off takes
// or took effect.
type BreakGlassApproval struct {
	State            string
	OffEffectiveFrom time.Time
}

// PostureCredential is a sealed credential a finding names: never its
// selector or digest.
type PostureCredential struct {
	ID        uuid.UUID
	Label     string
	Level     string
	Unbound   bool
	IssuedAt  time.Time
	ExpiresAt time.Time
}

// BreakGlassPostureSources is what the break-glass checks read beside the
// database. The composition root fills it from the configuration Main
// started with.
type BreakGlassPostureSources struct {
	// Approval answers the approval switch of the break_glass section at
	// now. nil fails the approval checks: the list never guesses a policy.
	Approval func(ctx context.Context, now time.Time) (BreakGlassApproval, error)
	// TrustedProxyCIDRsConfigured: the trusted proxy list the sign-in
	// limiters key on (ELITEA_TRUSTED_PROXY_CIDRS and the Form document's
	// trusted_proxy_cidrs) is not empty.
	TrustedProxyCIDRsConfigured bool
	// SealedSourceRangeConfigured: the sealed sign-in page admits a
	// configured network range only (ELITEA_BREAK_GLASS_SEALED_SOURCE_CIDRS).
	SealedSourceRangeConfigured bool
	// MailerConfigured answers whether a notice e-mail can be submitted;
	// nil is no mailer.
	MailerConfigured func(ctx context.Context) bool
	// NoticeWebhookConfigured: the out-of-band notice webhook is set (R2.5b).
	NoticeWebhookConfigured bool
}

// sealedMemo memoizes the open sealed credentials for one RunPosture.
type sealedMemo struct {
	read bool
	open []openSealed
}

// openSealed is an unused, unrevoked credential with the state of the
// account it signs in as. accountActive is the sealed sign-in's own test: the
// account row exists and is not suspended, so a credential whose account was
// deleted by hand is no way in.
type openSealed struct {
	PostureCredential
	accountActive bool
}

func (c openSealed) expired(now time.Time) bool { return !now.Before(c.ExpiresAt) }

// usable: the sealed sign-in would take it at now (it is open already).
func (c openSealed) usable(now time.Time) bool { return !c.expired(now) && c.accountActive }

// openSealedCredentials reads the unused, unrevoked credentials, expired or
// not, oldest first.
func openSealedCredentials(ctx context.Context, s PostureSources) ([]openSealed, error) {
	if s.sealed != nil && s.sealed.read {
		return s.sealed.open, nil
	}
	rows, err := s.DB.Query(ctx, `
SELECT credential.id, credential.label, credential.level, credential.issued_at, credential.expires_at,
       COALESCE(lower(btrim(account.email)) = $1, false),
       COALESCE(account.suspended = false, false)
FROM elitea_auth.sealed_credentials AS credential
LEFT JOIN public.auth_core__user AS account ON account.id = credential.user_id
WHERE credential.used_at IS NULL AND credential.revoked_at IS NULL
ORDER BY credential.issued_at, credential.id`, ReservedBreakGlassEmail)
	if err != nil {
		return nil, fmt.Errorf("read the sealed credentials: %w", err)
	}
	open, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (openSealed, error) {
		var c openSealed
		err := row.Scan(&c.ID, &c.Label, &c.Level, &c.IssuedAt, &c.ExpiresAt, &c.Unbound, &c.accountActive)
		c.IssuedAt, c.ExpiresAt = c.IssuedAt.UTC(), c.ExpiresAt.UTC()
		return c, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the sealed credentials: %w", err)
	}
	if s.sealed != nil {
		s.sealed.read, s.sealed.open = true, open
	}
	return open, nil
}

// credentialsWhere answers the open credentials that match keep, as facts.
func credentialsWhere(open []openSealed, keep func(openSealed) bool) []PostureCredential {
	out := []PostureCredential{}
	for _, c := range open {
		if keep(c) {
			out = append(out, c.PostureCredential)
		}
	}
	return out
}

// days is a whole number of days, rounded down, never negative.
func days(d time.Duration) int {
	if d < 0 {
		return 0
	}
	return int(d / (24 * time.Hour))
}

// describeCredentials names credentials by label (or id), level and age.
func describeCredentials(credentials []PostureCredential, now time.Time, expiry bool) string {
	out := make([]string, 0, len(credentials))
	for _, c := range credentials {
		// A label is display text an operator typed: a back quote in it must
		// not open code (or a command) in the text a client renders.
		name := strings.ReplaceAll(c.Label, "`", "'")
		if name == "" {
			name = c.ID.String()
		} else {
			name += " [" + c.ID.String() + "]"
		}
		detail := fmt.Sprintf("%s (%s, issued %d days ago", name, c.Level, days(now.Sub(c.IssuedAt)))
		if expiry {
			detail += ", expires " + c.ExpiresAt.Format(time.DateOnly)
		}
		out = append(out, detail+")")
	}
	return strings.Join(out, "; ")
}

// revokeCommands is the revoke command of each credential, as code.
func revokeCommands(credentials []PostureCredential) string {
	commands := make([]string, 0, len(credentials))
	for _, c := range credentials {
		commands = append(commands, "`elitea-main break-glass revoke "+c.ID.String()+"`")
	}
	return strings.Join(commands, ", ")
}

func credentialFinding(credentials []PostureCredential) PostureFinding {
	return PostureFinding{Pass: len(credentials) == 0, Facts: PostureFacts{Count: len(credentials), Credentials: credentials}}
}

// signInPath is how people sign in now, as far as the emergency path is
// concerned. The planes are the ones Main started with (CurrentSignInPlanes,
// the same record the Form refusal reads).
type signInPath struct {
	// only: single sign-on is the only way in. The Form sign-in routes are
	// not served (FormSignInServed), and either the single sign-on plane is
	// mounted or an identity provider is configured (IdentityProviderConfigured).
	only bool
	// sealedServed: the sealed sign-in page is mounted, which it is with the
	// single sign-on plane. Without it no sealed credential is a way in.
	sealedServed bool
}

// singleSignOnOnly reads the sign-in path. It is deliberately broader than
// SingleSignOnServing, the refusal's predicate: a mounted plane whose last
// provider was disabled still owns /auth, so Form does not sign anyone in
// and the sealed page is the only way in. The check must not read clean in
// that state.
func singleSignOnOnly(ctx context.Context, s PostureSources) (signInPath, error) {
	planes := CurrentSignInPlanes()
	if planes.FormSignInServed() {
		return signInPath{}, nil
	}
	if planes.SingleSignOnMounted {
		return signInPath{only: true, sealedServed: true}, nil
	}
	configured, err := IdentityProviderConfigured(ctx, s.DB)
	if err != nil {
		return signInPath{}, err
	}
	return signInPath{only: configured}, nil
}

// fail: single sign-on is the only plane and no usable super_admin sealed
// credential exists. Usable: not used, not revoked, not expired, and its
// account (the bound person, or the reserved account) active. An admin-level
// credential cannot repair identity trust (decision 5), so it does not count.
func checkNoEmergencyPath(ctx context.Context, s PostureSources) (PostureFinding, error) {
	path, err := singleSignOnOnly(ctx, s)
	if err != nil {
		return PostureFinding{}, err
	}
	open, err := openSealedCredentials(ctx, s)
	if err != nil {
		return PostureFinding{}, err
	}
	now := s.now()
	usable := credentialsWhere(open, func(c openSealed) bool {
		return c.usable(now) && c.Level == ElevationLevelSuperAdmin
	})
	finding := PostureFinding{
		Pass:  !path.only || (path.sealedServed && len(usable) > 0),
		Facts: PostureFacts{Count: len(usable), Credentials: usable},
	}
	switch {
	case !path.only:
		finding.Text = "Single sign-on is not the only way in: Form sign-in serves, or no identity provider is configured."
	case !path.sealedServed:
		finding.Text = "An identity provider is configured, but Main started without the single sign-on plane, so " +
			"neither single sign-on nor the sealed sign-in page serves until Main restarts. No sealed credential " +
			"is a way in until then."
	case finding.Pass:
		finding.Text = "Single sign-on is the only way in, and " +
			counted(len(usable), "usable sealed credential of the level super_admin exists", "usable sealed credentials of the level super_admin exist") +
			" for the day the identity provider is down."
	default:
		finding.Text = "Single sign-on is the only way in, and no usable sealed credential of the level super_admin " +
			"exists: if the identity provider is down, nobody can sign in to repair it. An expired, used or " +
			"revoked credential does not count, nor one whose account is suspended or gone, and an admin-level one cannot " +
			"repair identity trust. Issue one from the main workload with `elitea-main break-glass issue --level " +
			"super_admin`. Until the sunset date a personal access token with inherit administration access of a " +
			"global administrator can also repair a provider; this check does not count it."
	}
	return finding, nil
}

// fail: approval is off, or scheduled to go off (owner decision 2).
func checkBreakGlassApprovalOff(ctx context.Context, s PostureSources) (PostureFinding, error) {
	approval, err := s.breakGlassApproval(ctx)
	if err != nil {
		return PostureFinding{}, err
	}
	finding := PostureFinding{}
	switch approval.State {
	case BreakGlassApprovalOn:
		finding.Pass = true
		finding.Text = "Break-glass approval is on: every elevation request needs a second person."
	case BreakGlassApprovalOffScheduled:
		finding.Text = "Break-glass approval is scheduled to go off at " + approval.OffEffectiveFrom.Format(time.RFC3339) +
			": from then on a request starts at the admin level without a second person. Switch approval on " +
			"again in Configuration, Break-glass, to cancel it."
	case BreakGlassApprovalOff:
		finding.Text = "Break-glass approval is off: a request starts at the admin level without a second person. " +
			"Switch approval on in Configuration, Break-glass."
	default:
		return PostureFinding{}, fmt.Errorf("unknown break-glass approval state %q", approval.State)
	}
	return finding, nil
}

func (s PostureSources) breakGlassApproval(ctx context.Context) (BreakGlassApproval, error) {
	if s.BreakGlass.Approval == nil {
		return BreakGlassApproval{}, errors.New("no reader for the break_glass section")
	}
	approval, err := s.BreakGlass.Approval(ctx, s.now())
	if err != nil {
		return BreakGlassApproval{}, fmt.Errorf("read the break_glass section: %w", err)
	}
	return approval, nil
}

// fail: a sealed credential can be used and the trusted proxy list is
// empty. Behind an ingress every request then has the ingress's address, so
// the per-client limit of the sealed page is one bucket for everyone.
func checkSealedWithoutTrustedProxies(ctx context.Context, s PostureSources) (PostureFinding, error) {
	open, err := openSealedCredentials(ctx, s)
	if err != nil {
		return PostureFinding{}, err
	}
	now := s.now()
	usable := credentialsWhere(open, func(c openSealed) bool { return c.usable(now) })
	finding := PostureFinding{
		Pass:  len(usable) == 0 || s.BreakGlass.TrustedProxyCIDRsConfigured,
		Facts: PostureFacts{Count: len(usable), Credentials: usable},
	}
	switch {
	case len(usable) == 0:
		finding.Text = "No sealed credential can be used, so the sealed sign-in page needs no client address."
	case finding.Pass:
		finding.Text = "The trusted proxy list is set, so the sealed sign-in page limits attempts per client."
	default:
		finding.Text = counted(len(usable), "sealed credential can", "sealed credentials can") + " be used and the " +
			"trusted proxy list (global.trustedProxyCidrs) is empty. Behind an ingress every request then has the " +
			"ingress's address, so the attempt limit of the sealed sign-in page is one bucket for everyone: " +
			"failed attempts from anywhere can lock the operator out of the page on the day it is needed. Set " +
			"the list to the addresses of the ingress."
	}
	return finding, nil
}

// fail: an unused, unrevoked credential is past its expiry: an envelope
// nobody replaced. It is no emergency path.
func checkSealedCredentialExpired(ctx context.Context, s PostureSources) (PostureFinding, error) {
	open, err := openSealedCredentials(ctx, s)
	if err != nil {
		return PostureFinding{}, err
	}
	now := s.now()
	expired := credentialsWhere(open, func(c openSealed) bool { return c.expired(now) })
	finding := credentialFinding(expired)
	if finding.Pass {
		finding.Text = "No sealed credential is past its lifetime."
	} else {
		finding.Text = counted(len(expired), "sealed credential is", "sealed credentials are") +
			" past its lifetime and can no longer be used: " + describeCredentials(expired, now, true) +
			". Revoke each with " + revokeCommands(expired) + ", destroy its envelope, and issue a new " +
			"one if it was an emergency path."
	}
	return finding, nil
}

// fail: nobody is told of an elevation: no mailer and no webhook.
func checkNoNoticeChannel(ctx context.Context, s PostureSources) (PostureFinding, error) {
	mailer := s.BreakGlass.MailerConfigured != nil && s.BreakGlass.MailerConfigured(ctx)
	webhook := s.BreakGlass.NoticeWebhookConfigured
	finding := PostureFinding{Pass: mailer || webhook}
	switch {
	case mailer && webhook:
		finding.Text = "Break-glass notices go out by e-mail and by the notice webhook."
	case mailer:
		finding.Text = "Break-glass notices go out by e-mail."
	case webhook:
		finding.Text = "Break-glass notices go out by the notice webhook; no mailer is configured."
	default:
		finding.Text = "No mailer and no notice webhook are configured, so nobody is told when break-glass is " +
			"used. Configure outbound e-mail, or the webhook main.breakGlass.noticeWebhook, or both."
	}
	return finding, nil
}

// readStandingHolders reads the unsuspended standing holders of permission,
// through an administration role that is not marked unassignable. With
// outsideAdministrators, only the ones who hold neither admin nor
// super_admin.
func readStandingHolders(ctx context.Context, db Querier, permission string, outsideAdministrators bool) ([]PosturePerson, error) {
	rows, err := db.Query(ctx, `
SELECT account.id, COALESCE(account.name, ''), COALESCE(account.email, '')
FROM public.auth_core__user AS account
WHERE account.suspended IS NOT TRUE
  AND `+standingHolder("$1")+`
  AND (NOT $2::boolean OR NOT `+administratorRoleHolder+`)
ORDER BY account.id`, permission, outsideAdministrators)
	if err != nil {
		return nil, fmt.Errorf("read the holders of %s: %w", permission, err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (PosturePerson, error) {
		var p PosturePerson
		err := row.Scan(&p.ID, &p.Name, &p.Email)
		return p, err
	})
}

// warn: approval is on (or not yet off) and fewer than two people hold
// access.breakglass.approve, so a request of one of them has nobody to
// approve it (owner decision 2).
func checkTooFewApprovers(ctx context.Context, s PostureSources) (PostureFinding, error) {
	approval, err := s.breakGlassApproval(ctx)
	if err != nil {
		return PostureFinding{}, err
	}
	people, err := readStandingHolders(ctx, s.DB, AccessBreakglassApprove, false)
	if err != nil {
		return PostureFinding{}, err
	}
	finding := PostureFinding{
		Pass:  approval.State == BreakGlassApprovalOff || len(people) >= 2,
		Facts: PostureFacts{Count: len(people), People: people},
	}
	switch {
	case approval.State == BreakGlassApprovalOff:
		finding.Text = "Break-glass approval is off, so no approver is needed."
	case finding.Pass:
		finding.Text = counted(len(people), "person holds", "people hold") + " access.breakglass.approve."
	default:
		finding.Text = counted(len(people), "person holds", "people hold") + " access.breakglass.approve, and " +
			"nobody approves their own request: the online path cannot complete for them. Give a second " +
			"person a role that holds it."
	}
	return finding, nil
}

// warn: every holder of access.breakglass.review is an administrator, so
// an elevation is reviewed by the people it elevated, or their peers.
func checkNoIndependentReviewer(ctx context.Context, s PostureSources) (PostureFinding, error) {
	people, err := readStandingHolders(ctx, s.DB, AccessBreakglassReview, true)
	if err != nil {
		return PostureFinding{}, err
	}
	finding := PostureFinding{Pass: len(people) > 0, Facts: PostureFacts{Count: len(people), People: people}}
	if finding.Pass {
		finding.Text = counted(len(people), "person outside the administrators holds", "people outside the administrators hold") +
			" access.breakglass.review."
	} else {
		finding.Text = "Nobody outside the administrators holds access.breakglass.review, so an elevation is " +
			"reviewed by an administrator or nobody. Give the security_auditor role to a person who holds " +
			"neither admin nor super_admin."
	}
	return finding, nil
}

// warn: an elevation moved to unreviewed_no_reviewer in the last 90 days
// (the `unreviewed` item dates the move) and no global administrator has
// acknowledged it (R2.9c). A terminal elevation with no item (moved by a
// replica older than shared 0289, during a rolling upgrade) cannot be dated,
// so it is listed until it is acknowledged: the check may say too much, never
// too little.
func checkUnreviewedElevations(ctx context.Context, s PostureSources) (PostureFinding, error) {
	ids, err := collectStrings(s.DB.Query(ctx, `
SELECT elevation.id::text
FROM elitea_auth.admin_elevations AS elevation
LEFT JOIN elitea_auth.admin_elevation_items AS moved
  ON moved.elevation_id = elevation.id AND moved.kind = $1
WHERE elevation.review_state = $2
  AND (moved.id IS NULL OR moved.created_at > $3::timestamptz)
  AND NOT EXISTS (SELECT 1 FROM elitea_auth.admin_elevation_items AS acknowledged
                  WHERE acknowledged.elevation_id = elevation.id AND acknowledged.acknowledgement)
ORDER BY moved.created_at NULLS FIRST, elevation.id`,
		ReviewItemUnreviewed, ElevationUnreviewedNoReviewer, s.now().UTC().Add(-UnreviewedListingWindow)))
	if err != nil {
		return PostureFinding{}, fmt.Errorf("read the unreviewed elevations: %w", err)
	}
	finding := PostureFinding{Pass: len(ids) == 0, Facts: PostureFacts{Count: len(ids), Elevations: ids}}
	if finding.Pass {
		finding.Text = "No elevation of the last 90 days went unreviewed without an acknowledgement."
	} else {
		finding.Text = counted(len(ids), "elevation", "elevations") + " of the last 90 days could not be " +
			"reviewed because nobody eligible was left: " + strings.Join(ids, ", ") + ". A global " +
			"administrator reads each record and acknowledges it on the elevation's review page."
	}
	return finding, nil
}

// warn: a usable credential expires within 30 days.
func checkSealedCredentialExpiring(ctx context.Context, s PostureSources) (PostureFinding, error) {
	open, err := openSealedCredentials(ctx, s)
	if err != nil {
		return PostureFinding{}, err
	}
	now := s.now()
	expiring := credentialsWhere(open, func(c openSealed) bool {
		return c.usable(now) && c.ExpiresAt.Sub(now) <= SealedExpiryWarning
	})
	finding := credentialFinding(expiring)
	if finding.Pass {
		finding.Text = "No sealed credential expires within 30 days."
	} else {
		finding.Text = counted(len(expiring), "sealed credential expires", "sealed credentials expire") +
			" within 30 days: " + describeCredentials(expiring, now, true) + ". Issue a replacement, then " +
			"revoke the old one."
	}
	return finding, nil
}

// warn: an unbound credential (an envelope for the reserved account) can
// be used. Listed with its age and its custodian label.
func checkUnboundSealedCredential(ctx context.Context, s PostureSources) (PostureFinding, error) {
	open, err := openSealedCredentials(ctx, s)
	if err != nil {
		return PostureFinding{}, err
	}
	now := s.now()
	unbound := credentialsWhere(open, func(c openSealed) bool { return c.Unbound && c.usable(now) })
	finding := credentialFinding(unbound)
	if finding.Pass {
		finding.Text = "No unbound sealed credential can be used."
	} else {
		finding.Text = counted(len(unbound), "unbound sealed credential signs", "unbound sealed credentials sign") +
			" in as the reserved break-glass account, not as a named person: " +
			describeCredentials(unbound, now, false) + ". Check that each envelope is sealed and with its " +
			"custodian."
	}
	return finding, nil
}

// info: a credential can be used and the sealed page admits any network.
// The range is optional and off unless configured (owner decision 4).
func checkSealedWithoutNetworkRange(ctx context.Context, s PostureSources) (PostureFinding, error) {
	open, err := openSealedCredentials(ctx, s)
	if err != nil {
		return PostureFinding{}, err
	}
	now := s.now()
	usable := credentialsWhere(open, func(c openSealed) bool { return c.usable(now) })
	finding := PostureFinding{Pass: len(usable) == 0 || s.BreakGlass.SealedSourceRangeConfigured}
	switch {
	case len(usable) == 0:
		finding.Text = "No sealed credential can be used."
	case s.BreakGlass.SealedSourceRangeConfigured:
		finding.Text = "The sealed sign-in page admits its configured network range only."
	default:
		finding.Facts = PostureFacts{Count: len(usable), Credentials: usable}
		finding.Text = "The sealed sign-in page admits any network address. This is the default, because an " +
			"identity provider outage often takes the VPN with it. A deployment with a bastion or a fixed " +
			"egress can limit the page to a network range."
	}
	return finding, nil
}
