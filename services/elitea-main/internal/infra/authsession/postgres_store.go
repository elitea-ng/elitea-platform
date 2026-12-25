// Package authsession persists Form browser authentication sessions in
// PostgreSQL (elitea_auth.form_sessions, shared migration 0153).
//
// The session ID is the browser cookie's bearer value. A row never holds it:
// every row is keyed on IDHash(id), the hex SHA-256 of the ID. PostgreSQL is
// backed up, so a dump must not hand out live sessions; a plain hash is enough
// because the ID has 256 bits of entropy.
package authsession

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	sessionstate "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/session"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

const (
	MaxRecordBytes       = 64 << 10
	sessionIDRandomBytes = 32
	createAttempts       = 4
	// operationLimit bounds one store operation, as the Redis client's
	// three-second command limit did. An operation that runs out of it fails
	// closed with ErrUnavailable.
	operationLimit = 3 * time.Second
	// lockTimeout bounds the wait for a row lock (rotation against logout).
	// A wait past it fails closed with ErrUnavailable.
	lockTimeout = "500ms"
	// signInLockTimeout bounds the lock waits of Config.OnSignIn, which runs
	// after the rotation's own locks are held. operationLimit still bounds
	// the whole operation.
	signInLockTimeout = "2500ms"
)

var (
	ErrInvalidConfiguration = errors.New("invalid browser session store configuration")
	ErrInvalidID            = errors.New("invalid browser session ID")
	ErrNotFound             = sessionstate.ErrNotFound
	ErrUnavailable          = errors.New("browser session store unavailable")
	ErrIDCollision          = errors.New("browser session ID collision limit reached")
	ErrRotationConflict     = errors.New("browser session changed during rotation")
)

// Config holds the two server-side lifetimes.
//
// TTL is the lifetime of an AUTHENTICATED state (one with a user ID). It is
// the cookie lifetime. PreLoginTTL is the lifetime of every other state: the
// unauthenticated session a login begin creates. It is short on purpose: a
// pre-login session is only useful for the one login transaction bound to
// it, and that transaction lives five minutes.
type Config struct {
	TTL         time.Duration
	PreLoginTTL time.Duration
	// OnSignIn, when set, runs in the transaction that turns an
	// unauthenticated session into an authenticated one (a sign-in, not a
	// re-entry of the password), with the person and the session reference
	// the new row keeps. An error rolls the sign-in back. The Form graph
	// records the local sign-in of an administrator beside single sign-on
	// with it (ADR-0059 R2.15).
	OnSignIn SignInHook
}

// SignInHook is Config.OnSignIn.
type SignInHook func(ctx context.Context, tx pgx.Tx, userID objectids.UserID, sessionRef int64) error

type idGenerator func() (string, error)

// PostgresStore does not own or close the injected pool. Its methods are safe
// for concurrent use.
type PostgresStore struct {
	pool        *pgxpool.Pool
	ttl         time.Duration
	preLoginTTL time.Duration
	generate    idGenerator
	onSignIn    SignInHook
}

// NewPostgresStore creates an unmounted server-side session store.
func NewPostgresStore(pool *pgxpool.Pool, config Config) (*PostgresStore, error) {
	return newPostgresStore(pool, config, randomSessionID)
}

func newPostgresStore(pool *pgxpool.Pool, config Config, generate idGenerator) (*PostgresStore, error) {
	if pool == nil || generate == nil {
		return nil, ErrInvalidConfiguration
	}
	if config.TTL < time.Millisecond || config.PreLoginTTL < time.Millisecond ||
		config.PreLoginTTL > config.TTL {
		return nil, fmt.Errorf("%w: lifetimes must be at least one millisecond, pre-login at most the full lifetime",
			ErrInvalidConfiguration)
	}
	return &PostgresStore{
		pool:        pool,
		ttl:         config.TTL,
		preLoginTTL: config.PreLoginTTL,
		generate:    generate,
		onSignIn:    config.OnSignIn,
	}, nil
}

