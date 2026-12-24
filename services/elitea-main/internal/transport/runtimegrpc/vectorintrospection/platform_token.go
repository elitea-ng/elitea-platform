package vectorintrospection

// The platform token: how elitea-main itself calls elitea-vector as a TOKEN
// caller (issue 1657).
//
// elitea-main reaches elitea-vector as an administrator, which admits only
// Delete, DropProject, Count and ListIndexes. Embedding an agent's memory
// entry (Upsert) and ranking a turn's recall (Search) need a project-bound
// token that names its source. A worker claim token is minted per claim and a
// callback token per provider invocation; neither exists for elitea-main's own
// work, so this is a third, STATELESS bearer:
//
//	elvp_<base64url(project|expiry|source[|kid])>.<base64url(HMAC-SHA256)>
//
// The MAC key is the vector_token purpose of the key registry (internal/keys,
// issue 2972), which every elitea-main replica shares, so any replica
// verifies what another minted and no row is written. The payload names a
// keys-file signing kid, so the purpose can rotate: a token verifies under
// its kid while that kid is inside its overlap window. A token of the
// three-part form verifies under the fallback kid only, and the fallback kid
// still mints that form, which a replica of the previous release verifies
// during a rolling update. A token names ONE project and ONE source, expires within
// MaxPlatformTokenLifetime, and is verified only for the sources in
// platformTokenSources. elitea-vector sees it as an engine callback token
// (TOKEN_KIND_ENGINE_CALLBACK) with no user identity, which is what it is:
// it reaches no memory scope and no toolkit.
//
// WITHOUT A KEY there is no minter and no verifier: every platform token
// introspects inactive, and the callers fall back (recall to the keyword
// ranking, the journal keeps its rows).

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strconv"
	"strings"
	"time"

	vectorv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/vector/v1"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/keys"
)

const (
	// PlatformTokenPrefix starts every platform token.
	PlatformTokenPrefix = "elvp_"
	// MaxPlatformTokenLifetime bounds a token's expiry.
	MaxPlatformTokenLifetime = time.Hour
	// minPlatformSecretBytes is the shortest secret a key is derived from.
	minPlatformSecretBytes = 16
	// platformPrincipal is the principal elitea-vector sees: a service, never a
	// `user:<id>`, so no personal memory is reachable with it.
	platformPrincipal = "service:elitea-main"
)

// platformTokenSources are the sources a platform token may name.
var platformTokenSources = map[string]vectorv1.Source{
	"agent_memory": vectorv1.Source_SOURCE_AGENT_MEMORY,
}

// ErrNoPlatformSecret reports a platform token minter built without a usable
// secret.
var ErrNoPlatformSecret = errors.New("vector platform tokens need a vector_token key (ELITEA_KEYS_FILE or APPLICATION_SECRET_KEY of at least 16 bytes)")

// platformTokenLabel is the consumer label, the one the key was always
// derived under.
const platformTokenLabel = "elitea-vector-platform-token-v1"

// PlatformTokens mints and verifies platform tokens.
type PlatformTokens struct {
	keys *keys.Purpose
	now  func() time.Time
}

// NewPlatformTokens keys the tokens with secret as the fallback root, the
// shape before the key registry (tests and a composition without one).
func NewPlatformTokens(secret string) (*PlatformTokens, error) {
	if len(secret) < minPlatformSecretBytes {
		return nil, ErrNoPlatformSecret
	}
	registry, err := keys.New(keys.Options{ApplicationSecret: secret})
	if err != nil {
		return nil, err
	}
	return NewPlatformTokensFromKeys(registry.Purpose(keys.VectorToken))
}

// NewPlatformTokensFromKeys keys the tokens with the registry's vector_token
// purpose.
func NewPlatformTokensFromKeys(purpose *keys.Purpose) (*PlatformTokens, error) {
	if !purpose.Configured() {
		return nil, ErrNoPlatformSecret
	}
	return &PlatformTokens{keys: purpose, now: time.Now}, nil
}

// Mint returns a token for project and the source keyword (for example
// "agent_memory"), valid for lifetime (at most MaxPlatformTokenLifetime), and
// its expiry.
func (p *PlatformTokens) Mint(projectID objectids.ProjectID, source string, lifetime time.Duration) (string, time.Time, error) {
	if p == nil {
		return "", time.Time{}, ErrNoPlatformSecret
	}
	if _, known := platformTokenSources[source]; !known || projectID <= 0 {
		return "", time.Time{}, errors.New("vector platform token: a project and a platform source are required")
	}
	if lifetime <= 0 || lifetime > MaxPlatformTokenLifetime {
		lifetime = MaxPlatformTokenLifetime
	}
	expires := p.now().Add(lifetime).UTC().Truncate(time.Second)
	payload := strconv.FormatInt(projectID.Int64(), 10) + "|" + strconv.FormatInt(expires.Unix(), 10) + "|" + source
	// Under the fallback kid the payload keeps the three-part form, which a
	// replica of the previous release verifies during a rolling update.
	if kid := p.keys.ActiveKeyID(); kid != keys.FallbackKeyID {
		payload += "|" + kid
	}
	encoded := base64.RawURLEncoding.EncodeToString([]byte(payload))
	return PlatformTokenPrefix + encoded + "." + sign(p.keys.Key(platformTokenLabel), encoded), expires, nil
}

func sign(key []byte, encoded string) string {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(encoded))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// verify answers the introspection of token: inactive for anything that is
// not a live, correctly signed platform token.
func (p *PlatformTokens) verify(token string) *vectorv1.IntrospectTokenResponse {
	inactive := &vectorv1.IntrospectTokenResponse{}
	if p == nil || !strings.HasPrefix(token, PlatformTokenPrefix) {
		return inactive
	}
	body := token[len(PlatformTokenPrefix):]
	encoded, signature, found := strings.Cut(body, ".")
	if !found || encoded == "" {
		return inactive
	}
	// The kid is read before the MAC is checked, because it selects the
	// key; nothing else in the payload is believed until the MAC holds.
	raw, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return inactive
	}
	parts := strings.Split(string(raw), "|")
	kid := keys.FallbackKeyID
	switch len(parts) {
	case 3:
	case 4:
		kid = parts[3]
	default:
		return inactive
	}
	key, known := p.keys.VerificationKey(kid, platformTokenLabel)
	if !known || !hmac.Equal([]byte(signature), []byte(sign(key, encoded))) {
		return inactive
	}
	projectID, projectErr := strconv.ParseInt(parts[0], 10, 64)
	expires, expiresErr := strconv.ParseInt(parts[1], 10, 64)
	source, known := platformTokenSources[parts[2]]
	now := p.now()
	if projectErr != nil || expiresErr != nil || !known || projectID <= 0 ||
		expires <= now.Unix() || expires > now.Add(MaxPlatformTokenLifetime+time.Minute).Unix() {
		return inactive
	}
	return &vectorv1.IntrospectTokenResponse{
		Active:         true,
		ProjectId:      projectID,
		Principal:      platformPrincipal,
		Kind:           vectorv1.TokenKind_TOKEN_KIND_ENGINE_CALLBACK,
		ExpiresAtUnix:  expires,
		AllowedSources: []vectorv1.Source{source},
	}
}
