package repos

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	recoveryapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/noderecovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"
)

func TestSandboxDepCacheConfigValidation(t *testing.T) {
	cfg, err := normalizeSandboxDepCacheConfig(SandboxDependencyCacheConfig{})
	require.NoError(t, err)
	require.Equal(t, DefaultSandboxDepCacheMaxEntries, cfg.MaxEntries)
	require.Equal(t, DefaultSandboxDepCacheMaxBytes, cfg.MaxBytes)
	require.Equal(t, DefaultSandboxDepCacheTTL, cfg.TTL)
	require.Equal(t, DefaultSandboxDepCacheGrace, cfg.Grace)
	require.Equal(t, DefaultSandboxDepCacheGCBatch, cfg.GCBatch)

	for name, bad := range map[string]SandboxDependencyCacheConfig{
		"negative_entries": {MaxEntries: -1},
		"huge_entries":     {MaxEntries: 10001},
		"negative_bytes":   {MaxBytes: -1},
		"huge_bytes":       {MaxBytes: (1 << 40) + 1},
		"short_ttl":        {TTL: 500 * time.Millisecond},
		"long_ttl":         {TTL: 31 * 24 * time.Hour},
		"negative_grace":   {Grace: -time.Second},
		"long_grace":       {Grace: 25 * time.Hour},
		"negative_batch":   {GCBatch: -1},
		"huge_batch":       {GCBatch: 65},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := normalizeSandboxDepCacheConfig(bad)
			require.ErrorIs(t, err, storage.ErrContentRejected)
		})
	}

	_, err = NewSandboxDependencyCacheRepository(nil, SandboxDependencyCacheConfig{})
	require.Error(t, err)
}

func TestSandboxDepCacheInputBounds(t *testing.T) {
	repo := &SandboxDependencyCacheRepository{
		cfg: SandboxDependencyCacheConfig{
			MaxEntries: 4,
			MaxBytes:   1024,
			TTL:        time.Hour,
			Grace:      time.Minute,
			GCBatch:    16,
		},
	}
	ctx := context.Background()
	claim := storage.ContentClaim{}
	key := bytes.Repeat([]byte{0x11}, 32)
	root := strings.Repeat("a", 64)

	_, _, err := repo.Lookup(ctx, claim, "cargo", key)
	require.ErrorIs(t, err, storage.ErrContentRejected)
	_, _, err = repo.Lookup(ctx, claim, storage.SandboxDepCacheKindPython, key[:31])
	require.ErrorIs(t, err, storage.ErrContentRejected)

	require.ErrorIs(t, repo.MarkStaleMissing(ctx, claim, "python", key, strings.Repeat("A", 64)), storage.ErrContentRejected)

	_, err = repo.Record(ctx, claim, "python", key, root, []byte("{}"), 10, 500*time.Millisecond)
	require.ErrorIs(t, err, storage.ErrContentRejected)
	_, err = repo.Record(ctx, claim, "python", key, root, []byte("{}"), 10, 31*24*time.Hour)
	require.ErrorIs(t, err, storage.ErrContentRejected)

	// Size/payload bounds return (false, nil) before opening any DB tx.
	for name, tc := range map[string]struct {
		json  []byte
		bytes int64
	}{
		"zero_bytes":    {[]byte("{}"), 0},
		"over_max":      {[]byte("{}"), 1025},
		"empty_json":    {nil, 10},
		"oversize_json": {bytes.Repeat([]byte("x"), sandboxDepCacheMaxJSONBytes+1), 10},
	} {
		t.Run(name, func(t *testing.T) {
			ok, err := repo.Record(ctx, claim, "python", key, root, tc.json, tc.bytes, time.Hour)
			require.NoError(t, err)
			require.False(t, ok)
		})
	}

	_, err = repo.ExpireDue(ctx, 0)
	require.ErrorIs(t, err, storage.ErrContentRejected)
	_, err = repo.ExpireDue(ctx, 65)
	require.ErrorIs(t, err, storage.ErrContentRejected)
	_, _, err = repo.ClaimGarbage(ctx, "", 10)
	require.ErrorIs(t, err, storage.ErrContentRejected)
	_, _, err = repo.ClaimGarbage(ctx, "bad\nowner", 10)
	require.ErrorIs(t, err, storage.ErrContentRejected)
	_, _, err = repo.ClaimGarbage(ctx, "owner", 65)
	require.ErrorIs(t, err, storage.ErrContentRejected)
	require.ErrorIs(t, repo.CompleteGarbage(ctx, storage.SandboxDependencyCacheGCClaim{}), storage.ErrContentRejected)
	for _, badOwner := range []string{"bad\rowner", "bad\nowner", "bad\x00owner"} {
		require.ErrorIs(t, repo.CompleteGarbage(ctx, storage.SandboxDependencyCacheGCClaim{
			TenantID:      depCacheTestProject.String(),
			ProjectID:     depCacheTestProject,
			Kind:          storage.SandboxDepCacheKindPython,
			CacheKey:      key,
			EvictionOwner: badOwner,
			EvictionEpoch: 1,
		}), storage.ErrContentRejected)
	}
}