// replaceExpiredRow is the ON CONFLICT clause of every insert. An existing
// LIVE row is never overwritten; an expired row under the same ID is absent
// to every read, so it is replaced, exactly as an expired Redis key no longer
// blocked SET NX, but only once it owes no session audit event (shared 0340):
// a row without a person, or one whose start and end are both recorded. The
// replacement is a new session: a new ref, a new start, no end.
const replaceExpiredRow = `
ON CONFLICT (id_hash) DO UPDATE
    SET record = EXCLUDED.record, expires_at = EXCLUDED.expires_at,
        authenticated_at = EXCLUDED.authenticated_at, user_id = EXCLUDED.user_id,
        ref = DEFAULT, created_at = DEFAULT, ended_at = NULL, end_reason = NULL,
        start_audited_at = NULL, end_audited_at = NULL
    WHERE current.expires_at <= now()
      AND (current.user_id IS NULL
           OR (current.start_audited_at IS NOT NULL AND current.ended_at IS NOT NULL
               AND current.end_audited_at IS NOT NULL))`

// insertSQL creates a row under a fresh ID (see replaceExpiredRow).
//
// authenticated_at (shared 0264) travels beside the record; see
// sessionstate.State.AuthenticatedAt. user_id (shared 0340) is the record's
// person, NULL before the sign-in: the session lifecycle relay
// (browsersession.Lifecycle) records the sign-in, sign-out and expiry of a
// row that names one. created_at takes its default, the sign-in time.
const insertSQL = `
INSERT INTO elitea_auth.form_sessions AS current (id_hash, record, expires_at, authenticated_at, user_id)
VALUES ($1, $2, now() + make_interval(secs => $3::double precision / 1000), $4, $5)` + replaceExpiredRow

// insertAtSQL is insertSQL with an absolute expiry (a rotation that keeps the
// remaining lifetime).
const insertAtSQL = `
INSERT INTO elitea_auth.form_sessions AS current (id_hash, record, expires_at, authenticated_at, user_id)
VALUES ($1, $2, $3, $4, $5)` + replaceExpiredRow

// endForLogoutSQL ends the session id_hash $1 for a sign-out, in one
// statement. An authenticated row that is live is NOT deleted: it is stamped
// ended (logout) and its expires_at moves to the same moment, so every reader
// that filters on expires_at > now() finds it absent, as it found a deleted
// row absent, and the lifecycle relay writes its session.logout event. The
// retention sweep deletes it once that event is recorded. A row without a
// person (the pre-login row of a login begin) owes no event and is deleted.
// An authenticated row that already expired or ended is left as it is: the
// relay records its expiry, and the first end wins. The answer is the row's
// record, whether it was live, and its ref; no row answers nothing.
const endForLogoutSQL = `
WITH target AS (
    SELECT id_hash, record, ref, user_id,
           expires_at > now() AND ended_at IS NULL AS live
    FROM elitea_auth.form_sessions
    WHERE id_hash = $1
    FOR UPDATE
), ended AS (
    UPDATE elitea_auth.form_sessions AS s
    SET ended_at = now(), end_reason = 'logout', expires_at = LEAST(s.expires_at, now())
    FROM target
    WHERE s.id_hash = target.id_hash AND target.user_id IS NOT NULL AND target.live
    RETURNING 1
), gone AS (
    DELETE FROM elitea_auth.form_sessions AS s
    USING target
    WHERE s.id_hash = target.id_hash AND target.user_id IS NULL
    RETURNING 1
)
SELECT record, live, ref FROM target`

// Create stores state under a fresh opaque ID. Existing live rows are never
// overwritten; a bounded number of random-ID collisions is retried.
func (s *PostgresStore) Create(ctx context.Context, state sessionstate.State) (string, error) {
	record, ttl, err := s.encodeForCreate(state)
	if err != nil {
		return "", err
	}
	opCtx, cancel := context.WithTimeout(ctx, operationLimit)
	defer cancel()

	for range createAttempts {
		id, err := s.generate()
		if err != nil {
			return "", fmt.Errorf("generate browser session ID: %w", err)
		}
		if !validSessionID(id) {
			return "", ErrInvalidID
		}
		tag, err := s.pool.Exec(opCtx, insertSQL, IDHash(id), record, ttl.Milliseconds(),
			authenticatedAtParameter(state.AuthenticatedAt), userIDParameter(state.UserID))
		if err != nil {
			return "", storeError(ctx, "create", err)
		}
		if tag.RowsAffected() == 1 {
			return id, nil
		}
	}
	return "", ErrIDCollision
}

