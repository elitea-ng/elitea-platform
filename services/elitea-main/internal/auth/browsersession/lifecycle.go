package browsersession

// The session records of ADR-0042 decision 5 (#1496): the sweep that stamps
// a session's expiry when no request meets it, and the relay that turns
// every lifecycle change into an audit event.
//
// WHY A RELAY AND NOT A WRITE AT EACH CALL SITE. A session ends in five
// places: a request meets an expired row (Manager.Validate), the sweep finds
// one, a browser signs out (Manager.Revoke), an operator signs a user out
// (Manager.RevokeUser), and a deactivation revokes every session inside the
// suspension's own transaction (nativeauth.RevokeUserSessions). The last
// one cannot write an event that must not exist if its caller rolls back.
// So every change is a ROW change (ended_at, end_reason, shared 0200) in the
// statement that makes it, and one relay writes the events: it inserts the
// centry.audit_events rows and stamps the row's mark in ONE transaction.
// An event is therefore written exactly once, after its change committed,
// and a relay that fails leaves the row for the next pass.
//
// THE EVENTS (centry.audit_events, so the audit trail and the SIEM export
// carry them; the export envelope maps event_type session to OCSF
// Authentication):
//
//	event_type  session
//	action      session.start | session.expire | session.logout | session.revoke
//	entity_type browser_session
//	entity_id   browser_sessions.ref or form_sessions.ref (never the id or
//	            the id hash: the id is the cookie value)
//	entity_name provider=<oidc|saml|sealed|form> [idp=<provider key>] [reason=<idle|absolute>]
//	user_id     the person; no email is stored (ADR-0058 E11.1b, issue
//	            2709): readers resolve the account's current email
//	timestamp   created_at for a start, ended_at for an end
//	duration_ms 0 for a start; the session's age at its end
//
// A run a browser request admitted carries the same ref
// (execution_jobs.browser_session_ref, shared 0201), so
//
//	SELECT j.execution_id FROM elitea_runtime.execution_jobs j
//	JOIN centry.audit_events e ON e.entity_type = 'browser_session'
//	 AND e.entity_id = j.browser_session_ref AND e.action = 'session.start'
//
// lists the runs each session started.
//
// WHAT AN EVENT NEVER HOLDS. The cookie value (browser_sessions.id), a
// provider's code, state or nonce, a SAML SessionIndex, a token or a query
// string: nothing replayable. The relay names the session by its ref and
// the sign-in by its plane and, where the sign-in went through a configured
// identity provider row, that row's key (idp_id, shared 0314, ADR-0058
// E10.3; a sealed sign-in and an environment-configured provider have none).
//
// THE FORM ARM (ADR-0058 E10.3b, issue 3290). The Form plane keeps its
// sessions in elitea_auth.form_sessions (shared 0153), not in
// browser_sessions, so the pass has a second arm over that table with the
// same rule. Shared 0340 gives a Form row its person (user_id), its sign-in
// time (created_at), its end (ended_at, end_reason) and the two marks. The
// Form store (internal/infra/authsession) writes the person at the sign-in,
// keeps the sign-in time and start mark across a rotation of the same
// session, and stamps a sign-out (logout) instead of deleting the row; a
// deactivation (nativeauth.RevokeUserSessions) and RevokeAllForUser stamp
// the person's Form rows revoked in the same transaction as the browser
// rows; this pass stamps an expiry (absolute, at expires_at) when it finds
// one, and writes session.start, session.logout, session.revoke and
// session.expire with
// entity_name provider=form [reason=absolute], keyed by form_sessions.ref,
// marks in the same transaction. A row without a person (the pre-login row
// of a login begin) is never recorded. The retention sweep
// (elitea-scheduler authstateretention) deletes a Form row only once it
// owes no event. A Form sign-in has no identity provider row, so it never
// carries idp. The store also accepts the provider `form` in
// browser_sessions, and the first arm would record such a row, but no Form
// code path writes one.

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// identityProviderKeyForm is the provider key form identityproviders.NormalizeKey
// produces, the form the idp_id column's check admits (shared 0314).
var identityProviderKeyForm = regexp.MustCompile(`^[a-z0-9]+(_[a-z0-9]+)*$`)

// maxIdentityProviderKey is the column check's length bound.
const maxIdentityProviderKey = 128

