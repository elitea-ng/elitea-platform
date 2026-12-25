package repos

// The operator path for an OIDC subject that changed (issue #1460, item 12).
//
// An identity provider that deletes and creates a user again gives the new
// user a new `sub`. The account here still holds the old link
// (`auth_core__user_provider.provider_ref = 'oidc:<old sub>'`), so the first
// login of the new subject falls through to the email match, and the email
// match refuses an account that another OIDC subject already holds
// (identityrepo.AdoptionGuard). The login then answers 409. That refusal is
// correct: only an operator can say that the two subjects are one person.
//
// RelinkOIDCIdentityTx is that operator decision. It either replaces the old
// subject with the new one, or removes the old link so that the next login
// adopts the account by its email (with the usual email rules: a verified
// address where the deployment requires one, and no SCIM account unless the
// provider adopts SCIM users). Every change writes one security audit event in
// the same transaction; an append failure rolls the change back.
//
// It refuses every ambiguous case rather than choosing:
//   - an email that names more than one account (compared without case);
//   - an account with more than one OIDC link, unless the caller names the
//     link to change;
//   - a new subject that another account already holds.
//
// It also refuses to LINK a new subject to a SCIM-provisioned account
// (ErrRelinkSCIMAccount). The login path adopts such an account only for a
// provider with `adopt_scim_users` (identityrepo.AdoptionGuard). This command
// cannot apply that rule: it is not told which provider the new subject
// comes from. Linking anyway would
// let an operator command bypass the gate, so it refuses, and --clear is the
// remedy: the user's next login then reaches the gate itself, with the
// provider's real setting.
//
// Concurrency mirrors the login path. Before anything reads the new subject,
// it takes the per-subject advisory lock that provisioning takes before its
// subject lookup (AcquireAuthProviderAdvisoryLock, the same key derivation as
// the SSO plane's provisionUser), so a first login of the new subject and a
// relink to it are serialized. A unique violation on the link insert is still
// mapped to ErrRelinkSubjectTaken, as the backstop.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/identityrepo"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/userref"
)

// Audit actions of RelinkOIDCIdentityTx.
const (
	ActionOIDCLinkReplaced = "identity.oidc_link.replaced"
	ActionOIDCLinkCleared  = "identity.oidc_link.cleared"
	// ActionOIDCLinkAdded is a new subject on an account with no OIDC link.
	ActionOIDCLinkAdded = "identity.oidc_link.added"
)

// Refusals of RelinkOIDCIdentityTx. The caller prints them; none carries a
// database error text.
var (
	ErrRelinkUserNotFound     = errors.New("no account matches the user")
	ErrRelinkAmbiguousUser    = errors.New("the email matches more than one account; give the numeric user id")
	ErrRelinkAmbiguousLink    = errors.New("the account has more than one OIDC link; name the one to change with the old subject")
	ErrRelinkOldLinkNotFound  = errors.New("the account does not hold the named old subject")
	ErrRelinkSubjectTaken     = errors.New("another account already holds the new subject")
	ErrRelinkInvalidSubject   = errors.New("the subject is empty, too long, or holds control characters")
	ErrRelinkInvalidOperation = errors.New("give exactly one of a new subject or clear")
	ErrRelinkSCIMAccount      = errors.New("the account is provisioned by SCIM, and only a login through a provider " +
		"with adopt_scim_users may link it; clear the old link instead, so that the next login applies that rule")
)

// IsRelinkRefusal reports whether err is one of the refusals above: an
// operator input or account state the command declines, not a failure.
func IsRelinkRefusal(err error) bool {
	for _, refusal := range []error{
		ErrRelinkUserNotFound, ErrRelinkAmbiguousUser, ErrRelinkAmbiguousLink, ErrRelinkOldLinkNotFound,
		ErrRelinkSubjectTaken, ErrRelinkInvalidSubject, ErrRelinkInvalidOperation, ErrRelinkSCIMAccount,
	} {
		if errors.Is(err, refusal) {
			return true
		}
	}
	return false
}

// OIDCRelinkRequest is one relink.
type OIDCRelinkRequest struct {
	// User is the account: a numeric auth_core user id, or an email address.
	User string
	// NewSubject is the new OIDC `sub`, without the "oidc:" prefix. Empty
	// together with Clear.
	NewSubject string
	// Clear removes the OIDC link instead of replacing it.
	Clear bool
	// OldSubject names the link to change when the account has more than
	// one. Empty selects the only one.
	OldSubject string
	// Operator is the auth_core user id of the operator, recorded as the
	// audit principal.
	Operator string
	// Apply writes the change. False only plans it.
	Apply bool
}

// OIDCRelinkPlan is what a relink changes, or would change.
type OIDCRelinkPlan struct {
	UserID    objectids.UserID
	Email     string
	Suspended bool
	// Links are the account's OIDC subjects before the change.
	Links []string
	// Remove is the subject the change removes, "" when none.
	Remove string
	// Add is the subject the change adds, "" when none.
	Add string
	// NoChange reports that the account is already in the requested state.
	NoChange bool
	// Applied reports that the change was written.
	Applied bool
	// AuditEventID is the security audit event of an applied change.
	AuditEventID string
}

