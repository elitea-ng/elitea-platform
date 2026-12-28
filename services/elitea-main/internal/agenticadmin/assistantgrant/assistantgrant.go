// Package assistantgrant is the execution grant of one admin assistant turn
// (ADR-0064 section 4, issue 3829): the row that lets the assistant's admin
// tools read, as the person, for at most fifteen minutes.
//
// WHAT A GRANT IS. A Postgres row: the turn, the person, the browser session
// the panel was opened from, the DIGEST of the credential, an end at most
// fifteen minutes after the start, and a revocation. The credential travels as
// a separate value beside the run token and names the row; it is shown once,
// to the code that starts the turn, and only its digest is stored. The model
// never sees it.
//
// WHAT A GRANT IS NOT. It is not a claim of the run token (the run token is
// unchanged), not a standing permission (the person's standing is read live at
// each call from the grant's person, never from the row) and not renewable:
// a longer conversation takes a new turn and so a new grant.
//
// REVOCATION. The events that end a grant (a session ended, an elevation
// started, a role changed, a switch turned off) are revoked by triggers on the
// rows those events write, in the same transaction (migration 0448). Panel
// close is Revoke. A grant whose event no row records ends at its own end.
// Resolve refuses a revoked or ended grant, so a missed revocation is bounded
// by the fifteen minutes and by the live reads of the switches and the
// standing.
package assistantgrant

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// MaxLifetime is the longest a grant lives. The table also checks it.
const MaxLifetime = 15 * time.Minute

// CredentialPrefix starts every grant credential, so a log filter and the
// refusing middleware can tell one from another bearer without a lookup.
const CredentialPrefix = "eag1."

// Reason is why a grant ended, as the table spells it.
type Reason string

// The reasons a grant ends.
const (
	PanelClose     Reason = "panel_close"
	SessionEnd     Reason = "session_end"
	ElevationStart Reason = "elevation_start"
	RoleChange     Reason = "role_change"
	SwitchOff      Reason = "switch_off"
	Ended          Reason = "ended"
)

// ErrInvalid is every refusal of a credential: unknown, revoked, ended and
// malformed answer the same, so a caller learns nothing from the difference.
var ErrInvalid = errors.New("assistantgrant: the grant is not valid")

// ErrLifetime is a request for a grant that outlives MaxLifetime.
var ErrLifetime = errors.New("assistantgrant: a grant lives at most fifteen minutes")

// Grant is the row a credential names.
type Grant struct {
	ID         string
	TurnID     string
	Person     objectids.UserID
	SessionRef int64
	CreatedAt  time.Time
	ExpiresAt  time.Time
}

// Querier is what the package needs from a pool or a transaction.
type Querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Request is what a turn asks for.
type Request struct {
	TurnID     string
	Person     objectids.UserID
	SessionRef int64
	// Lifetime is how long the grant lives; zero is MaxLifetime.
	Lifetime time.Duration
	// Now is the start; zero is the time of the database.
	Now time.Time
}

// Digest is the stored form of a credential: the lowercase hex SHA-256 of its
// bytes.
func Digest(credential string) string {
	sum := sha256.Sum256([]byte(credential))
	return hex.EncodeToString(sum[:])
}

// newCredential makes a credential of 32 random bytes.
func newCredential() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("assistantgrant: read random bytes: %w", err)
	}
	return CredentialPrefix + base64.RawURLEncoding.EncodeToString(raw), nil
}

// HasPrefix reports whether a bearer or header value is shaped like a grant
// credential. It decides nothing; it lets a gate refuse the value early.
func HasPrefix(value string) bool { return strings.HasPrefix(value, CredentialPrefix) }

// Issue makes the grant and answers its credential, which is not stored.
func Issue(ctx context.Context, q Querier, r Request) (string, Grant, error) {
	if !r.Person.Valid() || r.SessionRef <= 0 {
		return "", Grant{}, errors.New("assistantgrant: a grant names a person and a browser session")
	}
	turn, err := uuid.Parse(r.TurnID)
	if err != nil || turn == uuid.Nil {
		return "", Grant{}, errors.New("assistantgrant: the turn is not an id")
	}
	lifetime := r.Lifetime
	if lifetime == 0 {
		lifetime = MaxLifetime
	}
	if lifetime <= 0 || lifetime > MaxLifetime {
		return "", Grant{}, ErrLifetime
	}
	credential, err := newCredential()
	if err != nil {
		return "", Grant{}, err
	}
	grant := Grant{ID: uuid.NewString(), TurnID: turn.String(), Person: r.Person, SessionRef: r.SessionRef}
	err = q.QueryRow(ctx, `
		INSERT INTO elitea_auth.admin_assistant_grants
		    (id, turn_id, person_id, browser_session_ref, digest, created_at, expires_at)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5, COALESCE($6::timestamptz, now()),
		        COALESCE($6::timestamptz, now()) + make_interval(secs => $7))
		RETURNING created_at, expires_at`,
		grant.ID, grant.TurnID, r.Person, r.SessionRef, Digest(credential), nullTime(r.Now), lifetime.Seconds(),
	).Scan(&grant.CreatedAt, &grant.ExpiresAt)
	if err != nil {
		return "", Grant{}, fmt.Errorf("assistantgrant: issue: %w", err)
	}
	return credential, grant, nil
}

func nullTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// Resolve answers the live grant a credential names, or ErrInvalid. A grant of a
// panel that is closed is not live, whether or not its row was revoked: the
// close ends it at once, and this is what every call asks. now is the
// instant the grant must still be live at; zero is the time of the database.
func Resolve(ctx context.Context, q Querier, credential string, now time.Time) (Grant, error) {
	if !HasPrefix(credential) || len(credential) > 128 {
		return Grant{}, ErrInvalid
	}
	digest := Digest(credential)
	var g Grant
	var stored string
	err := q.QueryRow(ctx, `
		SELECT g.id::text, g.turn_id::text, g.person_id, g.browser_session_ref, g.created_at, g.expires_at, g.digest
		  FROM elitea_auth.admin_assistant_grants AS g
		 WHERE g.digest = $1 AND g.revoked_at IS NULL AND g.expires_at > COALESCE($2::timestamptz, now())
		   AND (g.panel_id IS NULL OR EXISTS (SELECT 1 FROM elitea_auth.admin_assistant_panels AS p
		                                       WHERE p.id = g.panel_id AND p.closed_at IS NULL))`,
		digest, nullTime(now)).Scan(&g.ID, &g.TurnID, &g.Person, &g.SessionRef, &g.CreatedAt, &g.ExpiresAt, &stored)
	if errors.Is(err, pgx.ErrNoRows) {
		return Grant{}, ErrInvalid
	}
	if err != nil {
		return Grant{}, fmt.Errorf("assistantgrant: resolve: %w", err)
	}
	if subtle.ConstantTimeCompare([]byte(stored), []byte(digest)) != 1 {
		return Grant{}, ErrInvalid
	}
	return g, nil
}

// Lookup answers the grant a credential names, whether or not it is still live,
// so that the audit row of a refused call can name the grant that was refused.
// It decides nothing: a grant is accepted by Resolve only. The credential is
// compared by its digest and never returned or logged.
func Lookup(ctx context.Context, q Querier, credential string) (Grant, bool) {
	if !HasPrefix(credential) || len(credential) > 128 {
		return Grant{}, false
	}
	var g Grant
	err := q.QueryRow(ctx, `
		SELECT id::text, turn_id::text, person_id, browser_session_ref, created_at, expires_at
		  FROM elitea_auth.admin_assistant_grants WHERE digest = $1`,
		Digest(credential)).Scan(&g.ID, &g.TurnID, &g.Person, &g.SessionRef, &g.CreatedAt, &g.ExpiresAt)
	return g, err == nil
}

// Revoke ends the grant of a turn. It reports whether a live grant was ended;
// ending a grant that already ended is not an error.
func Revoke(ctx context.Context, q Querier, turnID string, reason Reason) (bool, error) {
	tag, err := q.Exec(ctx, `
		UPDATE elitea_auth.admin_assistant_grants
		   SET revoked_at = now(), revoked_reason = $2
		 WHERE turn_id = $1::uuid AND revoked_at IS NULL`, turnID, string(reason))
	if err != nil {
		return false, fmt.Errorf("assistantgrant: revoke: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// RevokePerson ends every live grant of a person.
func RevokePerson(ctx context.Context, q Querier, person objectids.UserID, reason Reason) (int64, error) {
	tag, err := q.Exec(ctx, `
		UPDATE elitea_auth.admin_assistant_grants
		   SET revoked_at = now(), revoked_reason = $2
		 WHERE person_id = $1 AND revoked_at IS NULL`, person, string(reason))
	if err != nil {
		return 0, fmt.Errorf("assistantgrant: revoke person: %w", err)
	}
	return tag.RowsAffected(), nil
}

// Housekeep removes the grants that ended more than a day ago, so the table
// holds only what a question about yesterday needs. A plan of the assistant
// lives 30 minutes and is judged by the row of its grant, so a day is far more
// than a plan needs; the row of a grant an open plan still refers to stays
// whatever its age, so that the plan can never read a missing row as a gone
// grant by the work of this pass.
func Housekeep(ctx context.Context, q Querier) (int64, error) {
	tag, err := q.Exec(ctx, `
		DELETE FROM elitea_auth.admin_assistant_grants AS g
		 WHERE (g.expires_at < now() - interval '1 day' OR g.revoked_at < now() - interval '1 day')
		   AND NOT EXISTS (SELECT 1 FROM elitea_auth.admin_plans AS p
		                    WHERE p.credential_kind = 'run' AND p.token_id = g.id::text
		                      AND p.state IN ('pending_slots', 'ready', 'applying'))`)
	if err != nil {
		return 0, fmt.Errorf("assistantgrant: housekeep: %w", err)
	}
	return tag.RowsAffected(), nil
}

// EraseUsers removes the grants of deleted people.
func EraseUsers(ctx context.Context, q Querier, users []objectids.UserID) (int64, error) {
	if len(users) == 0 {
		return 0, nil
	}
	tag, err := q.Exec(ctx, `DELETE FROM elitea_auth.admin_assistant_grants WHERE person_id = ANY($1)`, users)
	if err != nil {
		return 0, fmt.Errorf("assistantgrant: erase users: %w", err)
	}
	return tag.RowsAffected(), nil
}
