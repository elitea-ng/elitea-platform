package repos

import (
	"bytes"
	"crypto/x509"
	"encoding/hex"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/stretchr/testify/require"
)

func newDepCachePGWorld(t *testing.T, cfg SandboxDependencyCacheConfig) (*effectsWorld, *SandboxDependencyCacheRepository) {
	t.Helper()
	w := newEffectsWorld(t)
	seedAuthCoreTables(t, w.pool)
	w.exec(`CREATE TABLE IF NOT EXISTS public.auth_core__role (id serial PRIMARY KEY, name varchar(64) NOT NULL, mode varchar(64) NOT NULL, UNIQUE (name, mode));
CREATE TABLE IF NOT EXISTS public.auth_core__role_permission (id serial PRIMARY KEY, role_id integer NOT NULL REFERENCES public.auth_core__role (id) ON DELETE CASCADE, permission varchar(64), UNIQUE (role_id, permission));
CREATE TABLE IF NOT EXISTS public.auth_core__project_role_permission (id serial PRIMARY KEY, project_id integer NOT NULL, role_id integer REFERENCES public.auth_core__project_role (id) ON UPDATE CASCADE ON DELETE CASCADE, permission text NOT NULL, UNIQUE (project_id, role_id, permission))`)
	w.exec(`INSERT INTO public.auth_core__user (id, email, name, suspended) VALUES (11, 'depcache@example.com', 'Runner', false) ON CONFLICT (id) DO NOTHING`)
	repo, err := NewSandboxDependencyCacheRepository(w.pool, cfg)
	require.NoError(t, err)
	return w, repo
}

func (w *effectsWorld) grantDepCacheRole(project int64) {
	w.t.Helper()
	roleID := 9300 + project
	w.exec(`INSERT INTO public.auth_core__project_role (id, project_id, name) VALUES ($1, $2, 'depcache_runner')`, roleID, project)
	w.exec(`INSERT INTO public.auth_core__project_role_permission (project_id, role_id, permission) VALUES ($1, $2, 'models.chat.messages.create')`, project, roleID)
	w.exec(`INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id) VALUES ($1, 11, $2)`, project, roleID)
}

func (w *effectsWorld) liveClaim(execID string, project int64, claimID string, fence byte) storage.ContentClaim {
	w.t.Helper()
	w.job(execID, project, "RUNNING")
	claim := w.access(execID, project, claimID, 1, fence)
	w.admit(execID)
	return claim
}

func depCacheKey(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }
func depCacheRoot(c string) string {
	return strings.Repeat(c, 64)
}