const maxOIDCSubjectBytes = 255

func validOIDCSubject(subject string) bool {
	if subject == "" || len(subject) > maxOIDCSubjectBytes {
		return false
	}
	for _, r := range subject {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// relinkBindNewSubject binds the new link to a provider (issue 2558): a sign-in
// matches (provider key, issuer, subject), so a link with no binding signs in
// only through the environment provider. A replaced subject keeps the bindings
// of the subject it replaces, and ONLY those: the same provider re-created the
// user, so a replaced subject that was unbound stays unbound, and gains no
// binding its predecessor did not have. A subject ADDED to an account with no
// OIDC link is bound to the enabled stored OIDC provider, the one the user
// signs in through; with none, it stays unbound for the environment provider
// to bind.
func relinkBindNewSubject(ctx context.Context, tx pgx.Tx, plan OIDCRelinkPlan) error {
	newRef := identityrepo.OIDCProviderRefPrefix + plan.Add
	if plan.Remove != "" {
		if _, err := identityrepo.CopyLinkBindings(ctx, tx, plan.UserID,
			identityrepo.OIDCProviderRefPrefix+plan.Remove, newRef); err != nil {
			return fmt.Errorf("oidc relink: %w", err)
		}
		return nil
	}
	if _, err := identityrepo.BindLinkToEnabledProvider(ctx, tx, plan.UserID, newRef); err != nil {
		return fmt.Errorf("oidc relink: %w", err)
	}
	return nil
}

// RelinkOIDCIdentityTx plans, and with Apply writes, one relink in tx.
func RelinkOIDCIdentityTx(ctx context.Context, tx pgx.Tx, req OIDCRelinkRequest) (OIDCRelinkPlan, error) {
	req.User = strings.TrimSpace(req.User)
	if req.Clear == (req.NewSubject != "") {
		return OIDCRelinkPlan{}, ErrRelinkInvalidOperation
	}
	if req.NewSubject != "" && !validOIDCSubject(req.NewSubject) {
		return OIDCRelinkPlan{}, ErrRelinkInvalidSubject
	}
	if req.OldSubject != "" && !validOIDCSubject(req.OldSubject) {
		return OIDCRelinkPlan{}, ErrRelinkInvalidSubject
	}
	if req.NewSubject != "" {
		// The login path's lock, taken before anything reads the subject and
		// before the account row is locked, in the order provisioning takes
		// them (subject lock, then rows), so the two cannot deadlock.
		if err := sqlcgen.New(tx).AcquireAuthProviderAdvisoryLock(ctx,
			identityrepo.OIDCProviderRefPrefix+req.NewSubject); err != nil {
			return OIDCRelinkPlan{}, fmt.Errorf("oidc relink: lock the new subject: %w", err)
		}
	}

	plan, err := relinkResolveUser(ctx, tx, req.User)
	if err != nil {
		return OIDCRelinkPlan{}, err
	}
	rows, err := tx.Query(ctx, `
SELECT provider_ref FROM public.auth_core__user_provider
WHERE user_id = $1 AND provider_ref LIKE $2
ORDER BY provider_ref
FOR UPDATE`, plan.UserID, identityrepo.OIDCProviderRefPrefix+"%")
	if err != nil {
		return OIDCRelinkPlan{}, fmt.Errorf("oidc relink: read the links: %w", err)
	}
	refs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return OIDCRelinkPlan{}, fmt.Errorf("oidc relink: read the links: %w", err)
	}
	for _, ref := range refs {
		plan.Links = append(plan.Links, strings.TrimPrefix(ref, identityrepo.OIDCProviderRefPrefix))
	}

	switch {
	case req.OldSubject != "":
		found := false
		for _, link := range plan.Links {
			found = found || link == req.OldSubject
		}
		if !found {
			return plan, ErrRelinkOldLinkNotFound
		}
		plan.Remove = req.OldSubject
	case len(plan.Links) == 1:
		plan.Remove = plan.Links[0]
	case len(plan.Links) > 1:
		// Two providers, or a link added by hand: the operator names it.
		if req.NewSubject == "" || !slices.Contains(plan.Links, req.NewSubject) {
			return plan, ErrRelinkAmbiguousLink
		}
	}

	if req.NewSubject != "" {
		if slices.Contains(plan.Links, req.NewSubject) {
			plan.Remove, plan.NoChange = "", true
			return plan, nil
		}
		var holder objectids.UserID
		err := tx.QueryRow(ctx, `
SELECT user_id FROM public.auth_core__user_provider WHERE provider_ref = $1`,
			identityrepo.OIDCProviderRefPrefix+req.NewSubject).Scan(&holder)
		switch {
		case err == nil:
			return plan, fmt.Errorf("%w (user id %s)", ErrRelinkSubjectTaken, holder)
		case !errors.Is(err, pgx.ErrNoRows):
			return plan, fmt.Errorf("oidc relink: check the new subject: %w", err)
		}
		var scim bool
		if err := tx.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM elitea_auth.scim_users WHERE user_id = $1)`, plan.UserID).Scan(&scim); err != nil {
			return plan, fmt.Errorf("oidc relink: read the SCIM record: %w", err)
		}
		if scim {
			return plan, ErrRelinkSCIMAccount
		}
		plan.Add = req.NewSubject
	} else if plan.Remove == "" {
		plan.NoChange = true
		return plan, nil
	}

	if !req.Apply {
		return plan, nil
	}
	operatorID, parsedOperator := objectids.Param[objectids.UserID](strings.TrimSpace(req.Operator))
	if !parsedOperator {
		return plan, errors.New("oidc relink: the operator must be an auth_core user id (a GUID)")
	}

	if plan.Add != "" {
		if _, err := tx.Exec(ctx, `
INSERT INTO public.auth_core__user_provider (user_id, provider_ref) VALUES ($1, $2)`,
			plan.UserID, identityrepo.OIDCProviderRefPrefix+plan.Add); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				// The advisory lock makes this unreachable for a login; a
				// writer that does not take it can still win the race.
				return plan, ErrRelinkSubjectTaken
			}
			return plan, fmt.Errorf("oidc relink: add the new link: %w", err)
		}
		if err := relinkBindNewSubject(ctx, tx, plan); err != nil {
			return plan, err
		}
	}
	// Removed AFTER the new link is bound, because relinkBindNewSubject copies
	// the old link's bindings (shared migration 0258). They are deleted here
	// explicitly as well: the foreign key that cascades them exists only where
	// auth_core__user_provider existed when 0258 ran.
	if plan.Remove != "" {
		oldRef := identityrepo.OIDCProviderRefPrefix + plan.Remove
		if _, err := tx.Exec(ctx, `
DELETE FROM elitea_auth.identity_bindings WHERE user_id = $1 AND provider_ref = $2`,
			plan.UserID, oldRef); err != nil {
			return plan, fmt.Errorf("oidc relink: remove the old bindings: %w", err)
		}
		if _, err := tx.Exec(ctx, `
DELETE FROM public.auth_core__user_provider WHERE user_id = $1 AND provider_ref = $2`,
			plan.UserID, oldRef); err != nil {
			return plan, fmt.Errorf("oidc relink: remove the old link: %w", err)
		}
	}

	action := ActionOIDCLinkReplaced
	switch {
	case plan.Add == "":
		action = ActionOIDCLinkCleared
	case plan.Remove == "":
		action = ActionOIDCLinkAdded
	}
	// No subject, and no digest of one, goes into the event. A subject is
	// often guessable (a numeric GitHub id, an email address), so an unsalted
	// digest of it is the subject in all but name. The event records the
	// action, the account, the operator and the provider namespace. The
	// provider binding of the new link is copied from the old one, or is the
	// enabled provider (relinkBindNewSubject); the command names neither.
	reasons := []string{"provider_namespace:oidc", "via:oidc-relink"}
	appender, err := securityaudit.NewPostgresAppender("elitea-main/oidc-relink")
	if err != nil {
		return plan, fmt.Errorf("oidc relink: the audit appender: %w", err)
	}
	record, err := appender.AppendRecord(ctx, tx, securityaudit.SecurityEvent{
		Type:         securityaudit.TypeIdentityLinkChanged,
		Action:       action,
		Effect:       securityaudit.EffectAllow,
		Reasons:      reasons,
		PrincipalRef: userref.Ref(operatorID),
		ResourceType: "user",
		ResourceID:   plan.UserID.String(),
	})
	if err != nil {
		return plan, fmt.Errorf("oidc relink: append the audit event: %w", err)
	}
	plan.Applied, plan.AuditEventID = true, record.EventID
	return plan, nil
}

// relinkResolveUser finds the one account that user names.
func relinkResolveUser(ctx context.Context, tx pgx.Tx, user string) (OIDCRelinkPlan, error) {
	if user == "" {
		return OIDCRelinkPlan{}, ErrRelinkUserNotFound
	}
	query := `
SELECT id, coalesce(email, ''), suspended FROM public.auth_core__user
WHERE lower(email) = lower($1)
ORDER BY seq
LIMIT 2
FOR UPDATE`
	var arg any = user
	if id, parsed := objectids.Param[objectids.UserID](user); parsed {
		query = `
SELECT id, coalesce(email, ''), suspended FROM public.auth_core__user
WHERE id = $1
FOR UPDATE`
		arg = id
	}
	rows, err := tx.Query(ctx, query, arg)
	if err != nil {
		return OIDCRelinkPlan{}, fmt.Errorf("oidc relink: read the account: %w", err)
	}
	plans, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (OIDCRelinkPlan, error) {
		var plan OIDCRelinkPlan
		err := row.Scan(&plan.UserID, &plan.Email, &plan.Suspended)
		return plan, err
	})
	if err != nil {
		return OIDCRelinkPlan{}, fmt.Errorf("oidc relink: read the account: %w", err)
	}
	switch len(plans) {
	case 0:
		return OIDCRelinkPlan{}, ErrRelinkUserNotFound
	case 1:
		return plans[0], nil
	default:
		return OIDCRelinkPlan{}, ErrRelinkAmbiguousUser
	}
}
