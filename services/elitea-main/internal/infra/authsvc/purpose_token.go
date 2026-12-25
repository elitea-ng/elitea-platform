package authsvc

// Purpose-bound tokens: what the platform gives its own callers in place of
// a stored personal access token signed again (issue 2961, shared 0375).
//
// Before, the runtime asked LocalIssuer for "the actor's token" and
// ProjectSystemIssuer for "the project system token". Both read an existing
// long-lived legacy row and signed its uuid again, so a read of
// auth_core__token and the signing key gave a working credential for every
// actor and every project. Now each request mints a NEW v2 token
// (elitea_pat_<id>_<secret>, only the hash stored, pat_v2.go):
//
//   - for one person, purpose `run`: the worker's client token of one run,
//     the bearer of an internal MCP toolkit of a run, and the token row a
//     governed run's run token names;
//   - for one project's system identity, purpose `project_system`: the
//     client token of one scheduled run.
//
// Each token expires after PurposeTokenLifetime, the runtime's agent
// deadline (runtoken.MaxLifetime), so no admitted run outlives its token.
// It is not listed to its owner, and the scheduler deletes it after it
// expires. Nothing here reads or signs an existing row.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
)

// The purposes of shared 0375 that this file mints. The callback minter
// (internal/api/v2/auth) writes PurposeCallback.
const (
	PurposeRun           = "run"
	PurposeProjectSystem = "project_system"
	PurposeCallback      = "callback"
)

// PurposeTokenLifetime bounds every token this file mints. It equals the
// runtime's agent deadline (runtoken.MaxLifetime): a run cannot outlive it.
const PurposeTokenLifetime = 24 * time.Hour

// The names the rows carry, for an operator who reads the table. They are
// never listed to the owner and never read for any decision.
const (
	runTokenName           = "Platform: run"
	projectSystemTokenName = "Platform: scheduled run"
)

type purposeTokenQueries interface {
	CreatePATForActiveUser(context.Context, sqlcgen.CreatePATForActiveUserParams) (sqlcgen.CreatePATForActiveUserRow, error)
	GetActiveProjectSystemIdentity(context.Context, objectids.ProjectID) (sqlcgen.GetActiveProjectSystemIdentityRow, error)
}

// ProjectSystemToken is a minted token of a project's system identity. Its
// default string forms are redacted, so logging the value does not expose
// the bearer token.
type ProjectSystemToken struct {
	projectID objectids.ProjectID
	userID    objectids.UserID
	token     string
}

func (t ProjectSystemToken) ProjectID() objectids.ProjectID { return t.projectID }
func (t ProjectSystemToken) UserID() objectids.UserID       { return t.userID }
func (t ProjectSystemToken) Token() string                  { return t.token }
func (t ProjectSystemToken) String() string                 { return "authsvc.ProjectSystemToken{redacted}" }
func (t ProjectSystemToken) GoString() string               { return t.String() }

// PurposeTokenMinter mints purpose-bound v2 tokens.
type PurposeTokenMinter struct {
	queries purposeTokenQueries
	now     func() time.Time
}

// NewPurposeTokenMinter mints over pool. A nil pool gives a minter that
// refuses every mint as unavailable.
func NewPurposeTokenMinter(pool *pgxpool.Pool) *PurposeTokenMinter {
	minter := &PurposeTokenMinter{now: time.Now}
	if pool != nil {
		minter.queries = sqlcgen.New(pool)
	}
	return minter
}

// MintActorToken mints a `run` token for the person userID. A suspended or
// unknown person gets no token (ErrTokenRejected).
func (m *PurposeTokenMinter) MintActorToken(ctx context.Context, userID objectids.UserID) (string, error) {
	if m == nil || m.queries == nil {
		return "", fmt.Errorf("%w: the purpose token minter is not configured", ErrTokenValidationUnavailable)
	}
	if !userID.Valid() {
		return "", fmt.Errorf("%w: the token owner is invalid", ErrTokenValidationUnavailable)
	}
	return m.mint(ctx, userID, PurposeRun, runTokenName)
}

