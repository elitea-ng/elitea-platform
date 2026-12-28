package storage

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

// The project of the dependency cache tests, and the tenant text the fake store
// returns for it.
var depCacheTestProject = objectids.ProjectIDFromTestNumber(2)

const depCacheTestTenant = "tenant-a"

type depCacheFakeStore struct {
	mu           sync.Mutex
	order        []string
	resolveScope SandboxBundleScope
	resolveErr   error
	lookupEntry  SandboxDependencyCacheEntry
	lookupHit    bool
	lookupErr    error
	recordResult bool
	recordErr    error
	markErr      error
	recorded     struct {
		kind         string
		cacheKey     []byte
		bundleRoot   string
		bundleJSON   []byte
		contentBytes int64
		ttl          time.Duration
	}
	marked struct {
		called     bool
		kind       string
		cacheKey   []byte
		bundleRoot string
	}
}

func (f *depCacheFakeStore) ResolveClaimScope(_ context.Context, _ ContentClaim) (SandboxBundleScope, string, objectids.ProjectID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.order = append(f.order, "resolve")
	if f.resolveErr != nil {
		return SandboxBundleScope{}, "", objectids.ProjectID{}, f.resolveErr
	}
	return f.resolveScope, depCacheTestTenant, depCacheTestProject, nil
}

func (f *depCacheFakeStore) Lookup(_ context.Context, _ ContentClaim, _ string, _ []byte) (SandboxDependencyCacheEntry, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.order = append(f.order, "lookup")
	return f.lookupEntry, f.lookupHit, f.lookupErr
}

func (f *depCacheFakeStore) Record(_ context.Context, _ ContentClaim, kind string, cacheKey []byte, bundleRoot string, bundleJSON []byte, contentBytes int64, ttl time.Duration) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.order = append(f.order, "record")
	f.recorded.kind = kind
	f.recorded.cacheKey = bytes.Clone(cacheKey)
	f.recorded.bundleRoot = bundleRoot
	f.recorded.bundleJSON = bytes.Clone(bundleJSON)
	f.recorded.contentBytes = contentBytes
	f.recorded.ttl = ttl
	return f.recordResult, f.recordErr
}

func (f *depCacheFakeStore) MarkStaleMissing(_ context.Context, _ ContentClaim, kind string, cacheKey []byte, bundleRoot string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.order = append(f.order, "mark_stale")
	f.marked.called = true
	f.marked.kind = kind
	f.marked.cacheKey = bytes.Clone(cacheKey)
	f.marked.bundleRoot = bundleRoot
	return f.markErr
}

type depCacheFakeObjectStore struct {
	ObjectStore
	mu          sync.Mutex
	objects     map[ObjectRef][]byte
	getCalls    int
	deleteOrder []string
	deleteErrs  map[ObjectRef]error
	getErr      error
	onGet       func()
}

func (o *depCacheFakeObjectStore) Get(_ context.Context, ref ObjectRef, _ *ByteRange) (io.ReadCloser, ObjectInfo, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.getCalls++
	if o.onGet != nil {
		o.onGet()
	}
	if o.getErr != nil {
		return nil, ObjectInfo{}, o.getErr
	}
	data, ok := o.objects[ref]
	if !ok {
		return nil, ObjectInfo{}, ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(data)), ObjectInfo{Size: int64(len(data))}, nil
}

func (o *depCacheFakeObjectStore) Delete(_ context.Context, ref ObjectRef) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.deleteOrder = append(o.deleteOrder, ref.Key())
	if err, ok := o.deleteErrs[ref]; ok {
		return err
	}
	if _, ok := o.objects[ref]; !ok {
		return ErrNotFound
	}
	delete(o.objects, ref)
	return nil
}

