package account

import (
	"context"
	"fmt"
	"net/http"
	"sync"

	"github.com/maximhq/bifrost/core/schemas"
)

// ref names the row for the credential resolver.
func (c credential) ref() CredentialRef {
	return CredentialRef{OwnerProjectID: c.ownerProjectID, ConfigurationID: c.configID, Version: c.version}
}

// needsSecret reports whether the row stores a secret-bearing field. A row
// without one (an Ollama endpoint with no key, a keyless platform row) has
// nothing to resolve and is not sent to elitea-main.
func (c credential) needsSecret() bool {
	return c.apiKeyRef != "" || c.awsSecretAccessKeyRef != "" || c.vertexCredentialsRef != ""
}

// resolveSecrets makes ONE batched call for the admitted rows that store a
// secret. A row without one resolves to empty material at no cost. The
// error fails the whole call: elitea-main unreachable, or the grant refused.
func (a *EliteaAccount) resolveSecrets(
	ctx context.Context, projectID string, provider schemas.ModelProvider, rows []credential,
) (map[CredentialRef]Resolution, error) {
	out := make(map[CredentialRef]Resolution, len(rows))
	var refs []CredentialRef
	for _, c := range rows {
		if c.needsSecret() {
			refs = append(refs, c.ref())
			continue
		}
		out[c.ref()] = Resolution{Material: map[string]string{}}
	}
	if len(refs) == 0 {
		return out, nil
	}
	// Only a fetch reads the rows again, a cached secret does not.
	resolved, err := a.resolver.ResolveCredentials(context.WithValue(ctx, rowReaderKey{}, rowReader(
		func(ctx context.Context) (map[CredentialRef]bool, error) {
			current, err := a.loadCredentials(ctx, projectID, provider)
			if err != nil {
				return nil, fmt.Errorf("account: read the credential rows again: %w", err)
			}
			versions := make(map[CredentialRef]bool, len(current))
			for _, c := range current {
				versions[c.ref()] = true
			}
			return versions, nil
		})), refs)
	if err != nil {
		// The error names a reason (gatewaycodes) and no secret, grant or
		// row value.
		return nil, fmt.Errorf("account: resolve provider credentials: %w", err)
	}
	for _, ref := range refs {
		res, ok := resolved[ref]
		if !ok {
			return nil, fmt.Errorf("account: resolve provider credentials: %w: no answer for a row",
				ErrCredentialResolverUnavailable)
		}
		out[ref] = res
	}
	return out, nil
}

// applyMaterial replaces the stored secret fields of c with the plaintext
// elitea-main answered and returns the api_key plaintext. A field elitea-main
// did not answer is empty: the gateway never sends the stored reference text
// to a provider.
func applyMaterial(c *credential, material map[string]string) string {
	c.awsSecretAccessKeyRef = material[materialAWSSecretAccessKey]
	c.vertexCredentialsRef = material[materialVertexCredentials]
	return material[materialAPIKey]
}

// servedKeysKey is the BifrostContext key of the call's servedKeys.
type servedKeysKey struct{}

// servedKeys maps the Key IDs one call received to the rows whose secret
// came from the resolver, so a provider 401 or 403 on a key drops that row's
// cached secret (DropRejectedCredentials).
type servedKeys struct {
	resolver CredentialResolver
	project  string
	mu       sync.Mutex
	refs     map[string]CredentialRef
}

// servedKeysFor returns the servedKeys of the call on ctx, creating it on
// first use. It is nil (a no-op) on a context that is not a BifrostContext.
func servedKeysFor(ctx context.Context, resolver CredentialResolver) *servedKeys {
	bctx, ok := ctx.(*schemas.BifrostContext)
	if !ok || bctx == nil {
		return nil
	}
	if s, ok := bctx.Value(servedKeysKey{}).(*servedKeys); ok && s != nil {
		return s
	}
	s := &servedKeys{resolver: resolver, project: projectIDFromContext(ctx), refs: map[string]CredentialRef{}}
	bctx.SetValue(servedKeysKey{}, s)
	return s
}

func (s *servedKeys) add(keyID string, ref CredentialRef, fromResolver bool) {
	if s == nil || !fromResolver {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refs[keyID] = ref
}

// DropRejectedCredentials drops the cached secret of every key of the call
// on ctx that a provider answered with 401 or 403 (bifrost's attempt trail).
// A rotated or revoked secret then takes effect on the next request, not at
// the end of the cache TTL. It is safe on any context.
func DropRejectedCredentials(ctx context.Context) {
	if ctx == nil {
		return
	}
	s, ok := ctx.Value(servedKeysKey{}).(*servedKeys)
	if !ok || s == nil {
		return
	}
	trail, _ := ctx.Value(schemas.BifrostContextKeyAttemptTrail).([]schemas.KeyAttemptRecord)
	s.mu.Lock()
	var drop []CredentialRef
	for _, record := range trail {
		if record.StatusCode == nil {
			continue
		}
		if code := *record.StatusCode; code != http.StatusUnauthorized && code != http.StatusForbidden {
			continue
		}
		if ref, ok := s.refs[record.KeyID]; ok {
			drop = append(drop, ref)
		}
	}
	s.mu.Unlock()
	for _, ref := range drop {
		s.resolver.Invalidate(ctx, ref)
	}
}
