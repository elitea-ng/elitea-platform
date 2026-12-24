package storage

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"google.golang.org/grpc/codes"
)

const (
	SandboxDepCacheKindPython      = "python"
	SandboxDepCacheKindNative      = "native"
	sandboxDepCacheKeyBytes        = 32
	sandboxDepCacheMaxContentBytes = int64(136*1024*1024 + 128*1024)
	sandboxDepCacheMaxGCBatch      = 64
)

// SandboxDependencyCacheEntry is one verified cache index row returned to
// LookupSandboxDependencyCache. TenantID and ProjectID are derived strictly
// from the caller's live execution claim inside PostgreSQL.
type SandboxDependencyCacheEntry struct {
	TenantID     string
	ProjectID    objectids.ProjectID
	Kind         string
	BundleRoot   string
	BundleJSON   []byte
	ContentBytes int64
}

// SandboxDependencyCacheGCClaim represents one row leased exclusively for
// unreferenced object-store deletion outside any database transaction.
type SandboxDependencyCacheGCClaim struct {
	TenantID      string
	ProjectID     objectids.ProjectID
	Kind          string
	CacheKey      []byte
	BundleRoot    string
	EvictionOwner string
	EvictionEpoch uint64
}

// SandboxDependencyCacheStore owns claim-bound authorization and cache metadata
// persistence for LookupSandboxDependencyCache and RecordSandboxDependencyCache.
type SandboxDependencyCacheStore interface {
	ResolveClaimScope(ctx context.Context, claim ContentClaim) (SandboxBundleScope, string, objectids.ProjectID, error)
	Lookup(ctx context.Context, claim ContentClaim, kind string, cacheKey []byte) (SandboxDependencyCacheEntry, bool, error)
	Record(ctx context.Context, claim ContentClaim, kind string, cacheKey []byte, bundleRoot string, bundleJSON []byte, contentBytes int64, ttl time.Duration) (bool, error)
	MarkStaleMissing(ctx context.Context, claim ContentClaim, kind string, cacheKey []byte, bundleRoot string) error
}

// SandboxDependencyCacheEvictor drives the two-phase garbage collection sweep
// without holding database locks across object-store I/O.
type SandboxDependencyCacheEvictor interface {
	ExpireDue(ctx context.Context, limit int) (int64, error)
	ClaimGarbage(ctx context.Context, owner string, limit int) (int64, []SandboxDependencyCacheGCClaim, error)
	CompleteGarbage(ctx context.Context, claim SandboxDependencyCacheGCClaim) error
}

// SandboxDependencyCacheService backs LookupSandboxDependencyCache and
// RecordSandboxDependencyCache on RuntimeContentService.
type SandboxDependencyCacheService struct {
	store   SandboxDependencyCacheStore
	bundles *SandboxBundleStore
	ttl     time.Duration
}

// NewSandboxDependencyCacheService constructs the dependency cache RPC service.
// A zero ttl delegates default TTL selection to the store.
func NewSandboxDependencyCacheService(store SandboxDependencyCacheStore, bundles *SandboxBundleStore, ttl time.Duration) (*SandboxDependencyCacheService, error) {
	if store == nil || bundles == nil || ttl < 0 || ttl > 30*24*time.Hour {
		return nil, errors.New("sandbox dependency cache requires store, bundle storage, and a bounded ttl")
	}
	return &SandboxDependencyCacheService{
		store:   store,
		bundles: bundles,
		ttl:     ttl,
	}, nil
}

// WithSandboxDependencyCache enables LookupSandboxDependencyCache and
// RecordSandboxDependencyCache. Must be called before Register. Nil leaves both
// RPCs returning Unimplemented.
func (s *ContentServer) WithSandboxDependencyCache(service *SandboxDependencyCacheService) *ContentServer {
	if s == nil {
		return nil
	}
	s.sandboxDepCache = service
	return s
}

func sandboxDepCacheKind(kind runtimev1.SandboxBundleKindV1) (string, error) {
	switch kind {
	case runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_PYTHON:
		return SandboxDepCacheKindPython, nil
	case runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_NATIVE:
		return SandboxDepCacheKindNative, nil
	default:
		return "", ErrContentRejected
	}
}

func openVerifiedSandboxBundle(ctx context.Context, store *SandboxBundleStore, kind runtimev1.SandboxBundleKindV1, scope SandboxBundleScope, root string) (sandboxStoredBundle, error) {
	switch kind {
	case runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_PYTHON:
		bundle, err := store.OpenBundle(ctx, scope, root)
		if err != nil {
			return nil, err
		}
		return bundle, nil
	case runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_NATIVE:
		bundle, err := store.OpenNativeBundle(ctx, scope, root)
		if err != nil {
			return nil, err
		}
		return bundle, nil
	default:
		return nil, ErrContentRejected
	}
}

