package account

import (
	"container/list"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/observability/grpctrace"
	gatewayv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/gateway/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/credentialgrant"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/gatewaycodes"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/metrics"
)

// The provider secret source (issue #2974). The gateway reads no project
// vault: elitea-main holds the vault master key, and its
// elitea.gateway.v1.ProviderCredentialService (on the platform listener,
// mutual TLS with a runtime-CA client certificate) answers the secret of the
// rows the gateway selected for one GatewayService call. The gateway forwards
// that call's credential grant (x-elitea-credential-grant) unchanged.
//
// FAILURE. There is no other source. elitea-main unreachable, an older
// elitea-main that answers Unimplemented, or a refused client identity fails
// the request with credential_resolver_unavailable (502). A refused or missing
// grant fails it with credential_not_permitted (403).
//
// CACHE. One in-process LRU per replica. An entry holds the material of one
// row (or one guardrail secret) for the grant project and the grant binding
// that fetched it (issue #3501: elitea-main admits a row for the model a
// grant binds, so a row it admitted for one model is never served to a call
// of another). It is served only to a request whose verified project and
// whose grant both name that project, until the sooner of the TTL and the
// fetching grant's expiry. A refusal is never cached. A provider 401 or 403
// with a key drops every entry of that row for the project (Invalidate), and
// a change event from elitea-main drops it for every project
// (credential_change.go).

// Field names of the material map (elitea-main's credentialgrpc).
const (
	materialAPIKey             = "api_key"
	materialAWSSecretAccessKey = "aws_secret_access_key"
	materialVertexCredentials  = "vertex_credentials"
)

// The resolution refusal reasons. Each maps to a typed error body
// (gatewaycodes) through the reason text the error carries.
const (
	// CredentialResolverUnavailableReason: elitea-main did not answer the
	// call (502 credential_resolver_unavailable).
	CredentialResolverUnavailableReason = gatewaycodes.ReasonCredentialResolverUnavailable
	// CredentialNotPermittedReason: elitea-main refused the grant, or the
	// grant's project may not use the row (403 credential_not_permitted).
	CredentialNotPermittedReason = gatewaycodes.ReasonCredentialNotPermitted
	// CredentialSecretUnresolvedReason: the row names a secret that does not
	// resolve (absent from the owner's vault, a refused literal, a row that
	// changed under the call) (400 credential_secret_unresolved).
	CredentialSecretUnresolvedReason = gatewaycodes.ReasonCredentialSecretUnresolved
)

var (
	// ErrCredentialResolverUnavailable is a call to elitea-main that failed.
	ErrCredentialResolverUnavailable = errors.New(CredentialResolverUnavailableReason)
	// ErrCredentialNotPermitted is a refused grant or a refused row.
	ErrCredentialNotPermitted = errors.New(CredentialNotPermittedReason)
	// ErrCredentialSecretUnresolved is a row whose secret did not resolve.
	ErrCredentialSecretUnresolved = errors.New(CredentialSecretUnresolvedReason)
)

// CredentialRef names one ai_credentials row: the project whose schema holds
// it and its configuration id.
type CredentialRef struct {
	OwnerProjectID  string
	ConfigurationID string
	// Version is a digest of the row as the gateway read it for this call
	// (rowVersion). A cached secret belongs to one version: a changed row asks
	// elitea-main again. It is never sent.
	Version string
}

// row is the reference without its version.
func (r CredentialRef) row() CredentialRef {
	r.Version = ""
	return r
}

// rowReaderKey is the context key of the call's row reader.
type rowReaderKey struct{}

// rowReader reads the rows of the call again and returns their references.
type rowReader func(context.Context) (map[CredentialRef]bool, error)

// unchangedRows reads the rows of the call on ctx again. nil means that the
// call has no reader (the references carry no version).
func unchangedRows(ctx context.Context) (map[CredentialRef]bool, error) {
	read, ok := ctx.Value(rowReaderKey{}).(rowReader)
	if !ok {
		return nil, nil
	}
	return read(ctx)
}

// rowVersion digests the stored type and data of a row.
func rowVersion(configType string, data []byte) string {
	sum := sha256.Sum256(append([]byte(configType+"\x00"), data...))
	return hex.EncodeToString(sum[:])
}