func newDepCacheTestEnv(t *testing.T) (*ContentServer, *depCacheFakeStore, *SandboxBundleStore, *depCacheFakeObjectStore, SandboxBundleScope, context.Context, *x509.Certificate) {
	t.Helper()
	backend := &depCacheFakeObjectStore{objects: make(map[ObjectRef][]byte)}
	spoolDir := filepath.Join(t.TempDir(), "spool")
	require.NoError(t, os.Mkdir(spoolDir, 0o700))
	bundleStore, err := NewSandboxBundleStore(backend, spoolDir, 4)
	require.NoError(t, err)
	scope, err := NewSandboxBundleScope("tenant-a", depCacheTestProject)
	require.NoError(t, err)
	fake := &depCacheFakeStore{resolveScope: scope, recordResult: true}
	svc, err := NewSandboxDependencyCacheService(fake, bundleStore, 24*time.Hour)
	require.NoError(t, err)
	server := &ContentServer{
		requests: make(chan struct{}, 4),
		logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	server.WithSandboxDependencyCache(svc)
	peer := sandboxPeer(t, "worker.test")
	ctx := contentClaimContext(context.Background(), peer, "23456789abcdef0123456789abcdef01", bytes.Repeat([]byte{0x42}, 32))
	return server, fake, bundleStore, backend, scope, ctx, peer
}

func putDepCachePythonFixture(t *testing.T, backend *depCacheFakeObjectStore, scope SandboxBundleScope) (*PythonSandboxBundle, int64) {
	t.Helper()
	var record sandboxBundleRecord
	require.NoError(t, json.Unmarshal([]byte(nativeSandboxBundle), &record))
	bundle, err := ParsePythonSandboxBundle([]byte(nativeSandboxBundle), record.Digest)
	require.NoError(t, err)
	ref, err := sandboxRef(scope, bundle, bundle.metadataName())
	require.NoError(t, err)
	backend.objects[ref] = bundle.nativeBytes()
	total := int64(len(bundle.nativeBytes()))
	for _, f := range bundle.recordedFiles() {
		fRef, fErr := sandboxRef(scope, bundle, f.Name)
		require.NoError(t, fErr)
		backend.objects[fRef] = []byte("x")
		total += f.Bytes
	}
	return bundle, total
}

func putDepCacheNativeFixture(t *testing.T, backend *depCacheFakeObjectStore, scope SandboxBundleScope) (*NativeSandboxBundle, int64) {
	t.Helper()
	_, bundle := nativeFixture(t)
	ref, err := sandboxRef(scope, bundle, bundle.metadataName())
	require.NoError(t, err)
	backend.objects[ref] = bundle.nativeBytes()
	total := int64(len(bundle.nativeBytes()))
	for _, f := range bundle.recordedFiles() {
		fRef, fErr := sandboxRef(scope, bundle, f.Name)
		require.NoError(t, fErr)
		backend.objects[fRef] = []byte("x")
		total += f.Bytes
	}
	return bundle, total
}

func TestSandboxDependencyCacheRPCUnimplementedAndValidation(t *testing.T) {
	scope := contentScope(refusalExecution, 1)
	key := bytes.Repeat([]byte{0x11}, 32)
	root := strings.Repeat("a", 64)

	unwired := &ContentServer{requests: make(chan struct{}, 2), logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	_, err := unwired.LookupSandboxDependencyCache(context.Background(), &runtimev1.LookupSandboxDependencyCacheRequestV1{Scope: scope, Kind: runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_PYTHON, CacheKey: key})
	requireContentCode(t, err, codes.Unimplemented)
	_, err = unwired.RecordSandboxDependencyCache(context.Background(), &runtimev1.RecordSandboxDependencyCacheRequestV1{Scope: scope, Kind: runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_PYTHON, CacheKey: key, BundleRoot: root})
	requireContentCode(t, err, codes.Unimplemented)

	server, _, _, _, _, ctx, _ := newDepCacheTestEnv(t)
	for _, badKind := range []runtimev1.SandboxBundleKindV1{runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_UNSPECIFIED, runtimev1.SandboxBundleKindV1(99)} {
		_, err = server.LookupSandboxDependencyCache(ctx, &runtimev1.LookupSandboxDependencyCacheRequestV1{Scope: scope, Kind: badKind, CacheKey: key})
		requireContentCode(t, err, codes.InvalidArgument)
		_, err = server.RecordSandboxDependencyCache(ctx, &runtimev1.RecordSandboxDependencyCacheRequestV1{Scope: scope, Kind: badKind, CacheKey: key, BundleRoot: root})
		requireContentCode(t, err, codes.InvalidArgument)
	}
	for _, badKey := range [][]byte{nil, {}, bytes.Repeat([]byte{1}, 31), bytes.Repeat([]byte{1}, 33)} {
		_, err = server.LookupSandboxDependencyCache(ctx, &runtimev1.LookupSandboxDependencyCacheRequestV1{Scope: scope, Kind: runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_PYTHON, CacheKey: badKey})
		requireContentCode(t, err, codes.InvalidArgument)
		_, err = server.RecordSandboxDependencyCache(ctx, &runtimev1.RecordSandboxDependencyCacheRequestV1{Scope: scope, Kind: runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_PYTHON, CacheKey: badKey, BundleRoot: root})
		requireContentCode(t, err, codes.InvalidArgument)
	}
	for _, badRoot := range []string{"", "abc", strings.Repeat("A", 64), strings.Repeat("g", 64), strings.Repeat("a", 65)} {
		_, err = server.RecordSandboxDependencyCache(ctx, &runtimev1.RecordSandboxDependencyCacheRequestV1{Scope: scope, Kind: runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_PYTHON, CacheKey: key, BundleRoot: badRoot})
		requireContentCode(t, err, codes.InvalidArgument)
	}

	// Unknown protobuf fields (outer message and nested scope) fail closed with InvalidArgument.
	unknownLookup := &runtimev1.LookupSandboxDependencyCacheRequestV1{Scope: scope, Kind: runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_PYTHON, CacheKey: key}
	unknownLookup.ProtoReflect().SetUnknown([]byte{0x78, 0x01}) // field 15 varint 1
	_, err = server.LookupSandboxDependencyCache(ctx, unknownLookup)
	requireContentCode(t, err, codes.InvalidArgument)

	unknownScope := contentScope(refusalExecution, 1)
	unknownScope.ProtoReflect().SetUnknown([]byte{0x78, 0x01})
	_, err = server.LookupSandboxDependencyCache(ctx, &runtimev1.LookupSandboxDependencyCacheRequestV1{Scope: unknownScope, Kind: runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_PYTHON, CacheKey: key})
	requireContentCode(t, err, codes.InvalidArgument)

	unknownRecord := &runtimev1.RecordSandboxDependencyCacheRequestV1{Scope: scope, Kind: runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_PYTHON, CacheKey: key, BundleRoot: root}
	unknownRecord.ProtoReflect().SetUnknown([]byte{0x78, 0x01})
	_, err = server.RecordSandboxDependencyCache(ctx, unknownRecord)
	requireContentCode(t, err, codes.InvalidArgument)

	_, err = server.RecordSandboxDependencyCache(ctx, &runtimev1.RecordSandboxDependencyCacheRequestV1{Scope: unknownScope, Kind: runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_PYTHON, CacheKey: key, BundleRoot: root})
	requireContentCode(t, err, codes.InvalidArgument)
}

func TestLookupSandboxDependencyCacheFlows(t *testing.T) {
	reqScope := contentScope(refusalExecution, 1)
	key := bytes.Repeat([]byte{0x22}, 32)

	t.Run("unauthorized", func(t *testing.T) {
		server, fake, _, backend, _, ctx, _ := newDepCacheTestEnv(t)
		fake.lookupErr = ErrContentUnauthorized
		_, err := server.LookupSandboxDependencyCache(ctx, &runtimev1.LookupSandboxDependencyCacheRequestV1{Scope: reqScope, Kind: runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_PYTHON, CacheKey: key})
		requireContentCode(t, err, codes.PermissionDenied)
		require.Zero(t, backend.getCalls)
	})

	t.Run("miss_does_not_hit_object_store", func(t *testing.T) {
		server, _, _, backend, _, ctx, _ := newDepCacheTestEnv(t)
		resp, err := server.LookupSandboxDependencyCache(ctx, &runtimev1.LookupSandboxDependencyCacheRequestV1{Scope: reqScope, Kind: runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_PYTHON, CacheKey: key})
		require.NoError(t, err)
		require.False(t, resp.GetHit())
		require.Empty(t, resp.GetBundleRoot())
		require.Empty(t, resp.GetBundleJson())
		require.Zero(t, backend.getCalls)
	})

	t.Run("python_hit", func(t *testing.T) {
		server, fake, _, backend, scope, ctx, _ := newDepCacheTestEnv(t)
		bundle, total := putDepCachePythonFixture(t, backend, scope)
		fake.lookupHit = true
		fake.lookupEntry = SandboxDependencyCacheEntry{TenantID: "tenant-a", ProjectID: depCacheTestProject, Kind: SandboxDepCacheKindPython, BundleRoot: bundle.Digest(), BundleJSON: bundle.nativeBytes(), ContentBytes: total}
		resp, err := server.LookupSandboxDependencyCache(ctx, &runtimev1.LookupSandboxDependencyCacheRequestV1{Scope: reqScope, Kind: runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_PYTHON, CacheKey: key})
		require.NoError(t, err)
		require.True(t, resp.GetHit())
		require.Equal(t, bundle.Digest(), resp.GetBundleRoot())
		require.Equal(t, bundle.nativeBytes(), resp.GetBundleJson())
	})

	t.Run("native_hit", func(t *testing.T) {
		server, fake, _, backend, scope, ctx, _ := newDepCacheTestEnv(t)
		bundle, total := putDepCacheNativeFixture(t, backend, scope)
		fake.lookupHit = true
		fake.lookupEntry = SandboxDependencyCacheEntry{TenantID: "tenant-a", ProjectID: depCacheTestProject, Kind: SandboxDepCacheKindNative, BundleRoot: bundle.Digest(), BundleJSON: bundle.nativeBytes(), ContentBytes: total}
		resp, err := server.LookupSandboxDependencyCache(ctx, &runtimev1.LookupSandboxDependencyCacheRequestV1{Scope: reqScope, Kind: runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_NATIVE, CacheKey: key})
		require.NoError(t, err)
		require.True(t, resp.GetHit())
		require.Equal(t, bundle.Digest(), resp.GetBundleRoot())
		require.Equal(t, bundle.nativeBytes(), resp.GetBundleJson())
	})

	for name, missingErr := range map[string]error{"err_not_found": ErrNotFound, "err_content_not_found": ErrContentNotFound} {
		t.Run("stale_missing_"+name, func(t *testing.T) {
			server, fake, _, backend, scope, ctx, _ := newDepCacheTestEnv(t)
			bundle, total := putDepCachePythonFixture(t, backend, scope)
			backend.getErr = missingErr
			fake.lookupHit = true
			fake.lookupEntry = SandboxDependencyCacheEntry{TenantID: "tenant-a", ProjectID: depCacheTestProject, Kind: SandboxDepCacheKindPython, BundleRoot: bundle.Digest(), BundleJSON: bundle.nativeBytes(), ContentBytes: total}
			resp, err := server.LookupSandboxDependencyCache(ctx, &runtimev1.LookupSandboxDependencyCacheRequestV1{Scope: reqScope, Kind: runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_PYTHON, CacheKey: key})
			require.NoError(t, err)
			require.False(t, resp.GetHit())
			require.True(t, fake.marked.called)
			require.Equal(t, SandboxDepCacheKindPython, fake.marked.kind)
			require.Equal(t, key, fake.marked.cacheKey)
			require.Equal(t, bundle.Digest(), fake.marked.bundleRoot)
		})
	}

	t.Run("metadata_mismatch_fails_closed", func(t *testing.T) {
		server, fake, _, backend, scope, ctx, _ := newDepCacheTestEnv(t)
		bundle, total := putDepCachePythonFixture(t, backend, scope)
		fake.lookupHit = true
		fake.lookupEntry = SandboxDependencyCacheEntry{TenantID: "tenant-a", ProjectID: depCacheTestProject, Kind: SandboxDepCacheKindPython, BundleRoot: bundle.Digest(), BundleJSON: []byte(`{"tampered":true}`), ContentBytes: total}
		_, err := server.LookupSandboxDependencyCache(ctx, &runtimev1.LookupSandboxDependencyCacheRequestV1{Scope: reqScope, Kind: runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_PYTHON, CacheKey: key})
		requireContentCode(t, err, codes.Internal)
		require.False(t, fake.marked.called)
	})

	t.Run("corrupt_object_fails_closed", func(t *testing.T) {
		server, fake, _, backend, scope, ctx, _ := newDepCacheTestEnv(t)
		bundle, total := putDepCachePythonFixture(t, backend, scope)
		ref, err := sandboxRef(scope, bundle, bundle.metadataName())
		require.NoError(t, err)
		backend.objects[ref] = []byte("not-json")
		fake.lookupHit = true
		fake.lookupEntry = SandboxDependencyCacheEntry{TenantID: "tenant-a", ProjectID: depCacheTestProject, Kind: SandboxDepCacheKindPython, BundleRoot: bundle.Digest(), BundleJSON: bundle.nativeBytes(), ContentBytes: total}
		_, err = server.LookupSandboxDependencyCache(ctx, &runtimev1.LookupSandboxDependencyCacheRequestV1{Scope: reqScope, Kind: runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_PYTHON, CacheKey: key})
		requireContentCode(t, err, codes.Internal)
	})
}

func TestRecordSandboxDependencyCacheAuthorizesBeforeObjectRead(t *testing.T) {
	reqScope := contentScope(refusalExecution, 1)
	key := bytes.Repeat([]byte{0x33}, 32)

	t.Run("unauthorized_never_touches_object_store", func(t *testing.T) {
		server, fake, _, backend, scope, ctx, _ := newDepCacheTestEnv(t)
		bundle, _ := putDepCachePythonFixture(t, backend, scope)
		fake.resolveErr = ErrContentUnauthorized
		_, err := server.RecordSandboxDependencyCache(ctx, &runtimev1.RecordSandboxDependencyCacheRequestV1{Scope: reqScope, Kind: runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_PYTHON, CacheKey: key, BundleRoot: bundle.Digest()})
		requireContentCode(t, err, codes.PermissionDenied)
		require.Zero(t, backend.getCalls)
		require.Equal(t, []string{"resolve"}, fake.order)
	})

	t.Run("reads_committed_bundle_after_auth", func(t *testing.T) {
		server, fake, _, backend, scope, ctx, _ := newDepCacheTestEnv(t)
		bundle, expectedBytes := putDepCachePythonFixture(t, backend, scope)
		backend.onGet = func() {
			fake.mu.Lock()
			defer fake.mu.Unlock()
			fake.order = append(fake.order, "object_get")
		}
		resp, err := server.RecordSandboxDependencyCache(ctx, &runtimev1.RecordSandboxDependencyCacheRequestV1{Scope: reqScope, Kind: runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_PYTHON, CacheKey: key, BundleRoot: bundle.Digest()})
		require.NoError(t, err)
		require.True(t, resp.GetRecorded())
		require.Equal(t, []string{"resolve", "object_get", "record"}, fake.order)
		require.Equal(t, SandboxDepCacheKindPython, fake.recorded.kind)
		require.Equal(t, key, fake.recorded.cacheKey)
		require.Equal(t, bundle.Digest(), fake.recorded.bundleRoot)
		require.Equal(t, bundle.nativeBytes(), fake.recorded.bundleJSON)
		require.Equal(t, expectedBytes, fake.recorded.contentBytes)
		require.Equal(t, 24*time.Hour, fake.recorded.ttl)
	})

	t.Run("missing_bundle_returns_not_found", func(t *testing.T) {
		server, fake, _, _, _, ctx, _ := newDepCacheTestEnv(t)
		_, err := server.RecordSandboxDependencyCache(ctx, &runtimev1.RecordSandboxDependencyCacheRequestV1{Scope: reqScope, Kind: runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_PYTHON, CacheKey: key, BundleRoot: strings.Repeat("b", 64)})
		requireContentCode(t, err, codes.NotFound)
		require.Equal(t, []string{"resolve"}, fake.order)
	})

	t.Run("corrupt_bundle_returns_internal", func(t *testing.T) {
		server, fake, _, backend, scope, ctx, _ := newDepCacheTestEnv(t)
		bundle, _ := putDepCachePythonFixture(t, backend, scope)
		ref, err := sandboxRef(scope, bundle, bundle.metadataName())
		require.NoError(t, err)
		backend.objects[ref] = []byte("{corrupt")
		_, err = server.RecordSandboxDependencyCache(ctx, &runtimev1.RecordSandboxDependencyCacheRequestV1{Scope: reqScope, Kind: runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_PYTHON, CacheKey: key, BundleRoot: bundle.Digest()})
		requireContentCode(t, err, codes.Internal)
		require.Equal(t, []string{"resolve"}, fake.order)
	})

	t.Run("oversized_bundle_returns_recorded_false", func(t *testing.T) {
		server, fake, _, backend, scope, ctx, _ := newDepCacheTestEnv(t)
		// Construct a bundle whose recorded file plus metadata exceeds
		// sandboxDepCacheMaxContentBytes (136 MiB + 128 KiB = 142737408).
		record := sandboxBundleRecord{
			sandboxBundleContent: sandboxBundleContent{
				Revision:     1,
				Runtime:      sandboxSkillWheelsRuntime,
				Requirements: []string{"pkg==1.0"},
				Files: []sandboxBundleFile{
					{Name: sandboxBundleLock, Bytes: 4 * 1024 * 1024, SHA256: strings.Repeat("1", 64)},
					{Name: sandboxSkillWheelsTar, Bytes: 128 * 1024 * 1024, SHA256: strings.Repeat("2", 64)},
				},
			},
		}
		native, root := sandboxTestRecord(t, record)
		bundle, err := ParsePythonSandboxBundle(native, root)
		require.NoError(t, err)
		// Confirm a max-sized skill-wheels bundle (132 MiB + metadata) is now allowed.
		ref, err := sandboxRef(scope, bundle, bundle.metadataName())
		require.NoError(t, err)
		backend.objects[ref] = bundle.nativeBytes()
		resp, err := server.RecordSandboxDependencyCache(ctx, &runtimev1.RecordSandboxDependencyCacheRequestV1{Scope: reqScope, Kind: runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_PYTHON, CacheKey: key, BundleRoot: root})
		require.NoError(t, err)
		require.True(t, resp.GetRecorded())
		require.Equal(t, int64(132*1024*1024+len(bundle.nativeBytes())), fake.recorded.contentBytes)

		// Now craft a native metadata payload where files + metadata exceed 142737408 bytes.
		oversized := sandboxBundleRecord{
			sandboxBundleContent: sandboxBundleContent{
				Revision:     1,
				Runtime:      sandboxSkillWheelsRuntime,
				Requirements: []string{"pkg==1.0"},
				Files: []sandboxBundleFile{
					{Name: sandboxBundleLock, Bytes: 10 * 1024 * 1024, SHA256: strings.Repeat("1", 64)},
					{Name: sandboxSkillWheelsTar, Bytes: 128 * 1024 * 1024, SHA256: strings.Repeat("2", 64)},
				},
			},
		}
		// Exceeds ParsePythonSandboxBundle's 132 MiB limit too, which fails closed with Internal.
		overNative, overRoot := sandboxTestRecord(t, oversized)
		overBundle := &PythonSandboxBundle{record: oversized, native: overNative}
		overRef, err := NewPlatformObjectRef(sandboxBundleBucket, scope.key+"/"+overRoot+"/"+overBundle.metadataName())
		require.NoError(t, err)
		backend.objects[overRef] = overNative
		_, err = server.RecordSandboxDependencyCache(ctx, &runtimev1.RecordSandboxDependencyCacheRequestV1{Scope: reqScope, Kind: runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_PYTHON, CacheKey: key, BundleRoot: overRoot})
		requireContentCode(t, err, codes.Internal)
	})
}

func TestDeleteBundleOrderAndErrors(t *testing.T) {
	ctx := context.Background()
	_, _, bundleStore, backend, scope, _, _ := newDepCacheTestEnv(t)
	bundle, _ := putDepCachePythonFixture(t, backend, scope)

	require.NoError(t, bundleStore.DeleteBundle(ctx, scope, runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_PYTHON, bundle.Digest()))
	require.Len(t, backend.deleteOrder, 1+len(bundle.recordedFiles()))
	require.True(t, strings.HasSuffix(backend.deleteOrder[len(backend.deleteOrder)-1], "/"+bundle.metadataName()), "metadata must be deleted last, got %v", backend.deleteOrder)
	require.Len(t, backend.objects, 0)

	// Already deleted -> idempotent nil.
	require.NoError(t, bundleStore.DeleteBundle(ctx, scope, runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_PYTHON, bundle.Digest()))

	// Transient error on file #2 leaves metadata intact so a retry deletes both file #2 and metadata cleanly.
	bundle2, _ := putDepCacheNativeFixture(t, backend, scope)
	metaRef, err := sandboxRef(scope, bundle2, bundle2.metadataName())
	require.NoError(t, err)
	file2Ref, err := sandboxRef(scope, bundle2, bundle2.recordedFiles()[1].Name)
	require.NoError(t, err)
	sentinel := errors.New("storage down")
	backend.deleteOrder = nil
	backend.deleteErrs = map[ObjectRef]error{file2Ref: sentinel}
	require.ErrorIs(t, bundleStore.DeleteBundle(ctx, scope, runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_NATIVE, bundle2.Digest()), sentinel)
	require.Contains(t, backend.objects, metaRef, "metadata must remain intact when any file delete fails")
	require.Contains(t, backend.objects, file2Ref)
	require.Len(t, backend.objects, 2)

	// Retry clears file #2 and metadata with zero orphans.
	backend.deleteOrder = nil
	backend.deleteErrs = nil
	require.NoError(t, bundleStore.DeleteBundle(ctx, scope, runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_NATIVE, bundle2.Digest()))
	require.True(t, strings.HasSuffix(backend.deleteOrder[len(backend.deleteOrder)-1], "/"+bundle2.metadataName()), "metadata must be deleted last on retry, got %v", backend.deleteOrder)
	require.Empty(t, backend.objects)

	// Metadata delete error leaves metadata for retry after all file deletes succeeded.
	bundle3, _ := putDepCacheNativeFixture(t, backend, scope)
	metaRef3, err := sandboxRef(scope, bundle3, bundle3.metadataName())
	require.NoError(t, err)
	backend.deleteErrs = map[ObjectRef]error{metaRef3: sentinel}
	require.ErrorIs(t, bundleStore.DeleteBundle(ctx, scope, runtimev1.SandboxBundleKindV1_SANDBOX_BUNDLE_KIND_V1_NATIVE, bundle3.Digest()), sentinel)
	require.Contains(t, backend.objects, metaRef3)
	require.Len(t, backend.objects, 1)
}

type depCacheFakeEvictor struct {
	claims    []SandboxDependencyCacheGCClaim
	completed []SandboxDependencyCacheGCClaim
	claimErr  error
	expireErr error
}

func (e *depCacheFakeEvictor) ExpireDue(_ context.Context, _ int) (int64, error) {
	return 0, e.expireErr
}

func (e *depCacheFakeEvictor) ClaimGarbage(_ context.Context, _ string, _ int) (int64, []SandboxDependencyCacheGCClaim, error) {
	return 0, e.claims, e.claimErr
}

func (e *depCacheFakeEvictor) CompleteGarbage(_ context.Context, claim SandboxDependencyCacheGCClaim) error {
	e.completed = append(e.completed, claim)
	return nil
}

func TestSweepSandboxDependencyCacheSkipsCompleteOnDeleteError(t *testing.T) {
	ctx := context.Background()
	_, _, bundleStore, backend, scope, _, _ := newDepCacheTestEnv(t)
	bundle, _ := putDepCachePythonFixture(t, backend, scope)
	fileRef, err := sandboxRef(scope, bundle, bundle.recordedFiles()[0].Name)
	require.NoError(t, err)
	metaRef, err := sandboxRef(scope, bundle, bundle.metadataName())
	require.NoError(t, err)
	sentinel := errors.New("delete failed")
	backend.deleteErrs = map[ObjectRef]error{fileRef: sentinel}
	evictor := &depCacheFakeEvictor{
		claims: []SandboxDependencyCacheGCClaim{{
			TenantID:      "tenant-a",
			ProjectID:     depCacheTestProject,
			Kind:          SandboxDepCacheKindPython,
			CacheKey:      bytes.Repeat([]byte{0x99}, 32),
			BundleRoot:    bundle.Digest(),
			EvictionOwner: "gc-1",
			EvictionEpoch: 2,
		}},
	}
	err = bundleStore.SweepSandboxDependencyCache(ctx, evictor, "gc-1", 10)
	require.ErrorIs(t, err, sentinel)
	require.Empty(t, evictor.completed)
	require.Contains(t, backend.objects, metaRef)

	backend.deleteErrs = nil
	require.NoError(t, bundleStore.SweepSandboxDependencyCache(ctx, evictor, "gc-1", 10))
	require.Len(t, evictor.completed, 1)
	require.Empty(t, backend.objects)
}
