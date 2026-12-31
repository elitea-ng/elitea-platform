package authsvc

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/reqscope"
)

var ErrPrincipalInactive = auth.ErrPrincipalInactive

// ErrPrincipalUnavailable marks a refusal the principal STORE caused, rather
// than one the principal caused (#537). Every caller must answer 5xx for it.
var ErrPrincipalUnavailable = auth.ErrPrincipalUnavailable

type principalQueries interface {
	GetActivePATPrincipalByID(
		context.Context,
		objectids.TokenID,
	) (sqlcgen.GetActivePATPrincipalByIDRow, error)
	GetActiveUserPrincipalByID(
		context.Context,
		objectids.UserID,
	) (sqlcgen.GetActiveUserPrincipalByIDRow, error)
}

// PrincipalValidator rechecks mutable account state after a credential or
// session has been validated. This keeps suspension authoritative even when
// the credential result came from the short-lived authentication cache.
type PrincipalValidator struct {
	queries principalQueries
}

func NewPrincipalValidator(pool *pgxpool.Pool) *PrincipalValidator {
	if pool == nil {
		return &PrincipalValidator{}
	}
	return &PrincipalValidator{queries: sqlcgen.New(pool)}
}

func (v *PrincipalValidator) ValidatePrincipal(ctx context.Context, principal auth.User) (auth.User, error) {
	if v == nil || v.queries == nil {
		return auth.User{}, ErrPrincipalInactive
	}

	// The admin assistant's turn (ADR-0064 section 4): its TokenID names the
	// execution grant, which is no row of auth_core__token. Only code of this
	// process builds such a principal (auth.ContextWithInProcessPrincipal), and
	// it read the grant live just before. What is checked here is the person:
	// an active account, as for every other principal.
	assistantTurn := principal.AssistantGrantID != "" && principal.CredentialKind == auth.CredentialKindRun
	isToken := !assistantTurn && (principal.TokenID != "" || strings.EqualFold(principal.AuthType, "token"))
	if isToken {
		// ID was historically ambiguous: depending on the producer it could be
		// either auth_core__token.id or auth_core__user.id. New trusted producers
		// must provide both typed IDs, so stale or partial cache entries fail
		// closed instead of being resolved through a colliding numeric row.
		if principal.TokenID == "" || principal.UserID == "" {
			return auth.User{}, ErrPrincipalInactive
		}
		id, ok := objectids.Param[objectids.TokenID](principal.TokenID)
		if !ok {
			return auth.User{}, ErrPrincipalInactive
		}
		claimedUserID, ok := objectids.Param[objectids.UserID](principal.UserID)
		if !ok {
			return auth.User{}, ErrPrincipalInactive
		}
		row, err := v.queries.GetActivePATPrincipalByID(ctx, id)
		if err != nil {
			return auth.User{}, principalValidationError("token", err)
		}
		if !row.TokenID.Valid() || !row.UserID.Valid() || claimedUserID != row.UserID {
			return auth.User{}, ErrPrincipalInactive
		}
		principal.TokenID = row.TokenID.String()
		principal.UserID = row.UserID.String()
		// Compatibility handlers still use User.ID as an owning-user foreign
		// key. Never allow the forwarded token row ID to reach those paths.
		principal.ID = principal.UserID
		// EdgeAuth intentionally emits the current-baseline token reference
		// "-". Resolve mutable identity attributes from PostgreSQL instead of
		// trusting that transport field or a stale session/cache value.
		principal.Email = row.Email
		// The binding is storage-only (auth.User.TokenProjectID), so the row
		// replaces whatever the incoming principal carried. A token that
		// arrives as a forwarded projection is thereby bound exactly as the
		// same token presented as a bearer.
		principal.TokenProjectID = tokenProjectID(row.ProjectID)
		principal.TokenProjectActive = tokenProjectActive(row.ProjectID, row.BoundProjectActive)
		return principal, nil
	}

	userIDValue := principal.UserID
	if userIDValue == "" {
		userIDValue = principal.ID
	}
	userID, ok := objectids.Param[objectids.UserID](userIDValue)
	if !ok {
		return auth.User{}, ErrPrincipalInactive
	}
	row, err := v.queries.GetActiveUserPrincipalByID(ctx, userID)
	if err != nil {
		return auth.User{}, principalValidationError("user", err)
	}
	if !row.UserID.Valid() || row.UserID != userID {
		return auth.User{}, ErrPrincipalInactive
	}
	principal.UserID = row.UserID.String()
	principal.ID = principal.UserID
	principal.Email = row.Email
	// This request has now read the user as active: the permission resolver
	// of the same request does not read the row again (internal/reqscope).
	reqscope.MarkUserActive(ctx, principal.UserID)
	return principal, nil
}

// principalValidationError separates the two answers PostgreSQL gives.
//
// pgx.ErrNoRows is the store answering: no active row of this kind, so the
// principal may not act. Every other error is the store NOT answering — a pool
// timeout, a cancelled context, a dropped connection — and the principal was
// never read. The second case carries ErrPrincipalUnavailable so the caller
// answers 5xx and not 401 (#537).
//
// The cause is kept in the chain for the log line. It must not reach the
// client: the message names the store, and the store's message can name a
// host, a database, or a query.
func principalValidationError(kind string, err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrPrincipalInactive
	}
	return fmt.Errorf("authsvc: validate active %s: %w: %w", kind, ErrPrincipalUnavailable, err)
}