// IdentityProviderKey answers key when it is a provider key the session row
// may store, else "". A value outside the form (a space, an "=", upper case)
// could forge a field of the audit row's entity name, so it is never stored.
func IdentityProviderKey(key string) string {
	if len(key) > maxIdentityProviderKey || !identityProviderKeyForm.MatchString(key) {
		return ""
	}
	return key
}

// LifecycleRoutineID is the routine registry row of the sweep and relay.
const LifecycleRoutineID = "main.browser_session_audit"

// LifecycleDefaultSchedule is how often the pass runs. An audit event is
// written within about this long of its change.
const LifecycleDefaultSchedule = "1m"

// The audit vocabulary.
const (
	AuditEventType  = "session"
	AuditEntityType = "browser_session"
	AuditStart      = "session.start"
	AuditExpire     = "session.expire"
	AuditLogout     = "session.logout"
	AuditRevoke     = "session.revoke"
)

// lifecycleBatch bounds one statement of a pass. A pass loops until a
// statement moves fewer rows, up to lifecycleMaxRounds statements.
const (
	lifecycleBatch     = 500
	lifecycleMaxRounds = 40
)

// Lifecycle runs the sweep and the relay.
type Lifecycle struct {
	pool   *pgxpool.Pool
	bounds BoundsSource
	now    func() time.Time
}

// NewLifecycle builds the pass. bounds may be nil (no administrator bounds).
func NewLifecycle(pool *pgxpool.Pool, bounds BoundsSource) (*Lifecycle, error) {
	if pool == nil {
		return nil, errors.New("browsersession: the lifecycle pass needs a database pool")
	}
	return &Lifecycle{pool: pool, bounds: bounds, now: time.Now}, nil
}

// LifecycleResult is what one pass did, over both arms.
type LifecycleResult struct {
	Expired int64
	Events  int64
}

// Pass stamps the expired sessions and writes the pending events.
func (l *Lifecycle) Pass(ctx context.Context) (LifecycleResult, error) {
	var result LifecycleResult
	// The steps run independently: a step that fails (a database error on
	// one table) does not stop the other plane's stamps and events. Their
	// errors are joined. Within a step a failed batch stops that step, and
	// its rows stay for the next pass: every column an event takes is
	// constrained in its table (a positive person, a bigint ref, fixed
	// strings), so a batch fails on the database, not on one row's data.
	var failures []error
	// The administrator bounds apply to the browser sessions' deadlines
	// only: without them that sweep waits for the next pass, and the rest
	// runs.
	if bounds, err := l.sessionBounds(ctx); err != nil {
		failures = append(failures, err)
	} else {
		expired, err := l.repeat(func() (int64, error) { return l.markExpired(ctx, bounds) })
		result.Expired += expired
		failures = append(failures, err)
	}
	expired, err := l.repeat(func() (int64, error) { return l.markFormExpired(ctx) })
	result.Expired += expired
	failures = append(failures, err)
	for _, arm := range []string{relaySQL, relayFormSQL} {
		for round := 0; round < lifecycleMaxRounds; round++ {
			rows, events, err := l.relay(ctx, arm)
			if err != nil {
				failures = append(failures, err)
				break
			}
			result.Events += events
			// The stop rule counts rows taken, not events: a row can owe two.
			if rows < lifecycleBatch {
				break
			}
		}
	}
	return result, errors.Join(failures...)
}

// sessionBounds reads the administrator bounds (none without a source).
func (l *Lifecycle) sessionBounds(ctx context.Context) (Bounds, error) {
	if l.bounds == nil {
		return Bounds{}, nil
	}
	bounds, err := l.bounds.SessionBounds(ctx)
	if err != nil {
		return Bounds{}, fmt.Errorf("browsersession: read the session policy: %w", err)
	}
	return bounds, nil
}

// repeat runs a batched stamp until a batch moves fewer rows than the batch
// size, up to lifecycleMaxRounds batches, and answers the rows moved.
func (l *Lifecycle) repeat(batch func() (int64, error)) (int64, error) {
	var total int64
	for round := 0; round < lifecycleMaxRounds; round++ {
		n, err := batch()
		if err != nil {
			return total, err
		}
		total += n
		if n < lifecycleBatch {
			break
		}
	}
	return total, nil
}

