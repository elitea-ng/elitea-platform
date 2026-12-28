// Package elicitation keeps the state of an elicitation of the administration
// MCP endpoint (ADR-0064 section 5, "Elicitation state"; issue 3823).
//
// A client of protocol version 2026-07-28 answers an elicitation with a new
// request that repeats `requestState`. The endpoint keeps nothing in memory, so
// `requestState` is a random reference to a row, and the row is what the answer
// is held to. The reference says nothing: it is not a token, and a client that
// invents, keeps, or passes on one gets nothing from it.
package elicitation

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// TTL is how long a person has to answer. The state also ends with its plan.
const TTL = 10 * time.Minute

// maxOpen is how many unanswered states a plan keeps: a client that asks again
// and again replaces its oldest one.
const maxOpen = 5

// ErrInvalid is every answer that does not match an open state: an unknown or
// changed reference, one that expired or was answered already, and one of another
// plan, person, client, grant or access token. The caller learns nothing about
// which it was.
var ErrInvalid = errors.New("elicitation: no open state matches")

// Mode is how the person is asked.
type Mode string

// The modes.
const (
	// ModeForm asks in a form that the client shows, and answers for its person.
	ModeForm Mode = "form"
	// ModeURL sends the person to a page of Main. An `accept` says only that the
	// person agreed to open it.
	ModeURL Mode = "url"
)

// Decision is what the client answered.
type Decision string

// The decisions.
const (
	Accept  Decision = "accept"
	Decline Decision = "decline"
	Cancel  Decision = "cancel"
)

// Known reports whether d is a decision of the protocol.
func (d Decision) Known() bool { return d == Accept || d == Decline || d == Cancel }

// Binding is everything a state belongs to. An answer matches only when every
// field does.
type Binding struct {
	PlanID string
	// ApprovalID is the approval of a critical plan ("" for none).
	ApprovalID string
	PersonID   objectids.UserID
	ClientID   string
	// TokenID is the grant: the device session of the client.
	TokenID string
	// AccessToken is AccessTokenRef of the access token of the call.
	AccessToken string
}

// AccessTokenRef is the digest that stands for an access token. It is not the
// digest the token is looked up by, so a row here helps nobody find a session.
func AccessTokenRef(token string) string {
	sum := sha256.Sum256([]byte("elitea.admin_mcp.elicitation.v1\x00" + token))
	return hex.EncodeToString(sum[:])
}

// State is an answered state.
type State struct {
	Mode Mode
	// PlanDigest is the content of the plan the person was asked about.
	PlanDigest string
}

// Store keeps the states in Postgres.
type Store struct{ Pool *pgxpool.Pool }

func hashOf(reference string) string {
	sum := sha256.Sum256([]byte(reference))
	return hex.EncodeToString(sum[:])
}

// Open stores a state for the open plan of the binding and answers its reference.
// A plan that is not open has no payload, and none is stored.
func (s Store) Open(ctx context.Context, b Binding, mode Mode, planDigest string) (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	reference := base64.RawURLEncoding.EncodeToString(raw[:])
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `
		DELETE FROM elitea_auth.admin_elicitation_states
		 WHERE plan_id = $1 AND (expires_at <= now() OR state_hash IN (
		       SELECT state_hash FROM elitea_auth.admin_elicitation_states
		        WHERE plan_id = $1 ORDER BY created_at DESC, state_hash OFFSET $2))`, b.PlanID, maxOpen-1); err != nil {
		return "", err
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO elitea_auth.admin_elicitation_states
		    (state_hash, plan_id, approval_id, person_id, client_id, token_id, access_token, mode, plan_digest, expires_at)
		SELECT $1, p.id, NULLIF($3, ''), p.person_id, $5, $6, $7, $8, $9,
		       LEAST(p.expires_at, now() + make_interval(secs => $10))
		  FROM elitea_auth.admin_plans AS p JOIN elitea_auth.admin_plan_payloads AS d ON d.plan_id = p.id
		 WHERE p.id = $2 AND p.person_id = $4 AND p.client_id = $5 AND p.token_id = $6`,
		hashOf(reference), b.PlanID, b.ApprovalID, b.PersonID, b.ClientID, b.TokenID, b.AccessToken, string(mode), planDigest, TTL.Seconds())
	if err != nil {
		return "", err
	}
	if tag.RowsAffected() != 1 {
		return "", ErrInvalid
	}
	return reference, tx.Commit(ctx)
}

// Answer records the decision on the state a reference names, once, and answers
// what the person was asked. Every field of the binding, the expiry and the
// single use are decided in the one statement that records the decision, so two
// answers at once cannot both count.
func (s Store) Answer(ctx context.Context, reference string, b Binding, decision Decision) (State, error) {
	if reference == "" || len(reference) > 256 || !decision.Known() {
		return State{}, ErrInvalid
	}
	var state State
	var mode string
	err := s.Pool.QueryRow(ctx, `
		UPDATE elitea_auth.admin_elicitation_states
		   SET decision = $8, decided_at = now()
		 WHERE state_hash = $1 AND plan_id = $2 AND approval_id IS NOT DISTINCT FROM NULLIF($3, '')
		   AND person_id = $4 AND client_id = $5 AND token_id = $6 AND access_token = $7
		   AND expires_at > now() AND decision IS NULL
		RETURNING mode, plan_digest`,
		hashOf(reference), b.PlanID, b.ApprovalID, b.PersonID, b.ClientID, b.TokenID, b.AccessToken, string(decision)).
		Scan(&mode, &state.PlanDigest)
	if errors.Is(err, pgx.ErrNoRows) {
		return State{}, ErrInvalid
	}
	state.Mode = Mode(mode)
	return state, err
}