// Read returns only a supported, bounded state whose row has not expired.
//
// Read runs on every edge request that carries a Form cookie (flow.Authorize)
// and is deliberately not throttled or cached. It is one primary-key SELECT on
// the shared pool, bounded by operationLimit; a cookie that is not a canonical
// 256-bit ID is refused before the database. A live session's request then
// pays a heavier principal re-validation query on this pool anyway, and a
// well-shaped random cookie costs one index miss: what any unauthenticated
// request to a database-backed route costs. A negative cache would add a
// revocation-visibility hazard (a logout on one replica unseen on another)
// for no saving that matters; a rate limit here would turn a flood into
// sign-outs for everyone.
// Provider authentication expiration remains data for the authorization and
// logout boundaries; it does not shorten the independent server-session
// lifetime. Malformed records, unknown schema versions, and dependency
// failures fail closed.
func (s *PostgresStore) Read(ctx context.Context, id string) (sessionstate.State, error) {
	state, _, err := s.readRecord(ctx, id)
	return state, err
}

// authenticatedAtParameter writes NULL for an unknown authentication time.
func authenticatedAtParameter(at *time.Time) any {
	if at == nil || at.IsZero() {
		return nil
	}
	return at.UTC()
}

// userIDParameter writes NULL for a state without a person.
func userIDParameter(userID *objectids.UserID) any {
	if userID == nil {
		return nil
	}
	return *userID
}

// Delete invalidates id. It is idempotent so repeated logout requests succeed.
// An authenticated session ends as a sign-out (endForLogoutSQL), so the
// lifecycle relay records it. The elevation bound to the session ends with
// it (endFormSessionElevations).
func (s *PostgresStore) Delete(ctx context.Context, id string) error {
	if !validSessionID(id) {
		return ErrInvalidID
	}
	opCtx, cancel := context.WithTimeout(ctx, operationLimit)
	defer cancel()
	err := pgx.BeginFunc(opCtx, s.pool, func(tx pgx.Tx) error {
		var (
			record []byte
			live   bool
			ref    int64
		)
		err := tx.QueryRow(opCtx, endForLogoutSQL, IDHash(id)).Scan(&record, &live, &ref)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		endFormSessionElevations(opCtx, tx, ref)
		return nil
	})
	if err != nil {
		return storeError(ctx, "delete", err)
	}
	return nil
}

// endFormSessionElevations ends the open elevation bound to the Form session
// ref, in the transaction that deletes the session, with the end reason
// `logout` (ADR-0059 R2.11), the same as the browser session store does on a
// revocation. A failure is logged, never returned: a logout is never refused
// for the ledger's sake, and the elevation grants nothing once no session
// presents its reference.
func endFormSessionElevations(ctx context.Context, tx pgx.Tx, ref int64) {
	var appender securityaudit.Appender
	if postgres, err := securityaudit.NewPostgresAppender(adminaccess.PersonEndAppenderSource); err == nil {
		appender = postgres
	} else {
		appender = securityaudit.FailingAppender{Err: err}
	}
	adminaccess.EndSessionElevations(ctx, tx, appender, ref, adminaccess.ElevationEndLogout, time.Now().UTC())
}

// EndsSessionElevations implements adminaccess.SessionElevationEnder: Delete
// and ConsumeForLogout end the elevation of the Form session they delete
// (ADR-0059 R2.11).
func (s *PostgresStore) EndsSessionElevations() bool { return s != nil && s.pool != nil }

