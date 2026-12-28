package auth

// Short-lived, project-bound bearers for a provider service to call back with
// (ADR-0022 decision 6).
//
// WHY IT LIVES HERE AND NOT IN THE CALLER. Issuing a usable bearer is three
// things that must happen together: a token row, a project binding, and the
// v2 secret whose hash the row stores. The token route's repository already
// does all three in one transaction; a second implementation elsewhere would
// be a second place to get one of them wrong.
//
// WHAT MAKES IT DIFFERENT FROM A PERSONAL ACCESS TOKEN. It is the same row
// and the same v2 bearer (elitea_pat_<id>_<secret>, issue 2961), so the
// platform's own validator accepts it with no changes. What differs is how
// it is issued: never at a user's request, always with an expiry, always
// bound to one project, marked with purpose `callback` (shared 0375) so it
// is not listed to its owner, and named after the invocation it was minted
// for so an operator reading the table can tell what asked for it.
//
// NOTHING SIGNS A STORED ROW AGAIN. Before issue 2961 the bearer was an
// HS512 JWT over the row's uuid, so a read of the token table and the
// signing key gave a working bearer for every live callback row. The v2
// bearer exists only in this process and in the invoke payload; the row
// holds its hash.
//
// WHAT THIS REPLACES. The legacy flow shipped workers a no-expiry system-user
// PAT. Anything that read one worker's environment held a credential to the
// whole platform, forever. This one expires in minutes and can only bill and
// reach the one project whose wiki is being generated.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/authsvc"
)

// ErrCallbackTokenRefused reports a mint the platform would not perform: an
// owner who is not a member of the project, no token store, an invalid
// lifetime.
var ErrCallbackTokenRefused = errors.New("callback token refused")

// MinimumCallbackTokenLifetime is the floor on a mint. The v2 expiry is
// exact, but the row's expiry stays rounded up to the minute (as the legacy
// signed form required), so the floor stays one minute and a provider sees
// the same lifetimes as before.
const MinimumCallbackTokenLifetime = time.Minute

// CallbackTokenMinter issues them.
type CallbackTokenMinter struct {
	tokens tokenRepository
}

// NewCallbackTokenMinter builds a minter over the platform's own token store.
func NewCallbackTokenMinter(pool *pgxpool.Pool) (*CallbackTokenMinter, error) {
	if pool == nil {
		return nil, fmt.Errorf("%w: a database pool is required", ErrCallbackTokenRefused)
	}
	return &CallbackTokenMinter{tokens: newPostgresTokenRepository(pool)}, nil
}

// CallbackToken is one minted bearer.
type CallbackToken struct {
	// Bearer is the v2 token. It is never persisted — the row holds only the
	// hash of its secret — so it exists in this process and in the invoke
	// payload, and nowhere else.
	Bearer string
	// Expires is when it stops validating, at minute precision.
	Expires time.Time
	// UUID identifies the token row, for revocation and for logging which
	// token an invocation was given without logging the bearer.
	UUID string
}

// Mint issues a bearer for ownerID, bound to projectID, valid for lifetime.
//
// The project binding is not advisory: the create path verifies the owner's
// membership INSIDE the creating transaction, so an owner who cannot reach the
// project gets no token row at all rather than a key bound to a project they
// were removed from between the check and the insert.
func (m *CallbackTokenMinter) Mint(
	ctx context.Context,
	ownerID objectids.UserID,
	projectID objectids.ProjectID,
	name string,
	lifetime time.Duration,
) (CallbackToken, error) {
	if m == nil {
		return CallbackToken{}, ErrCallbackTokenRefused
	}
	if !ownerID.Valid() || !projectID.Valid() {
		return CallbackToken{}, fmt.Errorf(
			"%w: owner %s project %s", ErrCallbackTokenRefused, ownerID, projectID)
	}
	if lifetime < MinimumCallbackTokenLifetime {
		return CallbackToken{}, fmt.Errorf(
			"%w: lifetime %s is shorter than the %s floor",
			ErrCallbackTokenRefused, lifetime, MinimumCallbackTokenLifetime)
	}

	// Rounded UP to the minute. Truncating would store an expiry earlier than
	// the lifetime asked for, and the difference is invisible until a
	// generation runs past it.
	expires := time.Now().UTC().Add(lifetime).Truncate(time.Minute).Add(time.Minute)

	tokenName := name
	record, err := m.tokens.Create(ctx, tokenCreateInput{
		OwnerID:   ownerID,
		Name:      &tokenName,
		Expires:   &expires,
		ProjectID: &projectID,
		V2:        true,
		Purpose:   authsvc.PurposeCallback,
	})
	if err != nil {
		if errors.Is(err, errTokenProjectForbidden) || errors.Is(err, errTokenForbidden) {
			return CallbackToken{}, fmt.Errorf(
				"%w: user %s may not act in project %s", ErrCallbackTokenRefused, ownerID, projectID)
		}
		return CallbackToken{}, fmt.Errorf("mint callback token: %w", err)
	}
	if record.UUID == nil || !record.Hashed || record.Bearer == "" {
		// Without a UUID the row cannot be revoked, and without the v2
		// bearer there is nothing to hand out. Better to fail here than to
		// hand out a string that authenticates as nobody.
		return CallbackToken{}, fmt.Errorf(
			"%w: the token row carries no uuid or no v2 bearer", ErrCallbackTokenRefused)
	}
	return CallbackToken{Bearer: record.Bearer, Expires: expires, UUID: *record.UUID}, nil
}

// Revoke removes a minted token row.
//
// Called when the invocation the token was minted for never started — the
// provider refused it, the hop failed. Leaving the row would be a live
// credential nobody is using, which is the state this whole design exists to
// avoid. It is best-effort by nature: the token expires on its own, so a
// failure here is a short-lived leftover and not an open-ended one.
func (m *CallbackTokenMinter) Revoke(ctx context.Context, ownerID objectids.UserID, tokenUUID string) error {
	tokenID, parsed := objectids.Param[objectids.TokenID](tokenUUID)
	if m == nil || !parsed || !ownerID.Valid() {
		return ErrCallbackTokenRefused
	}
	return m.tokens.DeleteOwned(ctx, ownerID, tokenID)
}
