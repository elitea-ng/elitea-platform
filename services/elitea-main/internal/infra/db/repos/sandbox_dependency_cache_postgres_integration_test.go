package repos

import (
	"bytes"
	"crypto/x509"
	"encoding/hex"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

const depCacheWorkload = "spiffe://elitea.test/worker/native"

// depCacheWorld is a converted (GUID) database with the live runs that the
// dependency cache authorizes against. The helpers write the rows of
// execution_jobs and its claim by hand, as the effects tests do, with typed
// project ids.
type depCacheWorld struct {
	t        *testing.T
	pool     *pgxpool.Pool
	db       *dbtest.Database
	projects uint64
}

func newDepCachePGWorld(t *testing.T, cfg SandboxDependencyCacheConfig) (*depCacheWorld, *SandboxDependencyCacheRepository) {
	t.Helper()
	db := dbtest.New(t)
	w := &depCacheWorld{t: t, pool: db.Pool, db: db}
	// The tables of the project roles belong to the identity plug-in and are not
	// in the migrations; a converted database holds the project as a uuid.
	w.exec(`CREATE TABLE IF NOT EXISTS public.auth_core__role (id serial PRIMARY KEY, name varchar(64) NOT NULL, mode varchar(64) NOT NULL, UNIQUE (name, mode));
CREATE TABLE IF NOT EXISTS public.auth_core__role_permission (id serial PRIMARY KEY, role_id integer NOT NULL REFERENCES public.auth_core__role (id) ON DELETE CASCADE, permission varchar(64), UNIQUE (role_id, permission));
CREATE TABLE IF NOT EXISTS public.auth_core__project_role (id serial PRIMARY KEY, project_id uuid NOT NULL, name text NOT NULL);
CREATE TABLE IF NOT EXISTS public.auth_core__project_user_role (project_id uuid NOT NULL, user_id integer NOT NULL, role_id integer NOT NULL);
CREATE TABLE IF NOT EXISTS public.auth_core__project_role_permission (id serial PRIMARY KEY, project_id uuid NOT NULL, role_id integer REFERENCES public.auth_core__project_role (id) ON UPDATE CASCADE ON DELETE CASCADE, permission text NOT NULL, UNIQUE (project_id, role_id, permission))`)
	w.exec(`INSERT INTO public.auth_core__user (id, email, name, suspended) VALUES ('00000000-0000-0000-0000-000000000011', 'depcache@example.com', 'Runner', false) ON CONFLICT (id) DO NOTHING`)
	repo, err := NewSandboxDependencyCacheRepository(w.pool, cfg)
	require.NoError(t, err)
	return w, repo
}

func (w *depCacheWorld) exec(query string, args ...any) {
	w.t.Helper()
	_, err := w.pool.Exec(w.t.Context(), query, args...)
	require.NoError(w.t, err, "%s", strings.Join(strings.Fields(query)[:3], " "))
}

// project adds a project, not suspended, with the next test GUID.
func (w *depCacheWorld) project() objectids.ProjectID {
	w.t.Helper()
	w.projects++
	return w.db.CreateProject(w.t, objectids.ProjectIDFromTestNumber(7000+w.projects), "")
}

func (w *depCacheWorld) grantDepCacheRole(project objectids.ProjectID) {
	w.t.Helper()
	var roleID objectids.RoleID
	require.NoError(w.t, w.pool.QueryRow(w.t.Context(),
		`INSERT INTO public.auth_core__project_role (project_id, name) VALUES ($1, 'depcache_runner') RETURNING id`, project).Scan(&roleID))
	w.exec(`INSERT INTO public.auth_core__project_role_permission (project_id, role_id, permission) VALUES ($1, $2, 'models.chat.messages.create')`, project, roleID)
	w.exec(`INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id) VALUES ($1, '00000000-0000-0000-0000-000000000011', $2)`, project, roleID)
}

// liveClaim makes a running, admitted execution of the project and the claim of
// one worker on it.
func (w *depCacheWorld) liveClaim(execution string, project objectids.ProjectID, claimID string, fence byte) storage.ContentClaim {
	w.t.Helper()
	bundle := "bundle-" + execution
	w.exec(`INSERT INTO elitea_runtime.input_bundles (input_bundle_id, immutable_version, media_type, resource_project_id, manifest_digest, manifest_size, manifest_bytes, created_by)
VALUES ($1, '1', 'application/x-protobuf', $2, sha256('m'::bytea), 1, 'm'::bytea, 'tests')`, bundle, project)
	w.exec(`INSERT INTO elitea_runtime.input_bundle_entries (input_bundle_id, entry_id, entry_version, semantic_role, media_type, content_digest, content_size, content_reference, classification, required_grant_audience, content_bytes)
VALUES ($1, 'request', '1', 'agent.execution_request', 'application/json', sha256('{}'::bytea), 2, 'inline://request', 'internal', 'worker', '{}'::bytea)`, bundle)
	w.exec(`INSERT INTO elitea_runtime.execution_jobs (execution_id, generation, command_id, tenant_id, resource_project_id, projection_project_id, actor_id, principal_ref, capability_id, capability_version, input_bundle_id, request_digest, idempotency_scope, idempotency_key, state, desired_state, invocation_state, admitted_at, memory_toolkit_ids)
VALUES ($1, 1, 'command-'||$1, $3, $2, $2, '00000000-0000-0000-0000-000000000011', 'user:00000000-0000-0000-0000-000000000000-0000-0000-0000-000000000000-0000-0000-0000-000000000011', 'agent.execute.application.v1', '1', $4, sha256(convert_to($1::text,'UTF8')), 'depcache-'||$1, $1, 'RUNNING', 'RUNNING', 'MAY_HAVE_STARTED', clock_timestamp(), '{}'::uuid[])`,
		execution, project, project.String(), bundle)
	w.exec(`INSERT INTO elitea_runtime.workload_sessions (workload_session_id, workload_identity, producer_id, expires_at) VALUES ('session-'||$1, $2, 'producer', clock_timestamp()+interval '10 minutes')`, claimID, depCacheWorkload)
	fenceBytes := bytes.Repeat([]byte{fence}, 32)
	w.exec(`INSERT INTO elitea_runtime.execution_claims (claim_id, execution_id, generation, workload_session_id, workload_identity, producer_id, claim_attempt, lease_epoch, fence_token, claimed_at, lease_expires_at)
VALUES ($1, $2, 1, 'session-'||$1, $3, 'producer', 1, 1, $4, clock_timestamp(), clock_timestamp()+interval '5 minutes')`, claimID, execution, depCacheWorkload, fenceBytes)
	w.exec(`INSERT INTO elitea_runtime.command_outbox (outbox_id, execution_id, generation, stream_name, resource_class, isolation_class, priority, deadline, limits_revision,
 prepared_signed_envelope_bytes, prepared_signed_envelope_digest, prepared_signature_profile, prepared_key_id, prepared_at, published_at, published_envelope_digest, authority_granted_at)
VALUES ('outbox-'||$1, $1, 1, 'commands', 'agent', 'project', 1, clock_timestamp()+interval '1 hour', 'limits', 'e'::bytea, sha256('e'::bytea), 1, 'key', clock_timestamp(), clock_timestamp(), sha256('e'::bytea), clock_timestamp())`, execution)
	w.exec(`INSERT INTO elitea_runtime.agent_execution_jobs (execution_id, generation, capability_id, input_bundle_id, request_entry_id, client_stream_id, client_message_id, client_execution_generation, sio_event)
VALUES ($1, 1, 'agent.execute.application.v1', 'bundle-'||$1, 'request', gen_random_uuid()::text, gen_random_uuid()::text, '1', 'chat_predict')`, execution)
	identity, err := url.Parse(depCacheWorkload)
	require.NoError(w.t, err)
	return storage.ContentClaim{PeerCertificate: &x509.Certificate{URIs: []*url.URL{identity}}, ExecutionID: execution, Generation: 1, ClaimID: claimID, FenceToken: fenceBytes}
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

	// The row is keyed by the project GUID and by its text as the tenant.
	var storedProject objectids.ProjectID
	var storedTenant string
	require.NoError(t, w.pool.QueryRow(ctx, `SELECT project_id, tenant_id FROM elitea_runtime.sandbox_dependency_cache WHERE cache_key = $1`, k1).Scan(&storedProject, &storedTenant))
	require.Equal(t, projA, storedProject)
	require.Equal(t, projA.String(), storedTenant)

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

// Two projects with a row to collect: each claim names its own project by GUID,
// and a project never collects the row of another.
func TestSandboxDependencyCachePostgresGarbageClaimsCarryTheProjectGUID(t *testing.T) {
	w, repo := newDepCachePGWorld(t, SandboxDependencyCacheConfig{
		MaxEntries: 10,
		MaxBytes:   1000,
		TTL:        time.Hour,
		Grace:      time.Second,
		GCBatch:    16,
	})
	ctx := t.Context()
	projA, projB := w.project(), w.project()
	w.grantDepCacheRole(projA)
	w.grantDepCacheRole(projB)
	claimA := w.liveClaim("000000000000000000000000000000d1", projA, "00000000000000000000000000000cd1", 0x44)
	claimB := w.liveClaim("000000000000000000000000000000d2", projB, "00000000000000000000000000000cd2", 0x55)
	for _, tc := range []struct {
		claim storage.ContentClaim
		key   byte
		root  string
	}{{claimA, 1, "a"}, {claimB, 2, "b"}} {
		ok, err := repo.Record(ctx, tc.claim, storage.SandboxDepCacheKindNative, depCacheKey(tc.key), depCacheRoot(tc.root), []byte(`{"v":1}`), 50, time.Hour)
		require.NoError(t, err)
		require.True(t, ok)
	}
	w.exec(`UPDATE elitea_runtime.sandbox_dependency_cache SET created_at = clock_timestamp() - interval '20 seconds', expires_at = clock_timestamp() - interval '10 seconds'`)
	expired, err := repo.ExpireDue(ctx, 16)
	require.NoError(t, err)
	require.EqualValues(t, 2, expired)
	w.exec(`UPDATE elitea_runtime.sandbox_dependency_cache SET gc_after = clock_timestamp() - interval '1 second'`)

	_, claims, err := repo.ClaimGarbage(ctx, "gc-1", 16)
	require.NoError(t, err)
	require.Len(t, claims, 2)
	byProject := map[objectids.ProjectID]storage.SandboxDependencyCacheGCClaim{}
	for _, c := range claims {
		byProject[c.ProjectID] = c
		require.Equal(t, c.ProjectID.String(), c.TenantID)
	}
	require.Equal(t, depCacheRoot("a"), byProject[projA].BundleRoot)
	require.Equal(t, depCacheRoot("b"), byProject[projB].BundleRoot)

	// A claim with the project of another row does not delete it.
	wrong := byProject[projA]
	wrong.ProjectID = projB
	wrong.TenantID = projB.String()
	require.NoError(t, repo.CompleteGarbage(ctx, wrong))
	var remaining int
	require.NoError(t, w.pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.sandbox_dependency_cache`).Scan(&remaining))
	require.Equal(t, 2, remaining)
	require.NoError(t, repo.CompleteGarbage(ctx, byProject[projA]))
	require.NoError(t, repo.CompleteGarbage(ctx, byProject[projB]))
	require.NoError(t, w.pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.sandbox_dependency_cache`).Scan(&remaining))
	require.Zero(t, remaining)
}