// Resolution is the answer for one row: its material, or why it has none
// (one of the Err* above). Material is never logged.
type Resolution struct {
	Material map[string]string
	Refusal  error
}

// GuardrailSecretRequest names one secret field of one guardrail detector.
type GuardrailSecretRequest struct {
	GuardrailID string
	Detector    string
	Field       string
}

// CredentialResolver is the provider secret source of the account and of the
// guardrail adapters. RemoteResolver is the production implementation.
type CredentialResolver interface {
	// ResolveCredentials resolves refs for the call on ctx. It returns one
	// Resolution per ref, or an error that fails the whole call
	// (ErrCredentialResolverUnavailable, ErrCredentialNotPermitted, or the
	// caller's context error).
	ResolveCredentials(ctx context.Context, refs []CredentialRef) (map[CredentialRef]Resolution, error)
	// ResolveGuardrailSecret resolves one guardrail secret for the call on
	// ctx.
	ResolveGuardrailSecret(ctx context.Context, req GuardrailSecretRequest) (string, error)
	// Invalidate drops the cached material of ref for the call's project.
	Invalidate(ctx context.Context, ref CredentialRef)
}

// The cache bounds.
const (
	// DefaultCredentialCacheTTL is GATEWAY_CREDENTIAL_CACHE_TTL's default.
	DefaultCredentialCacheTTL = 30 * time.Second
	// MaxCredentialCacheTTL caps GATEWAY_CREDENTIAL_CACHE_TTL.
	MaxCredentialCacheTTL = 300 * time.Second
	// credentialCacheEntries bounds the LRU.
	credentialCacheEntries = 4096
	// maxBatch is elitea-main's batch limit (credentialgrpc.MaxCredentials).
	maxBatch = 64
	// resolveTimeout bounds one call to elitea-main.
	resolveTimeout = 5 * time.Second
)

// RemoteResolverConfig configures a RemoteResolver.
type RemoteResolverConfig struct {
	// Client is the ProviderCredentialService client. Nil makes every
	// resolution fail with ErrCredentialResolverUnavailable (no client
	// material configured).
	Client gatewayv1.ProviderCredentialServiceClient
	// CacheTTL is the cache lifetime of an entry; 0 disables the cache.
	// Values above MaxCredentialCacheTTL are capped.
	CacheTTL time.Duration
	// Now is the clock (tests); nil is time.Now.
	Now func() time.Time
	// Logger never receives material, a grant or a field value.
	Logger *slog.Logger
	// PublicProjectID is the platform's public project (ELITEA_AI_PROJECT_ID).
	// A guardrail secret resolves from its vault, so a change event for its
	// vault also drops the cached guardrail secrets (credential_change.go).
	// 0 means unknown: a vault event then drops the guardrail secrets for
	// every project.
	PublicProjectID objectids.ProjectID
}

// RemoteResolver resolves secrets through elitea-main. It is safe for
// concurrent use.
type RemoteResolver struct {
	client gatewayv1.ProviderCredentialServiceClient
	ttl    time.Duration
	now    func() time.Time
	logger *slog.Logger
	cache  *credentialCache
	flight singleflight.Group
	// publicProjectID is RemoteResolverConfig.PublicProjectID.
	publicProjectID objectids.ProjectID
}

var _ CredentialResolver = (*RemoteResolver)(nil)

// NewRemoteResolver builds the resolver. A typed nil client is refused: it
// would pass a nil check and panic on the first call.
func NewRemoteResolver(cfg RemoteResolverConfig) (*RemoteResolver, error) {
	if cfg.Client != nil && isNilValue(cfg.Client) {
		return nil, errors.New("account: the credential service client is a typed nil")
	}
	if cfg.CacheTTL < 0 {
		cfg.CacheTTL = 0
	}
	if cfg.CacheTTL > MaxCredentialCacheTTL {
		cfg.CacheTTL = MaxCredentialCacheTTL
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &RemoteResolver{
		client: cfg.Client, ttl: cfg.CacheTTL, now: cfg.Now, logger: cfg.Logger,
		cache:           newCredentialCache(credentialCacheEntries),
		publicProjectID: cfg.PublicProjectID,
	}, nil
}

// isNilValue reports an interface that holds a nil pointer, map, func,
// channel or slice.
func isNilValue(v any) bool {
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Func, reflect.Chan, reflect.Slice, reflect.Interface:
		return rv.IsNil()
	default:
		return false
	}
}