// markExpiredSQL stamps live rows past a deadline under the bounds, with the
// same rule as Session.Deadline: the effective idle timeout is the row's,
// clamped to the maximum ($2; 0 is none, and a row's 0 becomes the
// maximum); the effective absolute deadline is the earlier of expires_at and
// created_at + the maximum lifetime ($3). The row ends at the earlier
// deadline, and the reason names it.
const markExpiredSQL = `
WITH live AS (
    SELECT id,
           LEAST(expires_at,
                 CASE WHEN $3::bigint > 0
                      THEN created_at + $3::bigint * interval '1 second' END) AS absolute_at,
           CASE
               WHEN $2::bigint > 0 AND (idle_timeout_seconds = 0 OR idle_timeout_seconds > $2::bigint)
                   THEN last_seen_at + $2::bigint * interval '1 second'
               WHEN idle_timeout_seconds > 0
                   THEN last_seen_at + idle_timeout_seconds * interval '1 second'
           END AS idle_at
    FROM elitea_auth.browser_sessions
    WHERE ended_at IS NULL AND revoked_at IS NULL
), due AS (
    SELECT id,
           CASE WHEN idle_at IS NOT NULL AND idle_at < absolute_at THEN idle_at ELSE absolute_at END AS end_at,
           CASE WHEN idle_at IS NOT NULL AND idle_at < absolute_at THEN 'idle' ELSE 'absolute' END AS reason
    FROM live
), picked AS (
    SELECT s.id, due.end_at, due.reason
    FROM due
    JOIN elitea_auth.browser_sessions AS s ON s.id = due.id
    WHERE due.end_at <= $1::timestamptz
    LIMIT $4
    FOR UPDATE OF s SKIP LOCKED
)
UPDATE elitea_auth.browser_sessions AS s
SET ended_at = picked.end_at, end_reason = picked.reason
FROM picked
WHERE s.id = picked.id AND s.ended_at IS NULL AND s.revoked_at IS NULL`

func (l *Lifecycle) markExpired(ctx context.Context, bounds Bounds) (int64, error) {
	tag, err := l.pool.Exec(ctx, markExpiredSQL, l.now().UTC(),
		int64(bounds.MaxIdleTimeout/time.Second), int64(bounds.MaxAbsoluteLifetime/time.Second),
		lifecycleBatch)
	if err != nil {
		return 0, fmt.Errorf("browsersession: stamp expired sessions: %w", err)
	}
	return tag.RowsAffected(), nil
}

// markFormExpiredSQL stamps authenticated Form rows past expires_at (shared
// 0340). A Form session has one deadline, expires_at, set at the sign-in;
// the row ends at it, with the reason absolute. A row a sign-out already
// ended keeps that end.
const markFormExpiredSQL = `
WITH picked AS (
    SELECT id_hash
    FROM elitea_auth.form_sessions
    WHERE user_id IS NOT NULL AND ended_at IS NULL AND expires_at <= $1::timestamptz
    ORDER BY expires_at
    LIMIT $2
    FOR UPDATE SKIP LOCKED
)
UPDATE elitea_auth.form_sessions AS s
SET ended_at = s.expires_at, end_reason = 'absolute'
FROM picked
WHERE s.id_hash = picked.id_hash AND s.ended_at IS NULL`

func (l *Lifecycle) markFormExpired(ctx context.Context) (int64, error) {
	tag, err := l.pool.Exec(ctx, markFormExpiredSQL, l.now().UTC(), lifecycleBatch)
	if err != nil {
		return 0, fmt.Errorf("browsersession: stamp expired Form sessions: %w", err)
	}
	return tag.RowsAffected(), nil
}

