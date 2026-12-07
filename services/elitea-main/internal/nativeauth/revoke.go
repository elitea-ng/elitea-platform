package nativeauth

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// RevokeUserSessions is the DEACTIVATION HOOK (ADR-0025 WP3, coordinator
// decision 10): it revokes every live native device session of one user AND
// every live server-side browser session of that user (single sign-on and
// Form), inside the CALLER's
// transaction, so both commit or roll back with the suspension that caused
// them. It returns how many native families it revoked.
//
// Every write that sets auth_core__user.suspended to true must call it; the
// guard test TestEverySuspensionWriteRevokesNativeSessions fails the build
// when a new write site does not.
//
// reason is normally ReasonUserDeactivated; revokedBy is the acting operator's
// user id, or nil for an identity-provider push.
//
// Revocation is permanent: reactivating the user resurrects no device and no
// browser session. The read-time owner checks (AccessValidator, Refresh, the
// principal validator) are the backstop for a write path that forgot to call
// this.
//
// The browser half closes an adjacent defect: browsersession.Manager.RevokeUser
// had no caller, so a suspended user's browser session stayed valid until
// its own expiry (the principal re-check refused each request, but the
// session row still read as live).
func RevokeUserSessions(ctx context.Context, tx pgx.Tx, userID int64, reason string, revokedBy *int64) (int64, error) {
	if tx == nil {
		return 0, fmt.Errorf("nativeauth: revoke user sessions: no transaction")
	}
	ids, err := collectIDs(ctx, tx, `
		SELECT id::text FROM elitea_auth.native_sessions
		WHERE user_id = $1 AND revoked_at IS NULL
		ORDER BY id
		FOR UPDATE`, userID)
	if err != nil {
		return 0, fmt.Errorf("nativeauth: list user sessions: %w", err)
	}
	var count int64
	for _, id := range ids {
		revoked, err := revokeFamily(ctx, tx, id, reason, revokedBy)
		if err != nil {
			return 0, fmt.Errorf("nativeauth: revoke user session: %w", err)
		}
		if revoked {
			count++
		}
	}
	// The same SQL as browsersession.PostgresStore.RevokeAllForUser, on the
	// caller's transaction. The end (shared 0200) is what the session audit
	// relay turns into a session.revoke event, so the event exists only if
	// the caller's transaction commits.
	if _, err := tx.Exec(ctx, `
		UPDATE elitea_auth.browser_sessions
		SET revoked_at = now(),
		    ended_at = COALESCE(ended_at, now()),
		    end_reason = COALESCE(end_reason, 'revoked')
		WHERE user_id = $1 AND revoked_at IS NULL`, userID); err != nil {
		return 0, fmt.Errorf("nativeauth: revoke browser sessions: %w", err)
	}
	// The person's Form sessions end the same way (shared 0340, ADR-0058
	// E10.3b): stamped revoked, and absent to every read from the commit on,
	// so the relay's Form arm writes session.revoke for each.
	if _, err := tx.Exec(ctx, RevokeFormSessionsSQL, userID); err != nil {
		return 0, fmt.Errorf("nativeauth: revoke Form sessions: %w", err)
	}
	return count, nil
}

// RevokeFormSessionsSQL ends every live Form session of the person $1
// (elitea_auth.form_sessions, shared 0340) as a revocation: ended now with
// the reason `revoked`, and expires_at moved to the same moment, as a Form
// sign-out does, so every reader that filters on expires_at > now() finds
// the row absent at once. The first end wins: a row already ended or expired
// keeps its end. The session lifecycle relay turns the end into a
// session.revoke event with provider=form. A row a previous release wrote
// names no person in the column and is not matched; the principal check
// refuses it on its next request, as before.
const RevokeFormSessionsSQL = `
UPDATE elitea_auth.form_sessions
SET ended_at = now(), end_reason = 'revoked', expires_at = LEAST(expires_at, now())
WHERE user_id = $1 AND ended_at IS NULL AND expires_at > now()`