// callGrant is the grant of the call on ctx and the project it is scoped to.
// ok is false when the call carries no usable grant, or when the grant names
// another project than the request's verified identity: elitea-main would
// decide for the grant's project, and the gateway selected rows for the
// identity's.
//
// The scope token (issue #3501) must name the same grant; its binding keys
// the cache. A call without one (an elitea-main of the release before) has
// the project binding.
func callGrant(ctx context.Context) (grant, token string, scope credentialgrant.Scope, ok bool) {
	grant = credentialgrant.FromContext(ctx)
	scope, parsed := credentialgrant.ParseScope(grant)
	if !parsed || scope.ProjectID != projectIDFromContext(ctx) {
		return "", "", credentialgrant.Scope{}, false
	}
	token = credentialgrant.ScopeTokenFromContext(ctx)
	binding, bound := credentialgrant.ParseBinding(grant, token)
	if !bound {
		return "", "", credentialgrant.Scope{}, false
	}
	scope.Binding = binding
	return grant, token, scope, true
}

// ResolveCredentials implements CredentialResolver.
func (r *RemoteResolver) ResolveCredentials(ctx context.Context, refs []CredentialRef) (map[CredentialRef]Resolution, error) {
	out := make(map[CredentialRef]Resolution, len(refs))
	if len(refs) == 0 {
		return out, nil
	}
	grant, token, scope, ok := callGrant(ctx)
	if !ok {
		metrics.CredentialRefusals.Inc("grant_refused")
		return nil, fmt.Errorf("%w: the call carries no credential grant for its project", ErrCredentialNotPermitted)
	}
	now := r.now()
	var missing []CredentialRef
	for _, ref := range refs {
		if material, hit := r.cache.get(rowKey(scope, ref), now); hit {
			metrics.CredentialCacheHits.Inc()
			out[ref] = Resolution{Material: material}
			continue
		}
		if r.ttl > 0 {
			metrics.CredentialCacheMisses.Inc()
		}
		missing = append(missing, ref)
	}
	for start := 0; start < len(missing); start += maxBatch {
		batch := missing[start:min(start+maxBatch, len(missing))]
		if err := r.fetchShared(ctx, callCredentials{grant: grant, token: token}, scope, now, batch, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// fetchShared coalesces concurrent misses of the same rows for the same grant
// project into one call: after a TTL expiry or a pod start, a hot row would
// otherwise cost one elitea-main round trip per in-flight request. Only
// resolved material is shared, which is what the cache would have served
// those requests a moment later; a refusal or an error belongs to the grant
// that got it, so a joiner then makes its own call. With the cache off
// nothing is shared: every request asks with its own grant.
func (r *RemoteResolver) fetchShared(ctx context.Context, grant callCredentials, scope credentialgrant.Scope, now time.Time,
	batch []CredentialRef, out map[CredentialRef]Resolution,
) error {
	if r.ttl <= 0 {
		return r.fetch(ctx, grant, scope, now, batch, out)
	}
	key := flightKey(scope, batch)
	v, err, shared := r.flight.Do(key, func() (any, error) {
		got := make(map[CredentialRef]Resolution, len(batch))
		// The leader's call must not end with the leader's request: a
		// joiner may still wait on it.
		callCtx := context.WithoutCancel(ctx)
		if err := r.fetch(callCtx, grant, scope, now, batch, got); err != nil {
			return nil, err
		}
		return got, nil
	})
	if !shared {
		if err != nil {
			return err
		}
		got, _ := v.(map[CredentialRef]Resolution)
		for ref, res := range got {
			out[ref] = res
		}
		return nil
	}
	got, _ := v.(map[CredentialRef]Resolution)
	var own []CredentialRef
	for _, ref := range batch {
		if res, ok := got[ref]; ok && err == nil && res.Refusal == nil {
			out[ref] = Resolution{Material: maps.Clone(res.Material)}
			continue
		}
		own = append(own, ref)
	}
	if len(own) == 0 {
		return nil
	}
	return r.fetch(ctx, grant, scope, now, own, out)
}

// flightKey names one coalesced call: the grant project, its binding and
// the rows. A joiner of another binding makes its own call: elitea-main may
// admit a row for one model and refuse it for another.
func flightKey(scope credentialgrant.Scope, batch []CredentialRef) string {
	parts := make([]string, 0, len(batch))
	for _, ref := range batch {
		parts = append(parts, ref.OwnerProjectID+"/"+ref.ConfigurationID+"/"+ref.Version)
	}
	slices.Sort(parts)
	return scope.ProjectID + "|" + scope.Binding + "|" + strings.Join(parts, ",")
}

// callCredentials is what the gateway forwards for one call: the grant and
// its scope token, byte for byte.
type callCredentials struct {
	grant, token string
}

// fetch makes one ResolveProviderCredentials call for batch.
func (r *RemoteResolver) fetch(ctx context.Context, grant callCredentials, scope credentialgrant.Scope, now time.Time,
	batch []CredentialRef, out map[CredentialRef]Resolution,
) error {
	request := &gatewayv1.ResolveProviderCredentialsRequest{Grant: grant.grant, GrantScope: grant.token}
	for _, ref := range batch {
		owner, err := strconv.ParseInt(ref.OwnerProjectID, 10, 64)
		if err != nil || owner <= 0 {
			// The account validated the id before it read the schema.
			return fmt.Errorf("%w: a credential owner project id is not a number", ErrCredentialResolverUnavailable)
		}
		request.Credentials = append(request.Credentials,
			&gatewayv1.ProviderCredentialRef{OwnerProjectId: owner, ConfigurationId: ref.ConfigurationID})
	}
	if r.client == nil {
		metrics.CredentialRefusals.Inc("unavailable")
		return fmt.Errorf("%w: no credential service client is configured (GATEWAY_CREDENTIAL_TLS_*)", ErrCredentialResolverUnavailable)
	}
	generation := r.cache.snapshot()
	callCtx, cancel := context.WithTimeout(ctx, resolveTimeout)
	defer cancel()
	started := time.Now()
	response, err := r.client.ResolveProviderCredentials(callCtx, request)
	metrics.ObserveCredentialResolve("provider_credentials", time.Since(started))
	if err != nil {
		return r.callFailure(ctx, "provider_credentials", err)
	}
	if response.GetGrantStatus() != gatewayv1.CredentialGrantStatus_CREDENTIAL_GRANT_STATUS_ACCEPTED {
		metrics.CredentialRefusals.Inc("grant_refused")
		return fmt.Errorf("%w: elitea-main refused the credential grant", ErrCredentialNotPermitted)
	}
	answered := map[CredentialRef]*gatewayv1.ResolvedProviderCredential{}
	for _, entry := range response.GetCredentials() {
		ref := CredentialRef{
			OwnerProjectID:  strconv.FormatInt(entry.GetCredential().GetOwnerProjectId(), 10),
			ConfigurationID: entry.GetCredential().GetConfigurationId(),
		}
		answered[ref] = entry
	}
	expires := now.Add(r.ttl)
	if scope.NotAfter.Before(expires) {
		expires = scope.NotAfter
	}
	// elitea-main resolves the row as it is now, so its answer belongs to the
	// version it reads. A row that a save changed meanwhile is read again by
	// the next call.
	unchanged, err := unchangedRows(callCtx)
	if err != nil {
		return err
	}
	for _, ref := range batch {
		if unchanged != nil && !unchanged[ref] {
			metrics.CredentialRefusals.Inc("row_changed")
			out[ref] = Resolution{Refusal: fmt.Errorf("%w: the row changed under the call", ErrCredentialSecretUnresolved)}
			continue
		}
		entry, found := answered[ref.row()]
		if !found {
			metrics.CredentialRefusals.Inc("unavailable")
			return fmt.Errorf("%w: elitea-main did not answer every requested credential", ErrCredentialResolverUnavailable)
		}
		if refusal := entry.GetRefusal(); refusal != gatewayv1.CredentialRefusal_CREDENTIAL_REFUSAL_UNSPECIFIED {
			code, err := refusalOf(refusal)
			metrics.CredentialRefusals.Inc(code)
			out[ref] = Resolution{Refusal: err}
			continue
		}
		material := map[string]string{}
		for name, value := range entry.GetMaterial() {
			material[name] = value
		}
		out[ref] = Resolution{Material: material}
		if r.ttl > 0 && expires.After(now) {
			r.cache.put(rowKey(scope, ref), material, expires, generation)
		}
	}
	return nil
}

// refusalOf maps a per-row refusal to its metric code and its error.
func refusalOf(refusal gatewayv1.CredentialRefusal) (string, error) {
	switch refusal {
	case gatewayv1.CredentialRefusal_CREDENTIAL_REFUSAL_NOT_PERMITTED:
		return "not_permitted", fmt.Errorf("%w: elitea-main refused the row for this project", ErrCredentialNotPermitted)
	case gatewayv1.CredentialRefusal_CREDENTIAL_REFUSAL_NOT_FOUND:
		return "not_found", fmt.Errorf("%w: elitea-main found no such row", ErrCredentialSecretUnresolved)
	case gatewayv1.CredentialRefusal_CREDENTIAL_REFUSAL_SECRET_MISSING:
		return "secret_missing", fmt.Errorf("%w: the owner's vault does not hold the referenced secret", ErrCredentialSecretUnresolved)
	case gatewayv1.CredentialRefusal_CREDENTIAL_REFUSAL_LITERAL_REFUSED:
		return "literal_refused", fmt.Errorf("%w: the row holds a literal value the policy refuses", ErrCredentialSecretUnresolved)
	default:
		return "unavailable", fmt.Errorf("%w: elitea-main answered an unknown refusal", ErrCredentialResolverUnavailable)
	}
}

// callFailure maps a failed call. The caller's own cancellation is returned
// as itself; everything else is the typed unavailable error. The status text
// is not logged or returned: only its code.
func (r *RemoteResolver) callFailure(ctx context.Context, rpc string, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	metrics.CredentialRefusals.Inc("unavailable")
	code := status.Code(err)
	r.logger.WarnContext(ctx, "credential service call failed",
		"rpc", rpc, "grpc_code", code.String(), "error_code", "credential_resolver_unavailable")
	if code == codes.Unimplemented {
		return fmt.Errorf("%w: elitea-main does not serve ProviderCredentialService (upgrade elitea-main first)", ErrCredentialResolverUnavailable)
	}
	return fmt.Errorf("%w: %s", ErrCredentialResolverUnavailable, code.String())
}

// ResolveGuardrailSecret implements CredentialResolver.
func (r *RemoteResolver) ResolveGuardrailSecret(ctx context.Context, req GuardrailSecretRequest) (string, error) {
	grant, token, scope, ok := callGrant(ctx)
	if !ok {
		metrics.CredentialRefusals.Inc("grant_refused")
		return "", fmt.Errorf("%w: the call carries no credential grant for its project", ErrCredentialNotPermitted)
	}
	now := r.now()
	key := cacheKey{project: scope.ProjectID, binding: guardrailBinding(scope), kind: kindGuardrail, a: req.GuardrailID, b: req.Detector + "\x00" + req.Field}
	if material, hit := r.cache.get(key, now); hit {
		metrics.CredentialCacheHits.Inc()
		return material[req.Field], nil
	}
	if r.ttl > 0 {
		metrics.CredentialCacheMisses.Inc()
	}
	if r.client == nil {
		metrics.CredentialRefusals.Inc("unavailable")
		return "", fmt.Errorf("%w: no credential service client is configured (GATEWAY_CREDENTIAL_TLS_*)", ErrCredentialResolverUnavailable)
	}
	generation := r.cache.snapshot()
	callCtx, cancel := context.WithTimeout(ctx, resolveTimeout)
	defer cancel()
	started := time.Now()
	response, err := r.client.ResolveGuardrailSecret(callCtx, &gatewayv1.ResolveGuardrailSecretRequest{
		Grant: grant, GrantScope: token, GuardrailId: req.GuardrailID, Detector: req.Detector, Field: req.Field,
	})
	metrics.ObserveCredentialResolve("guardrail_secret", time.Since(started))
	if err != nil {
		return "", r.callFailure(ctx, "guardrail_secret", err)
	}
	if response.GetGrantStatus() != gatewayv1.CredentialGrantStatus_CREDENTIAL_GRANT_STATUS_ACCEPTED {
		metrics.CredentialRefusals.Inc("grant_refused")
		return "", fmt.Errorf("%w: elitea-main refused the credential grant", ErrCredentialNotPermitted)
	}
	if refusal := response.GetRefusal(); refusal != gatewayv1.CredentialRefusal_CREDENTIAL_REFUSAL_UNSPECIFIED {
		code, err := refusalOf(refusal)
		metrics.CredentialRefusals.Inc(code)
		return "", err
	}
	secret := response.GetSecret()
	expires := now.Add(r.ttl)
	if scope.NotAfter.Before(expires) {
		expires = scope.NotAfter
	}
	if r.ttl > 0 && expires.After(now) {
		r.cache.put(key, map[string]string{req.Field: secret}, expires, generation)
	}
	return secret, nil
}

// Invalidate implements CredentialResolver.
func (r *RemoteResolver) Invalidate(ctx context.Context, ref CredentialRef) {
	project := projectIDFromContext(ctx)
	if project == "" {
		return
	}
	// Every binding: the provider refused the key, whichever model fetched it.
	r.cache.dropMatching(func(k cacheKey) bool {
		return k.project == project && k.kind == kindRow && k.a == ref.OwnerProjectID && k.b == ref.ConfigurationID
	})
}

// rowKey is the cache key of one row for the call's grant.
func rowKey(scope credentialgrant.Scope, ref CredentialRef) cacheKey {
	return cacheKey{project: scope.ProjectID, binding: scope.Binding, kind: kindRow, a: ref.OwnerProjectID, b: ref.ConfigurationID, version: ref.Version}
}

// guardrailBinding is the binding a guardrail entry is keyed by.
// elitea-main resolves a guardrail secret for every binding but "none", so
// the model does not split the entry.
func guardrailBinding(scope credentialgrant.Scope) string {
	if scope.Binding == credentialgrant.BindingNone {
		return credentialgrant.BindingNone
	}
	return credentialgrant.BindingProject
}

// ─── the cache ────────────────────────────────────────────────────────────────

type cacheKind uint8

const (
	kindRow cacheKind = iota + 1
	kindGuardrail
)

// cacheKey scopes an entry to the grant project and the grant binding that
// fetched it.
type cacheKey struct {
	project string
	binding string
	kind    cacheKind
	a, b    string
	// version is CredentialRef.Version, "" for a guardrail secret.
	version string
}

type cacheEntry struct {
	key      cacheKey
	material map[string]string
	expires  time.Time
}

// credentialCache is a bounded LRU with per-entry expiry.
type credentialCache struct {
	mu    sync.Mutex
	max   int
	order *list.List
	items map[cacheKey]*list.Element
	// generation counts the drops (dropMatching). A fetch reads it before
	// its call to elitea-main and puts only when no drop happened in
	// between: a change event that arrives while a fetch of the old secret
	// is in flight must not be undone by that fetch (issue #3515).
	generation uint64
}

func newCredentialCache(maxEntries int) *credentialCache {
	return &credentialCache{max: maxEntries, order: list.New(), items: map[cacheKey]*list.Element{}}
}

// get returns a copy of the entry's material while it has not expired.
func (c *credentialCache) get(key cacheKey, now time.Time) (map[string]string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		return nil, false
	}
	entry, _ := el.Value.(*cacheEntry)
	if !now.Before(entry.expires) {
		c.removeLocked(el)
		return nil, false
	}
	c.order.MoveToFront(el)
	out := make(map[string]string, len(entry.material))
	for name, value := range entry.material {
		out[name] = value
	}
	return out, true
}

// snapshot returns the generation a fetch must still see at its put.
func (c *credentialCache) snapshot() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.generation
}

// put stores an entry fetched at generation. It stores nothing when a drop
// happened after that generation was read, and reports whether it stored.
func (c *credentialCache) put(key cacheKey, material map[string]string, expires time.Time, generation uint64) bool {
	stored := make(map[string]string, len(material))
	for name, value := range material {
		stored[name] = value
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.generation != generation {
		clear(stored)
		return false
	}
	if el, ok := c.items[key]; ok {
		c.removeLocked(el)
	}
	c.items[key] = c.order.PushFront(&cacheEntry{key: key, material: stored, expires: expires})
	for c.order.Len() > c.max {
		c.removeLocked(c.order.Back())
	}
	return true
}

// removeLocked unlinks an entry and clears its map. Go strings cannot be
// overwritten in place, so the values are released, not zeroed.
func (c *credentialCache) removeLocked(el *list.Element) {
	entry, _ := c.order.Remove(el).(*cacheEntry)
	delete(c.items, entry.key)
	clear(entry.material)
}

// ─── the gRPC client ──────────────────────────────────────────────────────────

// CredentialClientConfig is the gateway's client of elitea-main's platform
// listener: GATEWAY_CREDENTIAL_SERVICE_ADDR and GATEWAY_CREDENTIAL_TLS_*.
type CredentialClientConfig struct {
	// Address is https://host:port. The TLS server name is the host.
	Address  string
	CertFile string
	KeyFile  string
	CAFile   string
}

// Configured reports whether any client material is set.
func (c CredentialClientConfig) Configured() bool {
	return c.CertFile != "" || c.KeyFile != "" || c.CAFile != ""
}

// DialCredentialService builds the ProviderCredentialService client: TLS
// 1.3, the runtime-CA client certificate, the server verified against
// CAFile. The connection is lazy, so an unreachable elitea-main fails the
// first call, not the start-up. All three files are required, and they must
// load now.
//
// The client certificate and key are read again for each handshake
// (GetClientCertificate, as libs/go/observability does): cert-manager renews
// them in place, and a key pair held from start-up would fail every call once
// it expires, with the pod still Ready. A handshake whose files do not load
// fails; it never continues without a certificate. The CA is read once: the
// runtime CA is long-lived, and a CA rotation restarts the workloads.
func DialCredentialService(cfg CredentialClientConfig) (gatewayv1.ProviderCredentialServiceClient, *grpc.ClientConn, error) {
	if cfg.CertFile == "" || cfg.KeyFile == "" || cfg.CAFile == "" {
		return nil, nil, errors.New("account: GATEWAY_CREDENTIAL_TLS_CERT_FILE, GATEWAY_CREDENTIAL_TLS_KEY_FILE " +
			"and GATEWAY_CREDENTIAL_TLS_CA_FILE must all be set: the gateway calls elitea-main's " +
			"ProviderCredentialService with a runtime-CA client certificate")
	}
	target, serverName, err := credentialTarget(cfg.Address)
	if err != nil {
		return nil, nil, err
	}
	// Load once now, so wrong paths or bad files stop the start-up.
	if _, err := cfg.loadPair(); err != nil {
		return nil, nil, err
	}
	roots, err := cfg.loadRoots()
	if err != nil {
		return nil, nil, err
	}
	tlsConfig := &tls.Config{
		MinVersion: tls.VersionTLS13,
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			return cfg.loadPair()
		},
		RootCAs:    roots,
		ServerName: serverName,
		NextProtos: []string{"h2"},
	}
	conn, err := grpc.NewClient(target,
		grpc.WithTransportCredentials(credentials.NewTLS(tlsConfig)),
		// A direct in-cluster hop: an HTTPS_PROXY set for provider egress
		// must not carry it.
		grpc.WithNoProxy(),
		grpctrace.ClientOption(),
	)
	if err != nil {
		return nil, nil, fmt.Errorf("account: build the credential service client: %w", err)
	}
	return gatewayv1.NewProviderCredentialServiceClient(conn), conn, nil
}

func (c CredentialClientConfig) loadPair() (*tls.Certificate, error) {
	cert, err := tls.LoadX509KeyPair(c.CertFile, c.KeyFile)
	if err != nil {
		return nil, fmt.Errorf("account: load the credential client certificate: %w", err)
	}
	return &cert, nil
}

func (c CredentialClientConfig) loadRoots() (*x509.CertPool, error) {
	caPEM, err := os.ReadFile(c.CAFile)
	if err != nil {
		return nil, fmt.Errorf("account: read the credential service CA: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("account: no certificate in GATEWAY_CREDENTIAL_TLS_CA_FILE %q", c.CAFile)
	}
	return roots, nil
}

// credentialTarget reads https://host:port into a gRPC target and a TLS
// server name.
func credentialTarget(address string) (string, string, error) {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.Port() == "" ||
		(u.Path != "" && u.Path != "/") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", "", fmt.Errorf("account: GATEWAY_CREDENTIAL_SERVICE_ADDR %q must be https://host:port", address)
	}
	return "dns:///" + net.JoinHostPort(u.Hostname(), u.Port()), u.Hostname(), nil
}