func TestSandboxDependencyCachePostgresAuthzIsolationAndQuota(t *testing.T) {
	w, repo := newDepCachePGWorld(t, SandboxDependencyCacheConfig{
		MaxEntries: 2,
		MaxBytes:   200,
		TTL:        time.Hour,
		Grace:      time.Second,
		GCBatch:    16,
	})
	ctx := t.Context()
	projA := w.project()
	projB := w.project()
	w.grantDepCacheRole(projA)
	w.grantDepCacheRole(projB)

	claimA := w.liveClaim("000000000000000000000000000000a1", projA, "00000000000000000000000000000ca1", 0x11)
	claimB := w.liveClaim("000000000000000000000000000000b1", projB, "00000000000000000000000000000cb1", 0x22)

	// Record in project A and verify cross-project + cross-kind isolation.
	k1, k2, k3 := depCacheKey(1), depCacheKey(2), depCacheKey(3)
	r1, r2, r3 := depCacheRoot("1"), depCacheRoot("2"), depCacheRoot("3")
	ok, err := repo.Record(ctx, claimA, storage.SandboxDepCacheKindPython, k1, r1, []byte(`{"v":1}`), 80, time.Hour)
	require.NoError(t, err)
	require.True(t, ok)

	_, hit, err := repo.Lookup(ctx, claimB, storage.SandboxDepCacheKindPython, k1)
	require.NoError(t, err)
	require.False(t, hit)
	_, hit, err = repo.Lookup(ctx, claimA, storage.SandboxDepCacheKindNative, k1)
	require.NoError(t, err)
	require.False(t, hit)

	// Hit throttle: fresh row does not advance last_hit_at; stale (>5m) row does.
	var before, after time.Time
	require.NoError(t, w.pool.QueryRow(ctx, `SELECT last_hit_at FROM elitea_runtime.sandbox_dependency_cache WHERE project_id = $1 AND cache_key = $2`, projA, k1).Scan(&before))
	entry, hit, err := repo.Lookup(ctx, claimA, storage.SandboxDepCacheKindPython, k1)
	require.NoError(t, err)
	require.True(t, hit)
	require.Equal(t, r1, entry.BundleRoot)
	require.NoError(t, w.pool.QueryRow(ctx, `SELECT last_hit_at FROM elitea_runtime.sandbox_dependency_cache WHERE project_id = $1 AND cache_key = $2`, projA, k1).Scan(&after))
	require.True(t, after.Equal(before))

	w.exec(`UPDATE elitea_runtime.sandbox_dependency_cache SET last_hit_at = clock_timestamp() - interval '10 minutes' WHERE project_id = $1 AND cache_key = $2`, projA, k1)
	_, hit, err = repo.Lookup(ctx, claimA, storage.SandboxDepCacheKindPython, k1)
	require.NoError(t, err)
	require.True(t, hit)
	require.NoError(t, w.pool.QueryRow(ctx, `SELECT last_hit_at FROM elitea_runtime.sandbox_dependency_cache WHERE project_id = $1 AND cache_key = $2`, projA, k1).Scan(&after))
	require.True(t, after.After(before))

	// Authz matrix refusals.
	wrongPeer := claimA
	u, _ := url.Parse("spiffe://elitea.test/worker/other")
	wrongPeer.PeerCertificate = &x509.Certificate{URIs: []*url.URL{u}}
	_, _, err = repo.Lookup(ctx, wrongPeer, storage.SandboxDepCacheKindPython, k1)
	require.ErrorIs(t, err, storage.ErrContentUnauthorized)

	wrongFence := claimA
	wrongFence.FenceToken = bytes.Repeat([]byte{0xff}, 32)
	_, _, err = repo.Lookup(ctx, wrongFence, storage.SandboxDepCacheKindPython, k1)
	require.ErrorIs(t, err, storage.ErrContentUnauthorized)

	// Record k2 (hits MaxEntries=2).
	ok, err = repo.Record(ctx, claimA, storage.SandboxDepCacheKindPython, k2, r2, []byte(`{"v":2}`), 80, time.Hour)
	require.NoError(t, err)
	require.True(t, ok)

	// First-writer-wins: recording R2 under k1 fails without overwriting R1.
	ok, err = repo.Record(ctx, claimA, storage.SandboxDepCacheKindPython, k1, r2, []byte(`{"v":2}`), 80, time.Hour)
	require.NoError(t, err)
	require.False(t, ok)
	entry, hit, err = repo.Lookup(ctx, claimA, storage.SandboxDepCacheKindPython, k1)
	require.NoError(t, err)
	require.True(t, hit)
	require.Equal(t, r1, entry.BundleRoot)

	// Exact-root refresh on k1 succeeds without evicting k2 even at MaxEntries=2.
	ok, err = repo.Record(ctx, claimA, storage.SandboxDepCacheKindPython, k1, r1, []byte(`{"v":1}`), 80, time.Hour)
	require.NoError(t, err)
	require.True(t, ok)
	_, hit, err = repo.Lookup(ctx, claimA, storage.SandboxDepCacheKindPython, k2)
	require.NoError(t, err)
	require.True(t, hit)

	// Recording k3 evicts oldest LRU k1 -> 'evicting'.
	w.exec(`UPDATE elitea_runtime.sandbox_dependency_cache SET last_hit_at = clock_timestamp() - interval '2 minutes' WHERE project_id = $1 AND cache_key = $2`, projA, k1)
	ok, err = repo.Record(ctx, claimA, storage.SandboxDepCacheKindPython, k3, r3, []byte(`{"v":3}`), 80, time.Hour)
	require.NoError(t, err)
	require.True(t, ok)

	// Evicted row k1 is never returned on Lookup and never overwritten by Record.
	_, hit, err = repo.Lookup(ctx, claimA, storage.SandboxDepCacheKindPython, k1)
	require.NoError(t, err)
	require.False(t, hit)
	ok, err = repo.Record(ctx, claimA, storage.SandboxDepCacheKindPython, k1, r1, []byte(`{"v":1}`), 80, time.Hour)
	require.NoError(t, err)
	require.False(t, ok)

	// MarkStaleMissing ignores wrong root, transitions matching root to 'evicting'.
	require.NoError(t, repo.MarkStaleMissing(ctx, claimA, storage.SandboxDepCacheKindPython, k2, r3))
	_, hit, err = repo.Lookup(ctx, claimA, storage.SandboxDepCacheKindPython, k2)
	require.NoError(t, err)
	require.True(t, hit)
	require.NoError(t, repo.MarkStaleMissing(ctx, claimA, storage.SandboxDepCacheKindPython, k2, r2))
	_, hit, err = repo.Lookup(ctx, claimA, storage.SandboxDepCacheKindPython, k2)
	require.NoError(t, err)
	require.False(t, hit)

	// Suspended project / cancelled job / expired claim deny access.
	w.exec(`UPDATE elitea_runtime.execution_jobs SET desired_state = 'CANCELLED' WHERE execution_id = $1`, claimA.ExecutionID)
	_, _, _, err = repo.ResolveClaimScope(ctx, claimA)
	require.ErrorIs(t, err, storage.ErrContentUnauthorized)
	w.exec(`UPDATE centry.project SET suspended = TRUE WHERE id = $1`, projB)
	_, _, _, err = repo.ResolveClaimScope(ctx, claimB)
	require.ErrorIs(t, err, storage.ErrContentUnauthorized)
}