// CheckProjectSystemIdentity answers the user id of projectID's active
// system identity, or ErrTokenRejected when the project has none (not
// provisioned, suspended, or its identity suspended or without its role).
// It mints nothing: a scheduled run's preflight uses it.
func (m *PurposeTokenMinter) CheckProjectSystemIdentity(ctx context.Context, projectID objectids.ProjectID) (objectids.UserID, error) {
	if m == nil || m.queries == nil {
		return objectids.UserID{}, fmt.Errorf("%w: the purpose token minter is not configured", ErrTokenValidationUnavailable)
	}
	if !projectID.Valid() {
		return objectids.UserID{}, fmt.Errorf("%w: project identity is invalid", ErrTokenValidationUnavailable)
	}
	row, err := m.queries.GetActiveProjectSystemIdentity(ctx, projectID)
	if err != nil {
		if contextErr := ctx.Err(); contextErr != nil {
			return objectids.UserID{}, contextErr
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return objectids.UserID{}, fmt.Errorf("%w: active project system identity not found", ErrTokenRejected)
		}
		return objectids.UserID{}, fmt.Errorf("%w: project system identity lookup failed: %w", ErrTokenValidationUnavailable, err)
	}
	if row.ProjectID != projectID || !row.UserID.Valid() ||
		row.Email != fmt.Sprintf("system_user_%s@centry.user", projectID) {
		return objectids.UserID{}, fmt.Errorf("%w: the project system identity contains invalid data", ErrTokenValidationUnavailable)
	}
	return row.UserID, nil
}

// MintProjectSystemToken mints a `project_system` token for projectID's
// system identity. It never creates an identity and never falls back to an
// administrator.
func (m *PurposeTokenMinter) MintProjectSystemToken(ctx context.Context, projectID objectids.ProjectID) (ProjectSystemToken, error) {
	userID, err := m.CheckProjectSystemIdentity(ctx, projectID)
	if err != nil {
		return ProjectSystemToken{}, err
	}
	token, err := m.mint(ctx, userID, PurposeProjectSystem, projectSystemTokenName)
	if err != nil {
		return ProjectSystemToken{}, err
	}
	return ProjectSystemToken{projectID: projectID, userID: userID, token: token}, nil
}

func (m *PurposeTokenMinter) mint(ctx context.Context, userID objectids.UserID, purpose, name string) (string, error) {
	secret, err := NewPATv2Secret()
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrTokenValidationUnavailable, err)
	}
	now := time.Now
	if m.now != nil {
		now = m.now
	}
	expires := now().UTC().Add(PurposeTokenLifetime)
	tokenName, tokenPurpose := name, purpose
	row, err := m.queries.CreatePATForActiveUser(ctx, sqlcgen.CreatePATForActiveUserParams{
		ID:         objectids.PG(objectids.New[objectids.TokenID]()),
		Expires:    pgtype.Timestamp{Time: expires, Valid: true},
		Name:       &tokenName,
		SecretHash: secret.Hash(),
		Purpose:    &tokenPurpose,
		UserID:     userID,
	})
	if err != nil {
		if contextErr := ctx.Err(); contextErr != nil {
			return "", contextErr
		}
		if errors.Is(err, pgx.ErrNoRows) {
			// The owner is suspended, unknown or the reserved break-glass
			// account: the INSERT selects no owner.
			return "", fmt.Errorf("%w: the token owner is not active", ErrTokenRejected)
		}
		return "", fmt.Errorf("%w: mint a %s token: %w", ErrTokenValidationUnavailable, purpose, err)
	}
	if !row.ID.Valid() || row.LookupNo <= 0 || row.UserID == nil || *row.UserID != userID || !row.Hashed {
		return "", fmt.Errorf("%w: the minted token row is invalid", ErrTokenValidationUnavailable)
	}
	return secret.Bearer(row.LookupNo), nil
}