// ConsumeForLogout atomically reads and ends the exact session ID
// (endForLogoutSQL: an authenticated row is stamped ended, a pre-login row
// is deleted; either way it is absent to every read after). Missing,
// expired and already ended IDs are idempotent zero-value successes. This operation
// linearizes against RotateAndReplace for the same ID on the row lock: if
// logout wins, rotation finds no row; if rotation wins, the stale logout finds
// no row and cannot revoke the new ID. Session-family tombstones that would
// bridge the latter case are intentionally not in this slice.
func (s *PostgresStore) ConsumeForLogout(ctx context.Context, id string) (sessionstate.State, error) {
	if !validSessionID(id) {
		return sessionstate.State{}, ErrInvalidID
	}
	opCtx, cancel := context.WithTimeout(ctx, operationLimit)
	defer cancel()
	var (
		record []byte
		live   bool
	)
	err := pgx.BeginFunc(opCtx, s.pool, func(tx pgx.Tx) error {
		var ref int64
		if err := tx.QueryRow(opCtx, endForLogoutSQL, IDHash(id)).Scan(&record, &live, &ref); err != nil {
			return err
		}
		// The elevation bound to the session ends with the logout, also
		// when the row had expired already (ADR-0059 R2.11).
		endFormSessionElevations(opCtx, tx, ref)
		return nil
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return sessionstate.State{}, nil
	case err != nil:
		return sessionstate.State{}, storeError(ctx, "consume for logout", err)
	case !live:
		// An expired or ended row is absent; the logout changed nothing.
		return sessionstate.State{}, nil
	}
	if len(record) == 0 || len(record) > MaxRecordBytes {
		return sessionstate.State{}, fmt.Errorf("%w: encoded record size is invalid", sessionstate.ErrInvalidState)
	}
	return decodeRecord(record)
}

// Rotate atomically moves the existing record and its remaining lifetime to a
// fresh ID. The old ID is invalid after success.
func (s *PostgresStore) Rotate(ctx context.Context, id string) (string, error) {
	state, record, err := s.readRecord(ctx, id)
	if err != nil {
		return "", err
	}
	return s.rotateRecord(ctx, id, record, record, 0, state.AuthenticatedAt,
		rotationPeople{current: state.UserID, replacement: state.UserID}, nil)
}

// RotateAndReplace atomically invalidates id and installs replacement under a
// fresh ID with the replacement's full server-session lifetime.
// Authentication callbacks use this operation so an unauthenticated session
// can never become authenticated under the same browser identifier.
func (s *PostgresStore) RotateAndReplace(
	ctx context.Context,
	id string,
	replacement sessionstate.State,
) (string, error) {
	current, currentRecord, err := s.readRecord(ctx, id)
	if err != nil {
		return "", err
	}
	replacementRecord, ttl, err := s.encodeForCreate(replacement)
	if err != nil {
		return "", err
	}
	// A sign-in authenticates a session that had nobody; a re-entry of the
	// password replaces a session that already had its person.
	var signIn func(context.Context, pgx.Tx, int64) error
	if s.onSignIn != nil && current.UserID == nil && replacement.UserID != nil {
		userID := *replacement.UserID
		signIn = func(ctx context.Context, tx pgx.Tx, ref int64) error {
			return s.onSignIn(ctx, tx, userID, ref)
		}
	}
	return s.rotateRecord(ctx, id, currentRecord, replacementRecord, ttl, replacement.AuthenticatedAt,
		rotationPeople{current: current.UserID, replacement: replacement.UserID}, signIn)
}

// rotationPeople is the person of the session before and after a rotation.
type rotationPeople struct {
	current     *objectids.UserID
	replacement *objectids.UserID
}

// continues reports whether the rotation keeps an authenticated session of
// the same person (Rotate, a re-entry of the password): the new row is the
// same session, so it keeps the sign-in time and the start mark.
func (p rotationPeople) continues() bool {
	return p.current != nil && p.replacement != nil && *p.current == *p.replacement
}

// changesPerson reports a rotation that would replace an authenticated
// session with a session of nobody or of somebody else. No caller does that
// (a sign-in replaces a pre-login session); the store refuses it, because
// the old session would go without its end being recorded.
func (p rotationPeople) changesPerson() bool {
	return p.current != nil && !p.continues()
}

// rotateRecord is the two-row compare-and-swap. In one transaction it locks
// the old row, requires it to be live and byte-equal to what the caller read,
// creates the new row (retrying an ID collision), and deletes the old row.
// ttl zero keeps the old row's remaining lifetime. authenticatedAt is the new
// row's authentication time (nil: unknown). people decides the lifecycle
// columns of the new row (shared 0340): a rotation of the same person's
// session keeps the sign-in time and the start mark, so it owes no second
// session.start; a sign-in starts a session the relay records. signIn, when
// set, runs last in the transaction with the reference the new row keeps.
func (s *PostgresStore) rotateRecord(
	ctx context.Context,
	id string,
	currentRecord []byte,
	replacementRecord []byte,
	ttl time.Duration,
	authenticatedAt *time.Time,
	people rotationPeople,
	signIn func(context.Context, pgx.Tx, int64) error,
) (newID string, err error) {
	if people.changesPerson() {
		return "", ErrRotationConflict
	}
	opCtx, cancel := context.WithTimeout(ctx, operationLimit)
	defer cancel()

	tx, err := s.pool.Begin(opCtx)
	if err != nil {
		return "", storeError(ctx, "rotate", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback(context.WithoutCancel(opCtx))
		}
	}()
	if _, err := tx.Exec(opCtx, "SET LOCAL lock_timeout = '"+lockTimeout+"'"); err != nil {
		return "", storeError(ctx, "rotate", err)
	}

	var (
		stored         []byte
		expiresAt      time.Time
		ref            int64
		createdAt      *time.Time
		startAuditedAt *time.Time
	)
	err = tx.QueryRow(opCtx, `
		SELECT record, expires_at, ref, created_at, start_audited_at FROM elitea_auth.form_sessions
		WHERE id_hash = $1 AND expires_at > now() AND ended_at IS NULL
		FOR UPDATE`, IDHash(id),
	).Scan(&stored, &expiresAt, &ref, &createdAt, &startAuditedAt)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", ErrNotFound
	case err != nil:
		return "", storeError(ctx, "rotate", err)
	}
	if !bytes.Equal(stored, currentRecord) {
		return "", ErrRotationConflict
	}

	created := ""
	for range createAttempts {
		candidate, generateErr := s.generate()
		if generateErr != nil {
			return "", fmt.Errorf("generate browser session ID: %w", generateErr)
		}
		if !validSessionID(candidate) {
			return "", ErrInvalidID
		}
		var tag interface{ RowsAffected() int64 }
		if ttl > 0 {
			tag, err = tx.Exec(opCtx, insertSQL, IDHash(candidate), replacementRecord, ttl.Milliseconds(),
				authenticatedAtParameter(authenticatedAt), userIDParameter(people.replacement))
		} else {
			tag, err = tx.Exec(opCtx, insertAtSQL, IDHash(candidate), replacementRecord, expiresAt,
				authenticatedAtParameter(authenticatedAt), userIDParameter(people.replacement))
		}
		if err != nil {
			return "", storeError(ctx, "rotate", err)
		}
		if tag.RowsAffected() == 1 {
			created = candidate
			break
		}
	}
	if created == "" {
		err = ErrIDCollision
		return "", err
	}
	if _, err = tx.Exec(opCtx, `DELETE FROM elitea_auth.form_sessions WHERE id_hash = $1`, IDHash(id)); err != nil {
		return "", storeError(ctx, "rotate", err)
	}
	// The new row is the same session under a fresh identifier, so it keeps
	// the reference (shared 0266) that runs and elevations name. The old row
	// is gone first: the reference is unique. A rotation of the same person's
	// session also keeps its sign-in time and start mark (shared 0340), so a
	// start the relay has not recorded yet is still owed by the new row and
	// one it recorded is not recorded twice. Any other rotation (a sign-in)
	// starts the session now.
	if _, err = tx.Exec(opCtx, `
		UPDATE elitea_auth.form_sessions
		SET ref = $2,
		    created_at = CASE WHEN $3::boolean THEN $4::timestamptz ELSE now() END,
		    start_audited_at = CASE WHEN $3::boolean THEN $5::timestamptz END
		WHERE id_hash = $1`,
		IDHash(created), ref, people.continues(), createdAt, startAuditedAt); err != nil {
		return "", storeError(ctx, "rotate", err)
	}
	if signIn != nil {
		// lockTimeout bounds rotation against logout on the session row. The
		// sign-in record waits on other locks (the security audit chain
		// head), so it gets its own, longer bound inside operationLimit.
		if _, err = tx.Exec(opCtx, "SET LOCAL lock_timeout = '"+signInLockTimeout+"'"); err != nil {
			return "", storeError(ctx, "sign-in record", err)
		}
		if err = signIn(opCtx, tx, ref); err != nil {
			return "", storeError(ctx, "sign-in record", err)
		}
	}
	if err = tx.Commit(opCtx); err != nil {
		return "", storeError(ctx, "rotate", err)
	}
	return created, nil
}

