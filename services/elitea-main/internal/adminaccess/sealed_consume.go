package adminaccess

// The consume of a sealed credential and the record of a refused sign-in
// (ADR-0059 decision 5, "Path 2"; story R2.7b, issue 2600). The sign-in page
// (internal/api/browserauth/sealed.go) calls them; the session and the
// elevation it starts are browsersession.StartSealedSession's.

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// SealedSignInRoute is the route of the sealed break-glass sign-in page,
// GET to render and POST to submit (browserauth.SealedSignInPath is this
// constant). It is the replacement marker of R2.7 that the sunset check
// reads (scripts/ci/check-sunset.mjs, row "sealed sign-in route"): keep the
// declaration in this form, a rename reads as the replacement being gone.
const SealedSignInRoute = "/auth/break-glass"

// SealedSignInRefusedAction is the Action of the decision event a refused
// sealed sign-in writes (effect deny). Its reason codes are the cause
// (`cause:<SealedRefusal>`) and a keyed digest of the client
// (`client:<hex>`), never a text the caller supplied. R2.4 derives
// access.break_glass_refused from repeated events of one client.
const SealedSignInRefusedAction = "admin.elevation.sealed_signin_refused"

// ConsumeSealedCredential marks a credential used at at, in ONE statement:
// the row is updated only while it is unused, unrevoked and unexpired and its
// bound person is an unsuspended account, so two submissions of one
// credential at the same moment cannot both succeed, and a credential of a
// person who is not active stays unused. The credential_used event is written
// on tx under one savepoint with the update: a failed append leaves the
// credential unused.
//
// A credential that the statement did not update is refused with the cause
// read back from the row (SealedRefusalOf): inactive_user, used, revoked or
// expired.
func ConsumeSealedCredential(ctx context.Context, tx pgx.Tx, appender securityaudit.Appender,
	id uuid.UUID, at time.Time, correlationID string,
) (SealedCredential, error) {
	switch {
	case at.IsZero():
		return SealedCredential{}, fmt.Errorf("%w: no time given", ErrSealedCredentialInvalid)
	case appender == nil:
		return SealedCredential{}, ErrElevationNoAppender
	case tx == nil:
		return SealedCredential{}, errors.New("consume sealed credential: no transaction")
	}
	at = at.UTC()
	var credential SealedCredential
	err := withSavepoint(ctx, tx, func(sp pgx.Tx) error {
		var err error
		credential, err = scanSealed(sp.QueryRow(ctx, `
UPDATE elitea_auth.sealed_credentials credential
SET used_at = GREATEST($2::timestamptz, credential.issued_at)
WHERE credential.id = $1
  AND credential.used_at IS NULL AND credential.revoked_at IS NULL AND credential.expires_at > $2
  AND EXISTS (SELECT 1 FROM public.auth_core__user account
              WHERE account.id = credential.user_id AND account.suspended = false)
RETURNING `+sealedColumns, id, at))
		if err != nil {
			return err
		}
		return AppendElevationEvent(ctx, sp, appender, ElevationEvent{
			Action:        securityaudit.ElevationCredentialUsed,
			Source:        securityaudit.ElevationSourceConsole,
			Elevation:     ElevationRecord{UserID: credential.UserID, Level: credential.Level, Path: ElevationPathSealed},
			ActorUserID:   credential.UserID,
			CredentialID:  credential.ID.String(),
			CorrelationID: correlationID,
			Reasons:       sealedLevelReasons(credential),
		})
	})
	if err == nil {
		return credential, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return SealedCredential{}, fmt.Errorf("consume sealed credential: %w", err)
	}
	current, err := ReadSealedCredential(ctx, tx, id)
	if err != nil {
		return SealedCredential{}, err
	}
	if refusal := SealedUsableAt(current, at); refusal != nil {
		return SealedCredential{}, refusal
	}
	// Usable, and still not updated: its person is not active.
	return SealedCredential{}, sealedRefusalError{SealedRefusalInactive}
}

// sealedLevelReasons are the reason codes every credential event carries.
func sealedLevelReasons(credential SealedCredential) []string {
	reasons := []string{"credential_level:" + credential.Level}
	if credential.Split {
		reasons = append(reasons, "credential_split")
	}
	return reasons
}

// clientDigestPattern is the shape of SealedSignInRefusal.ClientDigest: 32
// lower-case hex digits (128 bits of an HMAC-SHA-256).
var clientDigestPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// SealedSignInRefusal is one refused sealed sign-in, for its decision event.
type SealedSignInRefusal struct {
	Cause SealedRefusal
	// ClientDigest is a keyed digest of the client key, lower-case hex; the
	// address itself is not recorded.
	ClientDigest string
	// CredentialID is the credential the selector named, uuid.Nil when the
	// selector was unknown or the value malformed.
	CredentialID uuid.UUID
	At           time.Time
	// CorrelationID is the request's trace id.
	CorrelationID string
}

// RecordSealedSignInRefusal writes the decision event of one refused sealed
// sign-in on q's transaction. The page writes it for every refusal the
// per-client limiter ADMITTED; a refusal by the source range or by the
// limiter itself writes none, so a flood cannot grow the audit chain beyond
// the limiter's bound.
func RecordSealedSignInRefusal(ctx context.Context, tx pgx.Tx, appender securityaudit.Appender, refusal SealedSignInRefusal) error {
	if appender == nil {
		return ErrElevationNoAppender
	}
	if tx == nil {
		return errors.New("record sealed sign-in refusal: no transaction")
	}
	if refusal.Cause == "" || !clientDigestPattern.MatchString(refusal.ClientDigest) {
		return fmt.Errorf("%w: a refusal names its cause and its client digest", ErrSealedCredentialInvalid)
	}
	event := securityaudit.SecurityEvent{
		Type:          securityaudit.TypeDecision,
		Action:        SealedSignInRefusedAction,
		Effect:        securityaudit.EffectDeny,
		Time:          refusal.At.UTC(),
		Reasons:       []string{"cause:" + string(refusal.Cause), "client:" + refusal.ClientDigest},
		ResourceType:  "sealed_credential",
		CorrelationID: refusal.CorrelationID,
	}
	if refusal.CredentialID != uuid.Nil {
		event.ResourceID = refusal.CredentialID.String()
	}
	if err := appender.Append(ctx, tx, event); err != nil {
		return fmt.Errorf("record sealed sign-in refusal: %w", err)
	}
	return nil
}
