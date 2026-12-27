package auth

// The person a fresh sign-in names (ADR-0064 §4, issue 3835).
//
// An ordinary sign-in provisions: it can create an account, link a subject to
// an address, and write the last-login time. A fresh sign-in does none of
// that. It only asks whose identity the provider verified, and the answer has
// to be an account that already exists, is not suspended, is not the reserved
// break-glass account, and is linked to THIS provider and issuer. The person
// who started the flow was signed in already, so they have such a link; any
// other answer is not the same person.

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/identityrepo"
)

// errNoLinkedAccount is a verified subject that names no usable account.
var errNoLinkedAccount = errors.New("the identity names no account that can sign in again")

// lookupLinkedUser reads the account a provider subject is linked to, bound to
// the provider and issuer of binding. It writes nothing.
func lookupLinkedUser(
	ctx context.Context, pool *pgxpool.Pool, binding identityrepo.ProviderBinding, providerRef string,
) (objectids.UserID, error) {
	if !binding.Valid() || pool == nil {
		return objectids.UserID{}, errNoLinkedAccount
	}
	var (
		userID  objectids.UserID
		blocked bool
		bound   bool
	)
	err := pool.QueryRow(ctx,
		`SELECT owner.id, (owner.suspended OR lower(owner.email) = '`+adminaccess.ReservedBreakGlassEmail+`'),
		        EXISTS (SELECT 1 FROM elitea_auth.identity_bindings AS binding
		                WHERE binding.provider_ref = provider.provider_ref
		                  AND binding.user_id = provider.user_id
		                  AND binding.provider_key = $2 AND binding.issuer = $3)
		 FROM auth_core__user_provider AS provider
		 JOIN auth_core__user AS owner ON owner.id = provider.user_id
		 WHERE provider.provider_ref = $1`,
		providerRef, binding.Key, binding.Issuer).Scan(&userID, &blocked, &bound)
	if errors.Is(err, pgx.ErrNoRows) {
		return objectids.UserID{}, errNoLinkedAccount
	}
	if err != nil {
		return objectids.UserID{}, fmt.Errorf("read the linked account of a fresh sign-in: %w", err)
	}
	if blocked || !bound {
		return objectids.UserID{}, errNoLinkedAccount
	}
	return userID, nil
}