// encodeForCreate returns the record and the lifetime that its state earns:
// TTL for an authenticated state, PreLoginTTL for any other.
func (s *PostgresStore) encodeForCreate(state sessionstate.State) ([]byte, time.Duration, error) {
	if state.SchemaVersion == 0 {
		state.SchemaVersion = sessionstate.CurrentSchemaVersion
	}
	if len(state.ProviderAttributes) == 0 {
		state.ProviderAttributes = json.RawMessage("{}")
	}
	if state.Expiration != nil {
		expiration := state.Expiration.UTC()
		state.Expiration = &expiration
	}
	if err := state.Validate(); err != nil {
		return nil, 0, err
	}

	record, err := json.Marshal(state)
	if err != nil {
		return nil, 0, fmt.Errorf("encode browser session: %w", err)
	}
	if len(record) > MaxRecordBytes {
		return nil, 0, fmt.Errorf("%w: encoded record is too large", sessionstate.ErrInvalidState)
	}
	if state.UserID != nil {
		return record, s.ttl, nil
	}
	return record, s.preLoginTTL, nil
}

func (s *PostgresStore) readRecord(ctx context.Context, id string) (sessionstate.State, []byte, error) {
	if !validSessionID(id) {
		return sessionstate.State{}, nil, ErrInvalidID
	}
	opCtx, cancel := context.WithTimeout(ctx, operationLimit)
	defer cancel()
	var (
		record          []byte
		authenticatedAt *time.Time
		ref             int64
	)
	err := s.pool.QueryRow(opCtx, `
		SELECT record, authenticated_at, ref FROM elitea_auth.form_sessions
		WHERE id_hash = $1 AND expires_at > now() AND ended_at IS NULL`, IDHash(id),
	).Scan(&record, &authenticatedAt, &ref)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return sessionstate.State{}, nil, ErrNotFound
	case err != nil:
		return sessionstate.State{}, nil, storeError(ctx, "read", err)
	}
	if len(record) == 0 || len(record) > MaxRecordBytes {
		return sessionstate.State{}, nil, fmt.Errorf("%w: encoded record size is invalid", sessionstate.ErrInvalidState)
	}

	state, err := decodeRecord(record)
	if err != nil {
		// Remove this malformed immutable record only if it has not changed
		// since the read above. Best effort: the read already failed closed.
		// A row that names a person stays until it expires, so the relay
		// still records its end (shared 0340).
		_, _ = s.pool.Exec(opCtx,
			`DELETE FROM elitea_auth.form_sessions WHERE id_hash = $1 AND record = $2 AND user_id IS NULL`,
			IDHash(id), record)
		return sessionstate.State{}, nil, err
	}
	if authenticatedAt != nil {
		at := authenticatedAt.UTC()
		state.AuthenticatedAt = &at
	}
	state.Ref = ref
	return state, record, nil
}