// depCacheTestProject is the project that the stub of the live claim returns.
var depCacheTestProject = objectids.ProjectIDFromTestNumber(7)

type depCacheRow struct {
	scan func(dest ...any) error
}

func (r depCacheRow) Scan(dest ...any) error { return r.scan(dest...) }

type depCacheExecStub struct {
	queries int
	err     error
	fence   []byte
	mode    string
	input   []byte
	digest  []byte
	extra   func(sql string, dest ...any) error
	// project and projection replace the project the stub returns for the claim.
	project, projection *objectids.ProjectID
}

func (s *depCacheExecStub) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (s *depCacheExecStub) Query(context.Context, string, ...any) (sqlRows, error) {
	return nil, errors.New("unexpected query")
}

func (s *depCacheExecStub) QueryRow(_ context.Context, sql string, _ ...any) sqlRow {
	if s.err != nil {
		return depCacheRow{scan: func(...any) error { return s.err }}
	}
	if strings.Contains(sql, "FROM elitea_runtime.execution_jobs j") {
		s.queries++
		return depCacheRow{scan: func(dest ...any) error {
			*dest[0].(*string) = depCacheTestProject.String()
			*dest[1].(*objectids.ProjectID) = depCacheTestProject
			*dest[2].(*objectids.ProjectID) = depCacheTestProject
			if s.project != nil {
				*dest[1].(*objectids.ProjectID) = *s.project
			}
			if s.projection != nil {
				*dest[2].(*objectids.ProjectID) = *s.projection
			}
			*dest[3].(*string) = objectids.UserIDFromTestNumber(11).String()
			*dest[4].(*string) = "resp-1"
			*dest[5].(*string) = "bundle-1"
			*dest[6].(*string) = "spiffe://elitea.test/worker/native"
			*dest[7].(*uint64) = 1
			*dest[8].(*uint64) = 1
			*dest[9].(*string) = s.mode
			*dest[10].(*[]byte) = s.fence
			*dest[11].(*[]byte) = s.input
			*dest[12].(*[]byte) = s.digest
			return nil
		}}
	}
	return depCacheRow{scan: func(dest ...any) error {
		if s.extra != nil {
			return s.extra(sql, dest...)
		}
		return pgx.ErrNoRows
	}}
}

