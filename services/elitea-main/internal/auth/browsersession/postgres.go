package browsersession

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// PostgresStore is elitea_auth.browser_sessions.
//
// The table holds no session identifier (shared 0368, issue 2962). Every
// statement here finds a row by id_hash, the SHA-256 of the identifier the
// cookie carries (IDHash); the id column is a random row key that the
// database assigns.
type PostgresStore struct {
	pool *pgxpool.Pool
	// stepUpAppender writes the session_reauthenticated event of a step-up;
	// nil is the security audit outbox. A test sets a failing one.
	stepUpAppender securityaudit.Appender
}

// NewPostgresStore builds the store. A nil pool is refused: a store that
// cannot read would answer ErrNotFound for every live session, which reads as
// "everybody is signed out" and is the worst possible failure shape here.
func NewPostgresStore(pool *pgxpool.Pool) (*PostgresStore, error) {
	if pool == nil {
		return nil, errors.New("browsersession: a database pool is required")
	}
	return &PostgresStore{pool: pool}, nil
}

func (s *PostgresStore) Insert(ctx context.Context, session Session) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO elitea_auth.browser_sessions (
			id_hash, user_id, email, provider, provider_session_index,
			created_at, last_seen_at, expires_at, idle_timeout_seconds,
			authenticated_at, authentication_proven, idp_id
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
		IDHash(session.ID), session.UserID, session.Email, session.Provider,
		session.ProviderSessionIndex, session.CreatedAt, session.LastSeenAt,
		session.ExpiresAt, int32(session.IdleTimeout/time.Second),
		authenticatedAtParameter(session.AuthenticatedAt),
		session.AuthenticationProven && !session.AuthenticatedAt.IsZero(),
		identityProviderParameter(session.IdentityProvider),
	)
	if err != nil {
		return fmt.Errorf("browsersession: insert session: %w", err)
	}
	return nil
}

// identityProviderParameter writes NULL for no identity provider, and for a
// value the column's check would refuse: losing the provider name is better
// than losing the sign-in.
func identityProviderParameter(key string) any {
	if key = IdentityProviderKey(key); key == "" {
		return nil
	}
	return key
}

// authenticatedAtParameter writes NULL for a zero time: an unknown
// authentication time, which the reader answers as zero again.
func authenticatedAtParameter(at time.Time) any {
	if at.IsZero() {
		return nil
	}
	return at
}

func (s *PostgresStore) Get(ctx context.Context, id string) (Session, error) {
	var (
		session         Session
		idle            int32
		authenticatedAt *time.Time
	)
	err := s.pool.QueryRow(ctx, `
		SELECT user_id, email, provider, provider_session_index,
		       created_at, last_seen_at, expires_at, idle_timeout_seconds, revoked_at,
		       ref, ended_at, COALESCE(end_reason, ''),
		       authenticated_at, authentication_proven
		FROM elitea_auth.browser_sessions
		WHERE id_hash = $1`, IDHash(id),
	).Scan(
		&session.UserID, &session.Email, &session.Provider,
		&session.ProviderSessionIndex, &session.CreatedAt, &session.LastSeenAt,
		&session.ExpiresAt, &idle, &session.RevokedAt,
		&session.Ref, &session.EndedAt, &session.EndReason,
		&authenticatedAt, &session.AuthenticationProven,
	)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Session{}, ErrNotFound
	case err != nil:
		// NOT ErrNotFound. A pool timeout is not a statement that the session
		// does not exist, and reporting it as one signs out every user for as
		// long as the database is unreachable. apimw.Auth answers 503 for an
		// error it cannot classify.
		return Session{}, fmt.Errorf("browsersession: read session: %w", err)
	}
	// The identifier is the caller's, never read back: the row has none.
	session.ID = id
	session.IdleTimeout = time.Duration(idle) * time.Second
	// NULL is an unknown authentication time (an id_token without auth_time,
	// or a row a replica of the previous release wrote during the upgrade):
	// the zero time, which no recent-authentication check accepts. Rows that
	// existed before shared 0262 were backfilled from created_at.
	if authenticatedAt != nil {
		session.AuthenticatedAt = authenticatedAt.UTC()
	} else {
		session.AuthenticationProven = false
	}
	return session, nil
}