// relaySQL writes one batch of events and stamps their marks, in one
// statement (one transaction). A row can owe two events (a start and an
// end); both are written in time order. SKIP LOCKED lets two replicas run a
// pass without writing an event twice.
const relaySQL = `
WITH picked AS (
    SELECT id, ref, user_id, provider, idp_id, created_at, ended_at, end_reason,
           start_audited_at IS NULL AS owes_start,
           ended_at IS NOT NULL AND end_audited_at IS NULL AS owes_end
    FROM elitea_auth.browser_sessions
    WHERE start_audited_at IS NULL
       OR (ended_at IS NOT NULL AND end_audited_at IS NULL)
    ORDER BY COALESCE(ended_at, created_at)
    LIMIT $1
    FOR UPDATE SKIP LOCKED
), events AS (
    SELECT created_at AS at, ref, user_id, 'session.start' AS action,
           'provider=' || provider || COALESCE(' idp=' || idp_id, '') AS name,
           0::double precision AS duration_ms
    FROM picked WHERE owes_start
    UNION ALL
    SELECT ended_at, ref, user_id,
           CASE end_reason
               WHEN 'logout' THEN 'session.logout'
               WHEN 'revoked' THEN 'session.revoke'
               ELSE 'session.expire'
           END,
           'provider=' || provider || COALESCE(' idp=' || idp_id, '')
               || CASE WHEN end_reason IN ('idle', 'absolute') THEN ' reason=' || end_reason ELSE '' END,
           GREATEST(EXTRACT(EPOCH FROM (ended_at - created_at)) * 1000, 0)::double precision
    FROM picked WHERE owes_end
), written AS (
    INSERT INTO centry.audit_events
        (timestamp, user_guid, project_id, event_type, action,
         is_error, duration_ms, entity_type, entity_id, entity_name)
    SELECT at, user_id, NULL, 'session', action,
           FALSE, duration_ms, 'browser_session', ref, name
    FROM events
    ORDER BY at
    RETURNING 1
), marked AS (
    UPDATE elitea_auth.browser_sessions AS s
    SET start_audited_at = CASE WHEN picked.owes_start THEN clock_timestamp() ELSE s.start_audited_at END,
        end_audited_at = CASE WHEN picked.owes_end THEN clock_timestamp() ELSE s.end_audited_at END
    FROM picked
    WHERE s.id = picked.id
    RETURNING 1
)
SELECT (SELECT count(*) FROM marked), (SELECT count(*) FROM written)`

// relayFormSQL is relaySQL over elitea_auth.form_sessions (shared 0340):
// the rows that name a person, the plane `form`, no identity provider, and
// an end of logout, revoked or absolute. A row live before 0340 has no sign-in time;
// its start was marked by the migration, and its end has duration 0.
const relayFormSQL = `
WITH picked AS (
    SELECT id_hash, ref, user_id, created_at, ended_at, end_reason,
           start_audited_at IS NULL AS owes_start,
           ended_at IS NOT NULL AND end_audited_at IS NULL AS owes_end
    FROM elitea_auth.form_sessions
    WHERE user_id IS NOT NULL
      AND (start_audited_at IS NULL OR (ended_at IS NOT NULL AND end_audited_at IS NULL))
    ORDER BY COALESCE(ended_at, created_at)
    LIMIT $1
    FOR UPDATE SKIP LOCKED
), events AS (
    SELECT COALESCE(created_at, clock_timestamp()) AS at, ref, user_id, 'session.start' AS action,
           'provider=form' AS name,
           0::double precision AS duration_ms
    FROM picked WHERE owes_start
    UNION ALL
    SELECT ended_at, ref, user_id,
           CASE end_reason
               WHEN 'logout' THEN 'session.logout'
               WHEN 'revoked' THEN 'session.revoke'
               ELSE 'session.expire'
           END,
           'provider=form'
               || CASE WHEN end_reason IN ('idle', 'absolute') THEN ' reason=' || end_reason ELSE '' END,
           GREATEST(EXTRACT(EPOCH FROM (ended_at - COALESCE(created_at, ended_at))) * 1000, 0)::double precision
    FROM picked WHERE owes_end
), written AS (
    INSERT INTO centry.audit_events
        (timestamp, user_guid, project_id, event_type, action,
         is_error, duration_ms, entity_type, entity_id, entity_name)
    SELECT at, user_id, NULL, 'session', action,
           FALSE, duration_ms, 'browser_session', ref, name
    FROM events
    ORDER BY at
    RETURNING 1
), marked AS (
    UPDATE elitea_auth.form_sessions AS s
    SET start_audited_at = CASE WHEN picked.owes_start THEN clock_timestamp() ELSE s.start_audited_at END,
        end_audited_at = CASE WHEN picked.owes_end THEN clock_timestamp() ELSE s.end_audited_at END
    FROM picked
    WHERE s.id_hash = picked.id_hash
    RETURNING 1
)
SELECT (SELECT count(*) FROM marked), (SELECT count(*) FROM written)`

// relay runs one batch of an arm (relaySQL or relayFormSQL).
func (l *Lifecycle) relay(ctx context.Context, arm string) (rows, events int64, err error) {
	err = l.pool.QueryRow(ctx, arm, lifecycleBatch).Scan(&rows, &events)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, fmt.Errorf("browsersession: write session audit events: %w", err)
	}
	return rows, events, nil
}