func decodeRecord(record []byte) (sessionstate.State, error) {
	decoder := json.NewDecoder(bytes.NewReader(record))
	decoder.DisallowUnknownFields()
	var state sessionstate.State
	if err := decoder.Decode(&state); err != nil {
		return sessionstate.State{}, fmt.Errorf("%w: malformed encoded record", sessionstate.ErrInvalidState)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return sessionstate.State{}, fmt.Errorf("%w: trailing encoded data", sessionstate.ErrInvalidState)
	}
	if err := state.Validate(); err != nil {
		return sessionstate.State{}, err
	}
	return state, nil
}

func randomSessionID() (string, error) {
	random := make([]byte, sessionIDRandomBytes)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(random), nil
}

// IDHash is the row key of session id: the lowercase hex SHA-256 of the ID
// string (elitea_auth.form_sessions.id_hash). The login-transaction store
// binds a transaction to its originating session with the same hash.
func IDHash(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:])
}

func validSessionID(id string) bool {
	decoded, err := base64.RawURLEncoding.DecodeString(id)
	return err == nil && len(decoded) == sessionIDRandomBytes &&
		base64.RawURLEncoding.EncodeToString(decoded) == id
}

// storeError keeps the caller's cancellation and deadline visible. Every
// other failure, including this store's own operation limit and a lock wait
// past lock_timeout, is ErrUnavailable: the store fails closed.
func storeError(ctx context.Context, operation string, err error) error {
	if contextErr := ctx.Err(); contextErr != nil {
		return contextErr
	}
	return fmt.Errorf("%w during %s: %v", ErrUnavailable, operation, err)
}