func (s *PostgresStore) Touch(ctx context.Context, id string, seenAt time.Time) error {
	// last_seen_at ONLY. authenticated_at (shared 0262) is the person's last
	// authentication, and a request is not one: a refresh that moved it would
	// let a session kept alive by background polling pass every "signed in
	// within the last 15 minutes" check forever.
	//
	// The WHERE clause repeats the throttle. Two replicas can decide to touch
	// the same session in the same second, and without it the later one writes
	// an older timestamp over a newer one.
	_, err := s.pool.Exec(ctx, `
		UPDATE elitea_auth.browser_sessions
		SET last_seen_at = $2
		WHERE id_hash = $1 AND last_seen_at < $2`, IDHash(id), seenAt)
	if err != nil {
		return fmt.Errorf("browsersession: touch session: %w", err)
	}
	return nil
}

func (s *PostgresStore) Revoke(ctx context.Context, id string, revokedAt time.Time) error {
	// `revoked_at IS NULL` keeps the FIRST revocation's timestamp. A logout
	// replayed by a browser retry must not rewrite when the session ended.
	// The end (shared 0200) keeps the first end too: a session that already
	// expired stays expired in its audit record.
	//
	// The elevation bound to the session ends with it, in the same
	// transaction, with the end reason `logout` (ADR-0059 R2.11). Only THAT
	// session's elevation: another session of the same person keeps its own.
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		adminaccess.LockSessionElevations(ctx, tx, IDHash(id), objectids.UserID{})
		refs, err := revokeReturningRefs(ctx, tx, `
		UPDATE elitea_auth.browser_sessions
		SET revoked_at = $2,
		    ended_at = COALESCE(ended_at, $2),
		    end_reason = COALESCE(end_reason, 'logout')
		WHERE id_hash = $1 AND revoked_at IS NULL
		RETURNING ref`, IDHash(id), revokedAt)
		if err != nil {
			return err
		}
		for _, ref := range refs {
			adminaccess.EndSessionElevations(ctx, tx, elevationAppender(), ref, adminaccess.ElevationEndLogout, revokedAt)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("browsersession: revoke session: %w", err)
	}
	return nil
}

func (s *PostgresStore) RevokeAllForUser(
	ctx context.Context, userID objectids.UserID, revokedAt time.Time,
) (int64, error) {
	// Each session's elevation ends with it, with the end reason
	// `session_revoked` (ADR-0059 R2.11).
	var revoked int64
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		adminaccess.LockSessionElevations(ctx, tx, nil, userID)
		refs, err := revokeReturningRefs(ctx, tx, `
		UPDATE elitea_auth.browser_sessions
		SET revoked_at = $2,
		    ended_at = COALESCE(ended_at, $2),
		    end_reason = COALESCE(end_reason, 'revoked')
		WHERE user_id = $1 AND revoked_at IS NULL
		RETURNING ref`, userID, revokedAt)
		if err != nil {
			return err
		}
		revoked = int64(len(refs))
		for _, ref := range refs {
			adminaccess.EndSessionElevations(ctx, tx, elevationAppender(), ref,
				adminaccess.ElevationEndSessionRevoked, revokedAt)
		}
		// The person's Form sessions end as revoked too, with the
		// deactivation hook's statement (shared 0340, ADR-0058 E10.3b), so
		// the relay's Form arm writes session.revoke for each, and their
		// elevations end with them.
		formRefs, err := revokeReturningRefs(ctx, tx, nativeauth.RevokeFormSessionsSQL, userID)
		if err != nil {
			return err
		}
		for _, ref := range formRefs {
			adminaccess.EndSessionElevations(ctx, tx, elevationAppender(), ref,
				adminaccess.ElevationEndSessionRevoked, revokedAt)
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("browsersession: revoke sessions of user: %w", err)
	}
	return revoked, nil
}