// LookupSandboxDependencyCache resolves a cached bundle under the live claim's
// project scope and verifies that object storage still holds the exact metadata.
func (s *ContentServer) LookupSandboxDependencyCache(ctx context.Context, request *runtimev1.LookupSandboxDependencyCacheRequestV1) (*runtimev1.LookupSandboxDependencyCacheResponseV1, error) {
	svc := s.sandboxDepCache
	if svc == nil {
		return nil, contentStatus(codes.Unimplemented)
	}
	if request == nil || len(request.ProtoReflect().GetUnknown()) > 0 || (request.GetScope() != nil && len(request.GetScope().ProtoReflect().GetUnknown()) > 0) {
		return nil, contentStatus(codes.InvalidArgument)
	}
	release, err := acquireContentSlot(s.requests)
	if err != nil {
		return nil, err
	}
	defer release()
	claim, err := parseExecutionClaim(ctx, request.GetScope())
	if err != nil {
		return nil, s.unauthenticated(ctx, "LookupSandboxDependencyCache", request.GetScope().GetExecutionId())
	}
	kind, err := sandboxDepCacheKind(request.GetKind())
	if err != nil || len(request.GetCacheKey()) != sandboxDepCacheKeyBytes {
		return nil, contentStatus(codes.InvalidArgument)
	}
	entry, hit, err := svc.store.Lookup(ctx, claim, kind, request.GetCacheKey())
	if err != nil {
		return nil, sandboxDepCacheStatus(ctx, err)
	}
	if !hit {
		return &runtimev1.LookupSandboxDependencyCacheResponseV1{Hit: false}, nil
	}
	if entry.Kind != kind || !sandboxDigest(entry.BundleRoot) || len(entry.BundleJSON) == 0 || len(entry.BundleJSON) > sandboxBundleMetadataLimit {
		s.logger.ErrorContext(ctx, "sandbox dependency cache entry invalid")
		return nil, contentStatus(codes.Internal)
	}
	scope, err := NewSandboxBundleScope(entry.TenantID, int32(entry.ProjectID.Int64()))
	if err != nil {
		s.logger.ErrorContext(ctx, "sandbox dependency cache scope invalid")
		return nil, contentStatus(codes.Internal)
	}
	bundle, err := openVerifiedSandboxBundle(ctx, svc.bundles, request.GetKind(), scope, entry.BundleRoot)
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrContentNotFound) {
		if markErr := svc.store.MarkStaleMissing(ctx, claim, kind, request.GetCacheKey(), entry.BundleRoot); markErr != nil {
			if errors.Is(markErr, ErrContentUnauthorized) {
				return nil, contentStatus(codes.PermissionDenied)
			}
			s.logger.WarnContext(ctx, "sandbox dependency cache stale mark failed")
		}
		return &runtimev1.LookupSandboxDependencyCacheResponseV1{Hit: false}, nil
	}
	if errors.Is(err, ErrContentRejected) {
		s.logger.ErrorContext(ctx, "sandbox dependency cache metadata verification failed")
		return nil, contentStatus(codes.Internal)
	}
	if err != nil {
		s.logger.WarnContext(ctx, "sandbox dependency cache object read failed")
		return nil, sandboxDepCacheStatus(ctx, err)
	}
	native := bundle.nativeBytes()
	if !bytes.Equal(native, entry.BundleJSON) {
		s.logger.ErrorContext(ctx, "sandbox dependency cache metadata mismatch")
		return nil, contentStatus(codes.Internal)
	}
	return &runtimev1.LookupSandboxDependencyCacheResponseV1{
		Hit:        true,
		BundleRoot: entry.BundleRoot,
		BundleJson: bytes.Clone(native),
	}, nil
}