func TestSandboxDepCacheLockAccessChecks(t *testing.T) {
	peerURI, err := url.Parse("spiffe://elitea.test/worker/native")
	require.NoError(t, err)
	cert := &x509.Certificate{URIs: []*url.URL{peerURI}}
	fence := bytes.Repeat([]byte{0x55}, 32)
	input := []byte(`{"req":1}`)
	inputDigest := sha256.Sum256(input)
	claim := storage.ContentClaim{
		PeerCertificate: cert,
		ExecutionID:     "0123456789abcdef0123456789abcdef",
		Generation:      1,
		ClaimID:         "23456789abcdef0123456789abcdef01",
		FenceToken:      fence,
	}
	allowPerm := func(context.Context, sqlExecutor, recoveryapp.Selector, string) error { return nil }
	repo := &SandboxDependencyCacheRepository{permissions: allowPerm}
	ctx := context.Background()

	// Happy path re-evaluates SQL twice.
	stub := &depCacheExecStub{fence: fence, mode: "NONE", input: input, digest: inputDigest[:]}
	tenant, project, err := repo.lockAccess(ctx, stub, claim)
	require.NoError(t, err)
	require.Equal(t, depCacheTestProject.String(), tenant)
	require.Equal(t, depCacheTestProject, project)
	require.Equal(t, 2, stub.queries)

	// The nil GUID is no project, and the project of the resource and of the
	// projection must be the same one.
	nilGUID := objectids.ProjectID{}
	other := objectids.ProjectIDFromTestNumber(8)
	for name, bad := range map[string]*depCacheExecStub{
		"nil project":        {fence: fence, mode: "NONE", input: input, digest: inputDigest[:], project: &nilGUID},
		"nil projection":     {fence: fence, mode: "NONE", input: input, digest: inputDigest[:], projection: &nilGUID},
		"projection differs": {fence: fence, mode: "NONE", input: input, digest: inputDigest[:], projection: &other},
	} {
		_, _, err = repo.lockAccess(ctx, bad, claim)
		require.ErrorIs(t, err, storage.ErrContentUnauthorized, name)
	}

	// Mismatched fence token -> Unauthorized.
	badFence := &depCacheExecStub{fence: bytes.Repeat([]byte{0x66}, 32), mode: "NONE", input: input, digest: inputDigest[:]}
	_, _, err = repo.lockAccess(ctx, badFence, claim)
	require.ErrorIs(t, err, storage.ErrContentUnauthorized)

	// Mismatched input digest -> Unauthorized.
	badDigest := &depCacheExecStub{fence: fence, mode: "NONE", input: input, digest: bytes.Repeat([]byte{0x77}, 32)}
	_, _, err = repo.lockAccess(ctx, badDigest, claim)
	require.ErrorIs(t, err, storage.ErrContentUnauthorized)

	// DB error is preserved (not masked as Unauthorized).
	dbDown := errors.New("connection reset")
	_, _, err = repo.lockAccess(ctx, &depCacheExecStub{err: dbDown}, claim)
	require.ErrorIs(t, err, dbDown)
	require.NotErrorIs(t, err, storage.ErrContentUnauthorized)

	// Permission denied -> Unauthorized.
	denyRepo := &SandboxDependencyCacheRepository{
		permissions: func(context.Context, sqlExecutor, recoveryapp.Selector, string) error {
			return recoveryapp.ErrNotAllowed
		},
	}
	_, _, err = denyRepo.lockAccess(ctx, &depCacheExecStub{fence: fence, mode: "NONE", input: input, digest: inputDigest[:]}, claim)
	require.ErrorIs(t, err, storage.ErrContentUnauthorized)

	// NODE_RECOVERY requires latest RESUMED status.
	nrStub := &depCacheExecStub{
		fence: fence, mode: "NODE_RECOVERY", input: input, digest: inputDigest[:],
		extra: func(_ string, dest ...any) error { *dest[0].(*bool) = false; return nil },
	}
	_, _, err = repo.lockAccess(ctx, nrStub, claim)
	require.ErrorIs(t, err, storage.ErrContentUnauthorized)

	// Missing peer certificate -> Unauthorized.
	noCert := claim
	noCert.PeerCertificate = nil
	_, _, err = repo.lockAccess(ctx, stub, noCert)
	require.ErrorIs(t, err, storage.ErrContentUnauthorized)
}
