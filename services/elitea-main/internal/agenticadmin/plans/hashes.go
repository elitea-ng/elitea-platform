package plans

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// GrantRef names the OAuth grant a plan was made under: the device session of
// an `mcp` client, one refresh-token family.
type GrantRef struct {
	PersonID objectids.UserID
	ClientID string
	// TokenID is the anchor of the session (auth_core__token), as text.
	TokenID string
	// Assistant says the grant is the console assistant's (a run credential):
	// TokenID is then the id of the grant row, and there is no client.
	Assistant bool
}

// GrantReader answers the hash of a grant as it is now. A grant that no longer
// exists (revoked, expired, its client disabled or removed, its person
// suspended) has the one hash that no live grant has, so the plan that was made
// under it no longer matches.
type GrantReader interface {
	Hash(ctx context.Context, ref GrantRef) (string, error)
}

// goneHash is the hash of a grant that is not live.
var goneHash = digest("grant", "gone")

func digest(parts ...string) string {
	sum := sha256.New()
	for _, part := range parts {
		sum.Write([]byte(strconv.Itoa(len(part))))
		sum.Write([]byte{':'})
		sum.Write([]byte(part))
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// keyedDigest is the HMAC-SHA256 of the parts under a server key, framed as
// digest frames them. The fingerprint of a plan is one: it is kept in the plan's
// redacted record for as long as the audit rows are, and its input can hold a
// value that has little entropy (an address, a name). A plain hash of that could
// be guessed offline from a copy of the table; a keyed one cannot without the
// key.
func keyedDigest(key []byte, parts ...string) string {
	mac := hmac.New(sha256.New, key)
	for _, part := range parts {
		mac.Write([]byte(strconv.Itoa(len(part))))
		mac.Write([]byte{':'})
		mac.Write([]byte(part))
	}
	return hex.EncodeToString(mac.Sum(nil))
}

// StandingHash is the hash of a person's standing administration set: their
// roles and the permissions of the set, cut to the grant's scopes by the
// resolver. A role added, removed or changed, a suspension (which resolves
// nothing) and a scope cut all change it.
func StandingHash(resolution auth.PermissionResolution) string {
	roles := slices.Clone(resolution.Roles)
	permissions := slices.Clone(resolution.Permissions)
	slices.Sort(roles)
	slices.Sort(permissions)
	return digest("standing", strings.Join(slices.Compact(roles), "\n"), strings.Join(slices.Compact(permissions), "\n"))
}

// noStandingHash is the hash of a person who holds no administration set: a
// suspended person, a deleted one, a person whose roles were all taken away.
var noStandingHash = digest("standing", "none")

// PostgresGrants reads the grant of an `mcp` credential from the device
// registry (shared 0141, 0403).
type PostgresGrants struct{ Pool *pgxpool.Pool }

// Hash is the hash of the live session of the grant: its id, client, audience
// and scopes. A session that is revoked, ended, of another person or client, or
// whose owner is suspended hashes as goneHash.
func (g PostgresGrants) Hash(ctx context.Context, ref GrantRef) (string, error) {
	if g.Pool == nil {
		return "", errors.New("plans: no database to read the grant from")
	}
	if ref.Assistant {
		return g.assistantHash(ctx, ref)
	}
	token, err := objectids.ParseTokenID(ref.TokenID)
	if err != nil || !token.Valid() {
		return goneHash, nil
	}
	var (
		id, client, resource string
		scopes               []string
	)
	err = g.Pool.QueryRow(ctx, `
		SELECT s.id::text, s.client_id, COALESCE(s.resource, ''), s.scopes
		  FROM elitea_auth.native_sessions AS s
		  JOIN public.auth_core__user AS owner ON owner.id = s.user_id AND owner.suspended = false
		  LEFT JOIN elitea_auth.native_clients AS c ON c.client_id = s.client_id
		 WHERE s.token_id = $1 AND s.user_id = $2 AND s.client_id = $3
		   AND (c.client_id IS NULL OR c.enabled)
		   AND s.revoked_at IS NULL AND (s.expires_at IS NULL OR s.expires_at > now())`,
		token, ref.PersonID, ref.ClientID).Scan(&id, &client, &resource, &scopes)
	if errors.Is(err, pgx.ErrNoRows) {
		return goneHash, nil
	}
	if err != nil {
		return "", err
	}
	slices.Sort(scopes)
	return digest("grant", id, client, resource, strings.Join(scopes, " ")), nil
}

// assistantHash is the hash of the live grant row of an assistant turn. A grant
// that ended (the panel closed, fifteen minutes passed, the session, the
// elevation, the roles or a switch ended it) hashes as goneHash, so a plan made
// under it is stale and says so (CodeStaleGrant): the strict reading of
// ADR-0064, which does not say that a plan outlives its grant.
func (g PostgresGrants) assistantHash(ctx context.Context, ref GrantRef) (string, error) {
	var id, panel string
	err := g.Pool.QueryRow(ctx, `
		SELECT a.id::text, COALESCE(a.panel_id::text, '')
		  FROM elitea_auth.admin_assistant_grants AS a
		  JOIN public.auth_core__user AS owner ON owner.id = a.person_id AND owner.suspended = false
		 WHERE a.id::text = $1 AND a.person_id = $2
		   AND a.revoked_at IS NULL AND a.expires_at > now()`, ref.TokenID, ref.PersonID).Scan(&id, &panel)
	if errors.Is(err, pgx.ErrNoRows) {
		return goneHash, nil
	}
	if err != nil {
		return "", err
	}
	return digest("assistant-grant", id, panel), nil
}