// RecordSandboxDependencyCache authorizes the live claim BEFORE reading object
// storage, verifies the already-committed bundle from SandboxBundleStore, and
// records the index row derived solely from the stored metadata.
func (s *ContentServer) RecordSandboxDependencyCache(ctx context.Context, request *runtimev1.RecordSandboxDependencyCacheRequestV1) (*runtimev1.RecordSandboxDependencyCacheResponseV1, error) {
	svc := s.sandboxDepCache
	if svc == nil {
		return nil, contentStatus(codes.Unimplemented)
	}
	if request == nil || len(request.ProtoReflect().GetUnknown()) > 0 || (request.GetScope() != nil && len(request.GetScope().ProtoReflect().GetUnknown()) > 0) {
		return nil, contentStatus(codes.InvalidArgument)
	}
	release, err := acquireContentSlot(s.requests)
	if err != nil {
		return nil, err
	}
	defer release()
	claim, err := parseExecutionClaim(ctx, request.GetScope())
	if err != nil {
		return nil, s.unauthenticated(ctx, "RecordSandboxDependencyCache", request.GetScope().GetExecutionId())
	}
	kind, err := sandboxDepCacheKind(request.GetKind())
	if err != nil || len(request.GetCacheKey()) != sandboxDepCacheKeyBytes || !sandboxDigest(request.GetBundleRoot()) {
		return nil, contentStatus(codes.InvalidArgument)
	}
	scope, _, _, err := svc.store.ResolveClaimScope(ctx, claim)
	if err != nil {
		return nil, sandboxDepCacheStatus(ctx, err)
	}
	bundle, err := openVerifiedSandboxBundle(ctx, svc.bundles, request.GetKind(), scope, request.GetBundleRoot())
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrContentNotFound) {
		return nil, contentStatus(codes.NotFound)
	}
	if errors.Is(err, ErrContentRejected) {
		s.logger.ErrorContext(ctx, "sandbox dependency cache record verification failed")
		return nil, contentStatus(codes.Internal)
	}
	if err != nil {
		return nil, sandboxDepCacheStatus(ctx, err)
	}
	native := bundle.nativeBytes()
	if len(native) == 0 || len(native) > sandboxBundleMetadataLimit {
		s.logger.ErrorContext(ctx, "sandbox dependency cache record metadata invalid")
		return nil, contentStatus(codes.Internal)
	}
	contentBytes := int64(len(native))
	for _, file := range bundle.recordedFiles() {
		if file.Bytes < 0 || file.Bytes > sandboxDepCacheMaxContentBytes-contentBytes {
			s.logger.WarnContext(ctx, "sandbox dependency cache record skipped", "kind", kind, "reason", "content_bytes_limit")
			return &runtimev1.RecordSandboxDependencyCacheResponseV1{Recorded: false}, nil
		}
		contentBytes += file.Bytes
	}
	if contentBytes <= 0 || contentBytes > sandboxDepCacheMaxContentBytes {
		s.logger.WarnContext(ctx, "sandbox dependency cache record skipped", "kind", kind, "reason", "content_bytes_limit")
		return &runtimev1.RecordSandboxDependencyCacheResponseV1{Recorded: false}, nil
	}
	recorded, err := svc.store.Record(ctx, claim, kind, request.GetCacheKey(), request.GetBundleRoot(), native, contentBytes, svc.ttl)
	if err != nil {
		return nil, sandboxDepCacheStatus(ctx, err)
	}
	return &runtimev1.RecordSandboxDependencyCacheResponseV1{Recorded: recorded}, nil
}

func sandboxDepCacheStatus(_ context.Context, err error) error {
	switch {
	case errors.Is(err, ErrContentUnauthorized), errors.Is(err, ErrAccessDenied):
		return contentStatus(codes.PermissionDenied)
	case errors.Is(err, ErrContentRejected):
		return contentStatus(codes.InvalidArgument)
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return contentStatus(codes.DeadlineExceeded)
	default:
		return contentStatus(codes.Unavailable)
	}
}

// SweepSandboxDependencyCache expires due cache rows, claims unreferenced
// eviction rows without holding database locks during object deletion, removes
// each bundle from object storage, and deletes each DB row fenced on its lease.
func (store *SandboxBundleStore) SweepSandboxDependencyCache(ctx context.Context, evictor SandboxDependencyCacheEvictor, owner string, limit int) error {
	if store == nil || evictor == nil || owner == "" || len(owner) > 128 || strings.ContainsAny(owner, "\r\n\x00") || limit < 1 || limit > sandboxDepCacheMaxGCBatch {
		return ErrContentRejected
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	_, expireErr := evictor.ExpireDue(ctx, limit)
	_, claims, claimErr := evictor.ClaimGarbage(ctx, owner, limit)
	failures := errors.Join(expireErr, claimErr)
	for _, claim := range claims {
		if ctx.Err() != nil {
			failures = errors.Join(failures, ctx.Err())
			break
		}
		var protoKind runtimev1.SandboxBundleKindV1
		switch claim.Kind {
		case SandboxDepCacheKindPython:
			protoKind = runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_PYTHON
		case SandboxDepCacheKindNative:
			protoKind = runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_NATIVE
		default:
			failures = errors.Join(failures, ErrContentRejected)
			continue
		}
		scope, err := NewSandboxBundleScope(claim.TenantID, int32(claim.ProjectID.Int64()))
		if err != nil {
			failures = errors.Join(failures, err)
			continue
		}
		if err := store.DeleteBundle(ctx, scope, protoKind, claim.BundleRoot); err != nil {
			failures = errors.Join(failures, err)
			continue
		}
		if err := evictor.CompleteGarbage(ctx, claim); err != nil {
			failures = errors.Join(failures, err)
		}
	}
	return failures
}