// revokeReturningRefs runs a revocation that returns the refs it revoked.
func revokeReturningRefs(ctx context.Context, tx pgx.Tx, sql string, args ...any) ([]int64, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

// elevationAppender writes the `ended` events of the elevations a
// revocation ends. A failed append never fails the revocation
// (adminaccess.EndSessionElevations).
func elevationAppender() securityaudit.Appender {
	appender, err := securityaudit.NewPostgresAppender(adminaccess.PersonEndAppenderSource)
	if err != nil {
		return securityaudit.FailingAppender{Err: err}
	}
	return appender
}

// MarkEnded stamps a session ended at its deadline, once (EndMarker). A row
// already ended or revoked keeps its first end.
func (s *PostgresStore) MarkEnded(ctx context.Context, id, reason string, endedAt time.Time) error {
	switch reason {
	case EndIdle, EndAbsolute:
	default:
		return fmt.Errorf("browsersession: %q is not an expiry", reason)
	}
	_, err := s.pool.Exec(ctx, `
		UPDATE elitea_auth.browser_sessions
		SET ended_at = $3, end_reason = $2
		WHERE id_hash = $1 AND ended_at IS NULL AND revoked_at IS NULL`, IDHash(id), reason, endedAt)
	if err != nil {
		return fmt.Errorf("browsersession: record the session end: %w", err)
	}
	return nil
}

// DeleteExpired removes rows nothing can ever authenticate with again.
//
// It is a SWEEP, not part of validation: a row past its absolute deadline
// already fails Usable, so this only bounds the table. `grace` keeps a
// just-expired session readable for a short while, so an operator answering
// "why was I signed out" still has the row.
func (s *PostgresStore) DeleteExpired(ctx context.Context, now time.Time, grace time.Duration) (int64, error) {
	if grace < 0 {
		grace = 0
	}
	tag, err := s.pool.Exec(ctx, `
		DELETE FROM elitea_auth.browser_sessions
		WHERE expires_at < $1`, now.Add(-grace))
	if err != nil {
		return 0, fmt.Errorf("browsersession: sweep expired sessions: %w", err)
	}
	return tag.RowsAffected(), nil
}

// EndsSessionElevations implements adminaccess.SessionElevationEnder: Revoke
// and RevokeAllForUser end the elevations of the sessions they revoke
// (ADR-0059 R2.11).
func (s *PostgresStore) EndsSessionElevations() bool { return s != nil && s.pool != nil }

// StepUp renews a session's authentication time in place and replaces its
// secret identifier, with its admin.access.changed event (StepUpStore). The
// reference, the expiry, the idle timeout and the person are not written.
func (s *PostgresStore) StepUp(ctx context.Context, step StepUp) (bool, error) {
	stepped := false
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
		UPDATE elitea_auth.browser_sessions
		SET id_hash = $2,
		    authenticated_at = $6,
		    authentication_proven = true,
		    provider_session_index = COALESCE(NULLIF($7, ''), provider_session_index),
		    last_seen_at = GREATEST(last_seen_at, $8)
		WHERE id_hash = $1 AND ref = $3 AND user_id = $4 AND provider = $5
		  AND revoked_at IS NULL AND ended_at IS NULL AND expires_at > $8
		  AND (authenticated_at IS NULL OR authenticated_at < $6)`,
			IDHash(step.OldID), IDHash(step.NewID), step.Ref, step.UserID, step.Provider,
			step.AuthenticatedAt, step.ProviderSessionIndex, step.Now)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return nil
		}
		appender := s.stepUpAppender
		if appender == nil {
			if appender, err = securityaudit.NewPostgresAppender(stepUpAppenderSource); err != nil {
				return err
			}
		}
		if err := appender.Append(ctx, tx, stepUpEvent(step)); err != nil {
			return err
		}
		stepped = true
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("browsersession: re-authenticate session: %w", err)
	}
	return stepped, nil
}

// stepUpAppenderSource is the source of the session_reauthenticated event.
const stepUpAppenderSource = "elitea-main/auth"

func stepUpEvent(step StepUp) securityaudit.SecurityEvent {
	ref := strconv.FormatInt(step.Ref, 10)
	return securityaudit.NewAdminAccessChanged(securityaudit.AdminAccessChanged{
		ActorUserID:       step.UserID,
		SubjectType:       "user",
		SubjectID:         step.UserID.String(),
		AuthenticationRef: "browser_session:" + ref,
		Change: securityaudit.AccessChange{
			Kind:   securityaudit.AccessSessionReauthenticated,
			Fields: []string{"authenticated_at", "session_secret"},
		},
	})
}

// IDHash is the row key of a session identifier: the SHA-256 of the
// identifier string (elitea_auth.browser_sessions.id_hash, shared 0368). The
// identifier is the credential, so only this hash is ever stored or sent to
// the database.
func IDHash(id string) []byte {
	sum := sha256.Sum256([]byte(id))
	return sum[:]
}