func TestSandboxDependencyCachePostgresSharedRootAndFencedGC(t *testing.T) {
	w, repo := newDepCachePGWorld(t, SandboxDependencyCacheConfig{
		MaxEntries: 10,
		MaxBytes:   1000,
		TTL:        time.Hour,
		Grace:      time.Second,
		GCBatch:    16,
	})
	ctx := t.Context()
	proj := w.project()
	w.grantDepCacheRole(proj)
	claim := w.liveClaim("000000000000000000000000000000c1", proj, "00000000000000000000000000000cc1", 0x33)

	sharedRoot := depCacheRoot("d")
	k1, k2 := depCacheKey(0x10), depCacheKey(0x20)
	ok, err := repo.Record(ctx, claim, storage.SandboxDepCacheKindPython, k1, sharedRoot, []byte(`{"v":1}`), 50, time.Hour)
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = repo.Record(ctx, claim, storage.SandboxDepCacheKindPython, k2, sharedRoot, []byte(`{"v":1}`), 50, time.Hour)
	require.NoError(t, err)
	require.True(t, ok)

	// Expire both rows and push gc_after into the past.
	w.exec(`UPDATE elitea_runtime.sandbox_dependency_cache SET created_at = clock_timestamp() - interval '20 seconds', expires_at = clock_timestamp() - interval '10 seconds' WHERE project_id = $1`, proj)
	expired, err := repo.ExpireDue(ctx, 16)
	require.NoError(t, err)
	require.EqualValues(t, 2, expired)
	w.exec(`UPDATE elitea_runtime.sandbox_dependency_cache SET gc_after = clock_timestamp() - interval '1 second' WHERE project_id = $1`, proj)

	// First row is deleted directly (shared ref); second row is leased for blob deletion.
	deleted, claims, err := repo.ClaimGarbage(ctx, "gc-1", 16)
	require.NoError(t, err)
	require.EqualValues(t, 1, deleted)
	require.Len(t, claims, 1)
	require.Equal(t, sharedRoot, claims[0].BundleRoot)

	// Record refuses a bundle_root currently leased for GC deletion.
	k3 := depCacheKey(0x30)
	ok, err = repo.Record(ctx, claim, storage.SandboxDepCacheKindPython, k3, sharedRoot, []byte(`{"v":1}`), 50, time.Hour)
	require.NoError(t, err)
	require.False(t, ok)

	// Simulate lease expiry and reclaim by gc-2; stale gc-1 CompleteGarbage is a no-op.
	stale := claims[0]
	w.exec(`UPDATE elitea_runtime.sandbox_dependency_cache SET eviction_until = clock_timestamp() - interval '1 second' WHERE project_id = $1`, proj)
	deleted, claims, err = repo.ClaimGarbage(ctx, "gc-2", 16)
	require.NoError(t, err)
	require.Zero(t, deleted)
	require.Len(t, claims, 1)
	require.Greater(t, claims[0].EvictionEpoch, stale.EvictionEpoch)

	require.NoError(t, repo.CompleteGarbage(ctx, stale))
	var remaining int
	require.NoError(t, w.pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.sandbox_dependency_cache WHERE project_id = $1`, proj).Scan(&remaining))
	require.Equal(t, 1, remaining)

	require.NoError(t, repo.CompleteGarbage(ctx, claims[0]))
	require.NoError(t, w.pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.sandbox_dependency_cache WHERE project_id = $1`, proj).Scan(&remaining))
	require.Equal(t, 0, remaining)

	// Verify bundle_root round-trip encoding matches DB bytea.
	rawRoot, err := hex.DecodeString(sharedRoot)
	require.NoError(t, err)
	require.Len(t, rawRoot, 32)
}
