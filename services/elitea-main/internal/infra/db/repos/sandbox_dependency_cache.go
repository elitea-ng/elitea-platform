package repos

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	recoveryapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/noderecovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/workloadidentity"
	code "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/codesandbox"
	recovery "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/noderecovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	DefaultSandboxDepCacheMaxEntries = 256
	DefaultSandboxDepCacheMaxBytes   = int64(2 << 30)
	DefaultSandboxDepCacheTTL        = 7 * 24 * time.Hour
	DefaultSandboxDepCacheGrace      = 15 * time.Minute
	DefaultSandboxDepCacheGCBatch    = 64

	sandboxDepCacheHitTouchInterval = 5 * time.Minute
	sandboxDepCacheEvictionLease    = 5 * time.Minute
	sandboxDepCacheMaxJSONBytes     = 128 * 1024
	sandboxDepCacheMaxContentBytes  = int64(136*1024*1024 + 128*1024)
	sandboxDepCacheMaxTTL           = 30 * 24 * time.Hour
	sandboxDepCacheMaxGCBatch       = 64
	sandboxDepCacheMaxEvictIters    = 100
)

// SandboxDependencyCacheConfig configures per-project bounds and retention for
// sandbox_dependency_cache. Zero fields take their DefaultSandboxDepCache* value.
type SandboxDependencyCacheConfig struct {
	MaxEntries int
	MaxBytes   int64
	TTL        time.Duration
	Grace      time.Duration
	GCBatch    int
}

func normalizeSandboxDepCacheConfig(cfg SandboxDependencyCacheConfig) (SandboxDependencyCacheConfig, error) {
	if cfg.MaxEntries == 0 {
		cfg.MaxEntries = DefaultSandboxDepCacheMaxEntries
	}
	if cfg.MaxBytes == 0 {
		cfg.MaxBytes = DefaultSandboxDepCacheMaxBytes
	}
	if cfg.TTL == 0 {
		cfg.TTL = DefaultSandboxDepCacheTTL
	}
	if cfg.Grace == 0 {
		cfg.Grace = DefaultSandboxDepCacheGrace
	}
	if cfg.GCBatch == 0 {
		cfg.GCBatch = DefaultSandboxDepCacheGCBatch
	}
	if cfg.MaxEntries < 1 || cfg.MaxEntries > 10000 ||
		cfg.MaxBytes < 1 || cfg.MaxBytes > (1<<40) ||
		cfg.TTL < time.Second || cfg.TTL > sandboxDepCacheMaxTTL ||
		cfg.Grace < 0 || cfg.Grace > 24*time.Hour ||
		cfg.GCBatch < 1 || cfg.GCBatch > sandboxDepCacheMaxGCBatch {
		return SandboxDependencyCacheConfig{}, storage.ErrContentRejected
	}
	return cfg, nil
}

// SandboxDependencyCacheRepository persists claim-scoped sandbox dependency
// bundle cache mappings and coordinates ref-counted, fenced eviction.
type SandboxDependencyCacheRepository struct {
	shared      sharedStore
	permissions recoveryPermissionCheck
	cfg         SandboxDependencyCacheConfig
}

func NewSandboxDependencyCacheRepository(pool *pgxpool.Pool, cfg SandboxDependencyCacheConfig) (*SandboxDependencyCacheRepository, error) {
	normalized, err := normalizeSandboxDepCacheConfig(cfg)
	if err != nil {
		return nil, err
	}
	shared, err := newPostgresSharedStore(pool)
	if err != nil {
		return nil, err
	}
	return &SandboxDependencyCacheRepository{
		shared:      shared,
		permissions: checkRecoveryPermission,
		cfg:         normalized,
	}, nil
}

// sandboxDepCacheAccessSQL matches CodeIntentRepository.lockAccess for
// desired_state = 'RUNNING'. Fence verification is performed in Go using
// constant-time comparison over SHA-256 hashes of the stored and presented tokens.
const sandboxDepCacheAccessSQL = `
SELECT j.tenant_id, j.resource_project_id, j.projection_project_id, j.actor_id,
       binding.client_message_id, j.input_bundle_id, c.workload_identity, c.claim_attempt,
       c.lease_epoch, c.recovery_mode, c.fence_token, e.content_bytes, e.content_digest
FROM elitea_runtime.execution_jobs j
JOIN elitea_runtime.execution_claims c USING (execution_id, generation)
JOIN elitea_runtime.workload_sessions ws
  ON ws.workload_session_id = c.workload_session_id
 AND ws.workload_identity = c.workload_identity
 AND ws.producer_id = c.producer_id
JOIN elitea_runtime.command_outbox command USING (execution_id, generation)
JOIN elitea_runtime.agent_execution_jobs binding USING (execution_id, generation)
JOIN elitea_runtime.input_bundle_entries e
  ON e.input_bundle_id = binding.input_bundle_id
 AND e.entry_id = binding.request_entry_id
JOIN centry.project project ON project.id = j.resource_project_id
WHERE c.claim_id = $1
  AND c.execution_id = $2
  AND c.generation = $3
  AND c.workload_identity = $4
  AND c.released_at IS NULL
  AND c.lease_expires_at > clock_timestamp()
  AND ws.issued_at <= clock_timestamp()
  AND ws.expires_at > clock_timestamp()
  AND ws.revoked_at IS NULL
  AND j.state = 'RUNNING'
  AND j.invocation_state = 'MAY_HAVE_STARTED'
  AND j.desired_state = 'RUNNING'
  AND project.suspended = FALSE
  AND j.tenant_id = j.resource_project_id::text
  AND j.projection_project_id = j.resource_project_id
  AND j.capability_id IN ('agent.execute.application.v1', 'agent.execute.adhoc.v1')
  AND binding.capability_id = j.capability_id
  AND command.retired_at IS NULL
  AND command.authority_granted_at IS NOT NULL
  AND command.deadline > clock_timestamp()
  AND binding.input_bundle_id = j.input_bundle_id
  AND e.semantic_role = 'agent.execution_request'
  AND e.content_size = octet_length(e.content_bytes)
  AND e.content_size <= 8388608
  AND NOT EXISTS (
      SELECT 1 FROM elitea_runtime.output_inbox terminal
      WHERE terminal.execution_id = j.execution_id AND terminal.generation = j.generation
  )
FOR SHARE OF j, c, ws, command`

func (r *SandboxDependencyCacheRepository) lockAccess(ctx context.Context, tx sqlExecutor, claim storage.ContentClaim) (string, objectids.ProjectID, error) {
	if r == nil || r.permissions == nil || tx == nil {
		return "", objectids.ProjectID{}, storage.ErrContentUnauthorized
	}
	peer, err := workloadidentity.Certificate(claim.PeerCertificate)
	if err != nil {
		return "", objectids.ProjectID{}, storage.ErrContentUnauthorized
	}
	if !recovery.ValidExecutionID(claim.ExecutionID) ||
		claim.Generation == 0 || claim.Generation > math.MaxInt64 ||
		!recovery.ValidExecutionID(claim.ClaimID) ||
		len(claim.FenceToken) != sha256.Size ||
		!code.Identity(peer) {
		return "", objectids.ProjectID{}, storage.ErrContentUnauthorized
	}
	var (
		tenant, actor, response, inputBundle, rowPeer, mode string
		project, projection                                 objectids.ProjectID
		attempt, epoch                                      uint64
		storedFence, input, digest                          []byte
	)
	// Query twice so READ COMMITTED re-evaluates clock_timestamp(), leases,
	// revocation, deadline, and terminal state after acquiring row locks.
	for range 2 {
		err = tx.QueryRow(ctx, sandboxDepCacheAccessSQL,
			claim.ClaimID, claim.ExecutionID, int64(claim.Generation), peer,
		).Scan(
			&tenant, &project, &projection, &actor,
			&response, &inputBundle, &rowPeer, &attempt,
			&epoch, &mode, &storedFence, &input, &digest,
		)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", objectids.ProjectID{}, storage.ErrContentUnauthorized
		}
		if err != nil {
			return "", objectids.ProjectID{}, fmt.Errorf("authorize sandbox dependency cache claim: %w", err)
		}
	}
	if len(storedFence) != sha256.Size {
		return "", objectids.ProjectID{}, storage.ErrContentUnauthorized
	}
	storedHash := sha256.Sum256(storedFence)
	wantHash := sha256.Sum256(claim.FenceToken)
	if subtle.ConstantTimeCompare(storedHash[:], wantHash[:]) != 1 {
		return "", objectids.ProjectID{}, storage.ErrContentUnauthorized
	}
	actorID, err := strconv.ParseInt(actor, 10, 64)
	if err != nil || actorID <= 0 || actorID > math.MaxInt32 || strconv.FormatInt(actorID, 10) != actor ||
		!project.Valid() || !projection.Valid() || projection != project ||
		rowPeer != peer || inputBundle == "" || len(input) == 0 || len(digest) != sha256.Size ||
		attempt == 0 || epoch == 0 {
		return "", objectids.ProjectID{}, storage.ErrContentUnauthorized
	}
	inputHash := sha256.Sum256(input)
	if subtle.ConstantTimeCompare(inputHash[:], digest) != 1 {
		return "", objectids.ProjectID{}, storage.ErrContentUnauthorized
	}
	if err := r.permissions(ctx, tx, recoveryapp.Selector{
		ProjectID:         project,
		ActorUserID:       actorID,
		ResponseMessageID: response,
	}, "models.chat.messages.create"); err != nil {
		if errors.Is(err, recoveryapp.ErrNotAllowed) {
			return "", objectids.ProjectID{}, storage.ErrContentUnauthorized
		}
		return "", objectids.ProjectID{}, fmt.Errorf("verify sandbox dependency cache permission: %w", err)
	}
	if mode != "NONE" {
		var authorized bool
		switch mode {
		case "AGENT_MODEL_CHECKPOINT":
			err = tx.QueryRow(ctx,
				`SELECT model_checkpoint_digest IS NOT NULL FROM elitea_runtime.execution_claims WHERE claim_id = $1 AND execution_id = $2 AND generation = $3`,
				claim.ClaimID, claim.ExecutionID, int64(claim.Generation),
			).Scan(&authorized)
		case "NODE_RECOVERY":
			err = tx.QueryRow(ctx,
				`SELECT status = 'RESUMED' FROM elitea_runtime.node_recovery_visits WHERE execution_id = $1 AND generation = $2 ORDER BY created_at DESC, journal_revision DESC LIMIT 1 FOR SHARE`,
				claim.ExecutionID, int64(claim.Generation),
			).Scan(&authorized)
		default:
			return "", objectids.ProjectID{}, storage.ErrContentUnauthorized
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return "", objectids.ProjectID{}, storage.ErrContentUnauthorized
		}
		if err != nil {
			return "", objectids.ProjectID{}, fmt.Errorf("verify sandbox dependency cache recovery mode: %w", err)
		}
		if !authorized {
			return "", objectids.ProjectID{}, storage.ErrContentUnauthorized
		}
	}
	return tenant, project, nil
}

func validateDepCacheKind(kind string) error {
	if kind != storage.SandboxDepCacheKindPython && kind != storage.SandboxDepCacheKindNative {
		return storage.ErrContentRejected
	}
	return nil
}

func validateDepCacheKey(cacheKey []byte) error {
	if len(cacheKey) != 32 {
		return storage.ErrContentRejected
	}
	return nil
}

func decodeDepCacheRoot(root string) ([]byte, error) {
	if len(root) != 64 {
		return nil, storage.ErrContentRejected
	}
	for _, b := range []byte(root) {
		if (b < '0' || b > '9') && (b < 'a' || b > 'f') {
			return nil, storage.ErrContentRejected
		}
	}
	decoded, err := hex.DecodeString(root)
	if err != nil || len(decoded) != 32 {
		return nil, storage.ErrContentRejected
	}
	return decoded, nil
}

func lockDepCacheProject(ctx context.Context, tx sqlExecutor, tenantID string, projectID objectids.ProjectID) error {
	key := "sandbox_dep_cache:" + tenantID + ":" + projectID.String()
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, key)
	if err != nil {
		return fmt.Errorf("lock sandbox dependency cache project: %w", err)
	}
	return nil
}

// ResolveClaimScope verifies the live claim and returns the derived object-store
// scope along with (tenantID, projectID). Callers never supply tenant or project.
func (r *SandboxDependencyCacheRepository) ResolveClaimScope(ctx context.Context, claim storage.ContentClaim) (storage.SandboxBundleScope, string, objectids.ProjectID, error) {
	if r == nil || r.shared == nil {
		return storage.SandboxBundleScope{}, "", objectids.ProjectID{}, storage.ErrContentUnauthorized
	}
	var (
		scope     storage.SandboxBundleScope
		tenantID  string
		projectID objectids.ProjectID
	)
	err := r.shared.WithinTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite}, func(tx sqlExecutor) error {
		var authErr error
		tenantID, projectID, authErr = r.lockAccess(ctx, tx, claim)
		if authErr != nil {
			return authErr
		}
		scope, authErr = storage.NewSandboxBundleScope(tenantID, projectID)
		return authErr
	})
	if err != nil {
		return storage.SandboxBundleScope{}, "", objectids.ProjectID{}, err
	}
	return scope, tenantID, projectID, nil
}

// Lookup returns a live 'ready' entry scoped strictly to the verified claim's
// (tenant_id, project_id) and throttles last_hit_at updates to 5-minute intervals.
func (r *SandboxDependencyCacheRepository) Lookup(ctx context.Context, claim storage.ContentClaim, kind string, cacheKey []byte) (storage.SandboxDependencyCacheEntry, bool, error) {
	if err := validateDepCacheKind(kind); err != nil {
		return storage.SandboxDependencyCacheEntry{}, false, err
	}
	if err := validateDepCacheKey(cacheKey); err != nil {
		return storage.SandboxDependencyCacheEntry{}, false, err
	}
	if r == nil || r.shared == nil {
		return storage.SandboxDependencyCacheEntry{}, false, storage.ErrContentUnauthorized
	}
	var (
		entry storage.SandboxDependencyCacheEntry
		hit   bool
	)
	touchMillis := sandboxDepCacheHitTouchInterval.Milliseconds()
	err := r.shared.WithinTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite}, func(tx sqlExecutor) error {
		tenantID, projectID, err := r.lockAccess(ctx, tx, claim)
		if err != nil {
			return err
		}
		var (
			rootBytes    []byte
			bundleJSON   []byte
			contentBytes int64
			needsTouch   bool
		)
		err = tx.QueryRow(ctx, `
			SELECT bundle_root, bundle_json, content_bytes,
			       last_hit_at < clock_timestamp() - $5 * interval '1 millisecond'
			FROM elitea_runtime.sandbox_dependency_cache
			WHERE tenant_id = $1 AND project_id = $2 AND bundle_kind = $3 AND cache_key = $4
			  AND state = 'ready' AND expires_at > clock_timestamp()`,
			tenantID, projectID, kind, cacheKey, touchMillis,
		).Scan(&rootBytes, &bundleJSON, &contentBytes, &needsTouch)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("lookup sandbox dependency cache: %w", err)
		}
		if len(rootBytes) != 32 || len(bundleJSON) == 0 || len(bundleJSON) > sandboxDepCacheMaxJSONBytes ||
			contentBytes <= 0 || contentBytes > sandboxDepCacheMaxContentBytes {
			return storage.ErrContentRejected
		}
		if needsTouch {
			if _, err := tx.Exec(ctx, `
				UPDATE elitea_runtime.sandbox_dependency_cache
				SET last_hit_at = clock_timestamp()
				WHERE tenant_id = $1 AND project_id = $2 AND bundle_kind = $3 AND cache_key = $4
				  AND state = 'ready'
				  AND last_hit_at < clock_timestamp() - $5 * interval '1 millisecond'`,
				tenantID, projectID, kind, cacheKey, touchMillis,
			); err != nil {
				return fmt.Errorf("touch sandbox dependency cache hit: %w", err)
			}
		}
		entry = storage.SandboxDependencyCacheEntry{
			TenantID:     tenantID,
			ProjectID:    projectID,
			Kind:         kind,
			BundleRoot:   hex.EncodeToString(rootBytes),
			BundleJSON:   bundleJSON,
			ContentBytes: contentBytes,
		}
		hit = true
		return nil
	})
	if err != nil {
		return storage.SandboxDependencyCacheEntry{}, false, err
	}
	return entry, hit, nil
}

// MarkStaleMissing transitions a 'ready' cache row matching bundleRoot to
// 'evicting' eligible immediately for GC so subsequent lookups miss and re-prepare.
func (r *SandboxDependencyCacheRepository) MarkStaleMissing(ctx context.Context, claim storage.ContentClaim, kind string, cacheKey []byte, bundleRoot string) error {
	if err := validateDepCacheKind(kind); err != nil {
		return err
	}
	if err := validateDepCacheKey(cacheKey); err != nil {
		return err
	}
	rootBytes, err := decodeDepCacheRoot(bundleRoot)
	if err != nil {
		return err
	}
	if r == nil || r.shared == nil {
		return storage.ErrContentUnauthorized
	}
	return r.shared.WithinTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite}, func(tx sqlExecutor) error {
		tenantID, projectID, err := r.lockAccess(ctx, tx, claim)
		if err != nil {
			return err
		}
		if err := lockDepCacheProject(ctx, tx, tenantID, projectID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE elitea_runtime.sandbox_dependency_cache
			SET state = 'evicting',
			    gc_after = clock_timestamp(),
			    eviction_owner = NULL,
			    eviction_until = NULL,
			    eviction_epoch = eviction_epoch + 1
			WHERE tenant_id = $1 AND project_id = $2 AND bundle_kind = $3 AND cache_key = $4
			  AND bundle_root = $5 AND state = 'ready'`,
			tenantID, projectID, kind, cacheKey, rootBytes,
		); err != nil {
			return fmt.Errorf("mark stale sandbox dependency cache entry: %w", err)
		}
		return nil
	})
}

// Record inserts or refreshes a 'ready' cache entry under the verified claim's
// project advisory lock, enforcing per-project entry/byte quotas via LRU
// transition to 'evicting'. It refuses to overwrite an 'evicting' row or link
// to a bundle_root currently leased for GC deletion.
func (r *SandboxDependencyCacheRepository) Record(ctx context.Context, claim storage.ContentClaim, kind string, cacheKey []byte, bundleRoot string, bundleJSON []byte, contentBytes int64, ttl time.Duration) (bool, error) {
	if err := validateDepCacheKind(kind); err != nil {
		return false, err
	}
	if err := validateDepCacheKey(cacheKey); err != nil {
		return false, err
	}
	rootBytes, err := decodeDepCacheRoot(bundleRoot)
	if err != nil {
		return false, err
	}
	if r == nil {
		return false, storage.ErrContentUnauthorized
	}
	if ttl == 0 {
		ttl = r.cfg.TTL
	}
	if ttl < time.Second || ttl > sandboxDepCacheMaxTTL {
		return false, storage.ErrContentRejected
	}
	if contentBytes <= 0 || contentBytes > r.cfg.MaxBytes || contentBytes > sandboxDepCacheMaxContentBytes ||
		len(bundleJSON) == 0 || len(bundleJSON) > sandboxDepCacheMaxJSONBytes {
		slog.WarnContext(ctx, "sandbox dependency cache record rejected", "kind", kind, "reason", "content_bytes_limit")
		return false, nil
	}
	if r.shared == nil {
		return false, storage.ErrContentUnauthorized
	}
	ttlMillis := ttl.Milliseconds()
	graceMillis := r.cfg.Grace.Milliseconds()
	recorded := false
	err = r.shared.WithinTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite}, func(tx sqlExecutor) error {
		tenantID, projectID, err := r.lockAccess(ctx, tx, claim)
		if err != nil {
			return err
		}
		if err := lockDepCacheProject(ctx, tx, tenantID, projectID); err != nil {
			return err
		}
		var rootDeleting bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM elitea_runtime.sandbox_dependency_cache
				WHERE tenant_id = $1 AND project_id = $2 AND bundle_kind = $3 AND bundle_root = $4
				  AND state = 'evicting' AND eviction_owner IS NOT NULL
			)`,
			tenantID, projectID, kind, rootBytes,
		).Scan(&rootDeleting); err != nil {
			return fmt.Errorf("check sandbox dependency cache gc state: %w", err)
		}
		if rootDeleting {
			slog.WarnContext(ctx, "sandbox dependency cache record skipped", "kind", kind, "reason", "root_deleting")
			return nil
		}
		var (
			existingState  string
			existingRoot   []byte
			existingExists bool
		)
		err = tx.QueryRow(ctx, `
			SELECT state, bundle_root FROM elitea_runtime.sandbox_dependency_cache
			WHERE tenant_id = $1 AND project_id = $2 AND bundle_kind = $3 AND cache_key = $4
			FOR UPDATE`,
			tenantID, projectID, kind, cacheKey,
		).Scan(&existingState, &existingRoot)
		if err == nil {
			if existingState == "evicting" {
				slog.WarnContext(ctx, "sandbox dependency cache record skipped", "kind", kind, "reason", "evicting")
				return nil
			}
			// First writer wins: never overwrite a live entry pointing at another
			// bundle root (which would orphan the earlier root's blobs).
			if !bytes.Equal(existingRoot, rootBytes) {
				slog.WarnContext(ctx, "sandbox dependency cache record skipped", "kind", kind, "reason", "root_conflict")
				return nil
			}
			existingExists = true
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("read sandbox dependency cache entry: %w", err)
		}
		if existingExists {
			if _, err := tx.Exec(ctx, `
				UPDATE elitea_runtime.sandbox_dependency_cache
				SET last_hit_at = clock_timestamp(),
				    expires_at = clock_timestamp() + $5 * interval '1 millisecond'
				WHERE tenant_id = $1 AND project_id = $2 AND bundle_kind = $3 AND cache_key = $4
				  AND bundle_root = $6 AND state = 'ready'`,
				tenantID, projectID, kind, cacheKey, ttlMillis, rootBytes,
			); err != nil {
				return fmt.Errorf("refresh sandbox dependency cache entry: %w", err)
			}
			recorded = true
			return nil
		}
		var readyCount, readyBytes int64
		if err := tx.QueryRow(ctx, `
			SELECT COUNT(*), COALESCE(SUM(content_bytes), 0)
			FROM elitea_runtime.sandbox_dependency_cache
			WHERE tenant_id = $1 AND project_id = $2 AND state = 'ready'`,
			tenantID, projectID,
		).Scan(&readyCount, &readyBytes); err != nil {
			return fmt.Errorf("count sandbox dependency cache quota: %w", err)
		}
		maxEntries := int64(r.cfg.MaxEntries)
		for iter := 0; readyCount+1 > maxEntries || readyBytes > r.cfg.MaxBytes-contentBytes; iter++ {
			if iter >= sandboxDepCacheMaxEvictIters {
				slog.WarnContext(ctx, "sandbox dependency cache record skipped", "kind", kind, "reason", "quota_or_evicting")
				return nil
			}
			evicted, err := evictOldestDepCacheBatch(ctx, tx, tenantID, projectID, kind, cacheKey, maxEntries, r.cfg.MaxBytes, contentBytes, graceMillis, &readyCount, &readyBytes)
			if err != nil {
				return err
			}
			if !evicted {
				slog.WarnContext(ctx, "sandbox dependency cache record skipped", "kind", kind, "reason", "quota_or_evicting")
				return nil
			}
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO elitea_runtime.sandbox_dependency_cache (
				tenant_id, project_id, bundle_kind, cache_key, bundle_root,
				bundle_json, content_bytes, state, created_at, last_hit_at,
				expires_at, gc_after, eviction_owner, eviction_until, eviction_epoch
			) VALUES (
				$1, $2, $3, $4, $5,
				$6, $7, 'ready', clock_timestamp(), clock_timestamp(),
				clock_timestamp() + $8 * interval '1 millisecond', NULL, NULL, NULL, 0
			)`,
			tenantID, projectID, kind, cacheKey, rootBytes, bundleJSON, contentBytes, ttlMillis,
		); err != nil {
			return fmt.Errorf("insert sandbox dependency cache entry: %w", err)
		}
		recorded = true
		return nil
	})
	if err != nil {
		return false, err
	}
	return recorded, nil
}

type depCacheVictim struct {
	kind  string
	key   []byte
	bytes int64
}

func evictOldestDepCacheBatch(
	ctx context.Context,
	tx sqlExecutor,
	tenantID string,
	projectID objectids.ProjectID,
	targetKind string,
	targetKey []byte,
	maxEntries int64,
	maxBytes int64,
	newBytes int64,
	graceMillis int64,
	readyCount *int64,
	readyBytes *int64,
) (bool, error) {
	rows, err := tx.Query(ctx, `
		SELECT bundle_kind, cache_key, content_bytes
		FROM elitea_runtime.sandbox_dependency_cache
		WHERE tenant_id = $1 AND project_id = $2 AND state = 'ready'
		  AND NOT (bundle_kind = $3 AND cache_key = $4)
		ORDER BY last_hit_at ASC, created_at ASC, bundle_kind ASC, cache_key ASC
		LIMIT $5`,
		tenantID, projectID, targetKind, targetKey, sandboxDepCacheMaxGCBatch,
	)
	if err != nil {
		return false, fmt.Errorf("select sandbox dependency cache eviction victims: %w", err)
	}
	victims := make([]depCacheVictim, 0, sandboxDepCacheMaxGCBatch)
	projectedCount := *readyCount
	projectedBytes := *readyBytes
	for rows.Next() {
		var v depCacheVictim
		if err := rows.Scan(&v.kind, &v.key, &v.bytes); err != nil {
			rows.Close()
			return false, fmt.Errorf("scan sandbox dependency cache eviction victim: %w", err)
		}
		if projectedCount+1 > maxEntries || projectedBytes > maxBytes-newBytes {
			victims = append(victims, v)
			projectedCount--
			projectedBytes -= v.bytes
		} else {
			break
		}
	}
	rowsErr := rows.Err()
	rows.Close()
	if rowsErr != nil {
		return false, fmt.Errorf("iterate sandbox dependency cache eviction victims: %w", rowsErr)
	}
	if len(victims) == 0 {
		return false, nil
	}
	kinds := make([]string, len(victims))
	keys := make([][]byte, len(victims))
	for i, v := range victims {
		kinds[i] = v.kind
		keys[i] = v.key
	}
	uRows, err := tx.Query(ctx, `
		UPDATE elitea_runtime.sandbox_dependency_cache s
		SET state = 'evicting',
		    gc_after = clock_timestamp() + $5 * interval '1 millisecond',
		    eviction_owner = NULL,
		    eviction_until = NULL,
		    eviction_epoch = s.eviction_epoch + 1
		FROM unnest($3::text[], $4::bytea[]) AS v(bundle_kind, cache_key)
		WHERE s.tenant_id = $1
		  AND s.project_id = $2
		  AND s.bundle_kind = v.bundle_kind
		  AND s.cache_key = v.cache_key
		  AND s.state = 'ready'
		RETURNING s.content_bytes`,
		tenantID, projectID, kinds, keys, graceMillis,
	)
	if err != nil {
		return false, fmt.Errorf("mark sandbox dependency cache eviction victims: %w", err)
	}
	evicted := 0
	for uRows.Next() {
		var freed int64
		if err := uRows.Scan(&freed); err != nil {
			uRows.Close()
			return false, fmt.Errorf("scan evicted sandbox dependency cache bytes: %w", err)
		}
		evicted++
		*readyCount--
		*readyBytes -= freed
	}
	uErr := uRows.Err()
	uRows.Close()
	if uErr != nil {
		return false, fmt.Errorf("iterate evicted sandbox dependency cache rows: %w", uErr)
	}
	return evicted > 0, nil
}

// ExpireDue transitions up to limit expired 'ready' entries into 'evicting'
// with a grace window counted from expires_at.
func (r *SandboxDependencyCacheRepository) ExpireDue(ctx context.Context, limit int) (int64, error) {
	if limit < 1 || limit > sandboxDepCacheMaxGCBatch {
		return 0, storage.ErrContentRejected
	}
	if r == nil || r.shared == nil {
		return 0, storage.ErrContentUnauthorized
	}
	var updated int64
	graceMillis := r.cfg.Grace.Milliseconds()
	err := r.shared.WithinTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite}, func(tx sqlExecutor) error {
		tag, err := tx.Exec(ctx, `
			WITH due AS (
				SELECT tenant_id, project_id, bundle_kind, cache_key
				FROM elitea_runtime.sandbox_dependency_cache
				WHERE state = 'ready' AND expires_at <= clock_timestamp()
				ORDER BY expires_at ASC, tenant_id ASC, project_id ASC, bundle_kind ASC, cache_key ASC
				FOR UPDATE SKIP LOCKED
				LIMIT $1
			)
			UPDATE elitea_runtime.sandbox_dependency_cache s
			SET state = 'evicting',
			    gc_after = GREATEST(s.expires_at + $2 * interval '1 millisecond', clock_timestamp()),
			    eviction_owner = NULL,
			    eviction_until = NULL,
			    eviction_epoch = s.eviction_epoch + 1
			FROM due
			WHERE s.tenant_id = due.tenant_id
			  AND s.project_id = due.project_id
			  AND s.bundle_kind = due.bundle_kind
			  AND s.cache_key = due.cache_key`,
			limit, graceMillis,
		)
		if err != nil {
			return fmt.Errorf("expire sandbox dependency cache rows: %w", err)
		}
		updated = tag.RowsAffected()
		return nil
	})
	if err != nil {
		return 0, err
	}
	return updated, nil
}

type depCacheProjectKey struct {
	tenantID  string
	projectID objectids.ProjectID
}

type depCacheGCCandidate struct {
	kind      string
	cacheKey  []byte
	rootBytes []byte
}

// ClaimGarbage deletes still-referenced 'evicting' rows whose grace period has
// elapsed and leases unreferenced rows exclusively so callers can delete object
// storage outside any database transaction. Each project runs in its own short
// transaction under the project advisory lock to avoid deadlocks with Record.
func (r *SandboxDependencyCacheRepository) ClaimGarbage(ctx context.Context, owner string, limit int) (int64, []storage.SandboxDependencyCacheGCClaim, error) {
	if owner == "" || len(owner) > 128 || strings.ContainsAny(owner, "\r\n\x00") || limit < 1 || limit > sandboxDepCacheMaxGCBatch {
		return 0, nil, storage.ErrContentRejected
	}
	if r == nil || r.shared == nil {
		return 0, nil, storage.ErrContentUnauthorized
	}
	rows, err := r.shared.Query(ctx, `
		SELECT tenant_id, project_id
		FROM elitea_runtime.sandbox_dependency_cache
		WHERE state = 'evicting'
		  AND gc_after <= clock_timestamp()
		  AND (eviction_until IS NULL OR eviction_until <= clock_timestamp())
		GROUP BY tenant_id, project_id
		ORDER BY MIN(gc_after) ASC, tenant_id ASC, project_id ASC
		LIMIT $1`,
		limit,
	)
	if err != nil {
		return 0, nil, fmt.Errorf("list sandbox dependency cache gc projects: %w", err)
	}
	projects := make([]depCacheProjectKey, 0, limit)
	for rows.Next() {
		var p depCacheProjectKey
		if err := rows.Scan(&p.tenantID, &p.projectID); err != nil {
			rows.Close()
			return 0, nil, fmt.Errorf("scan sandbox dependency cache gc project: %w", err)
		}
		projects = append(projects, p)
	}
	rowsErr := rows.Err()
	rows.Close()
	if rowsErr != nil {
		return 0, nil, fmt.Errorf("iterate sandbox dependency cache gc projects: %w", rowsErr)
	}
	leaseMillis := sandboxDepCacheEvictionLease.Milliseconds()
	var (
		deleted int64
		claims  []storage.SandboxDependencyCacheGCClaim
		budget  = limit
	)
	for _, project := range projects {
		if budget <= 0 {
			break
		}
		var (
			projDeleted int64
			projClaims  []storage.SandboxDependencyCacheGCClaim
		)
		err := r.shared.WithinTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite}, func(tx sqlExecutor) error {
			if err := lockDepCacheProject(ctx, tx, project.tenantID, project.projectID); err != nil {
				return err
			}
			cRows, err := tx.Query(ctx, `
				SELECT bundle_kind, cache_key, bundle_root
				FROM elitea_runtime.sandbox_dependency_cache
				WHERE tenant_id = $1 AND project_id = $2
				  AND state = 'evicting'
				  AND gc_after <= clock_timestamp()
				  AND (eviction_until IS NULL OR eviction_until <= clock_timestamp())
				ORDER BY gc_after ASC, bundle_kind ASC, cache_key ASC
				LIMIT $3`,
				project.tenantID, project.projectID, budget,
			)
			if err != nil {
				return fmt.Errorf("select sandbox dependency cache gc candidates: %w", err)
			}
			candidates := make([]depCacheGCCandidate, 0, budget)
			for cRows.Next() {
				var c depCacheGCCandidate
				if err := cRows.Scan(&c.kind, &c.cacheKey, &c.rootBytes); err != nil {
					cRows.Close()
					return fmt.Errorf("scan sandbox dependency cache gc candidate: %w", err)
				}
				candidates = append(candidates, c)
			}
			cErr := cRows.Err()
			cRows.Close()
			if cErr != nil {
				return fmt.Errorf("iterate sandbox dependency cache gc candidates: %w", cErr)
			}
			for _, c := range candidates {
				var otherRef bool
				if err := tx.QueryRow(ctx, `
					SELECT EXISTS (
						SELECT 1 FROM elitea_runtime.sandbox_dependency_cache
						WHERE tenant_id = $1 AND project_id = $2 AND bundle_kind = $3 AND bundle_root = $4
						  AND NOT (cache_key = $5)
					)`,
					project.tenantID, project.projectID, c.kind, c.rootBytes, c.cacheKey,
				).Scan(&otherRef); err != nil {
					return fmt.Errorf("check sandbox dependency cache references: %w", err)
				}
				if otherRef {
					if _, err := tx.Exec(ctx, `
						DELETE FROM elitea_runtime.sandbox_dependency_cache
						WHERE tenant_id = $1 AND project_id = $2 AND bundle_kind = $3 AND cache_key = $4
						  AND state = 'evicting'`,
						project.tenantID, project.projectID, c.kind, c.cacheKey,
					); err != nil {
						return fmt.Errorf("delete referenced sandbox dependency cache row: %w", err)
					}
					projDeleted++
					continue
				}
				var epoch int64
				if err := tx.QueryRow(ctx, `
					UPDATE elitea_runtime.sandbox_dependency_cache
					SET eviction_owner = $5,
					    eviction_until = clock_timestamp() + $6 * interval '1 millisecond',
					    eviction_epoch = eviction_epoch + 1
					WHERE tenant_id = $1 AND project_id = $2 AND bundle_kind = $3 AND cache_key = $4
					  AND state = 'evicting'
					RETURNING eviction_epoch`,
					project.tenantID, project.projectID, c.kind, c.cacheKey, owner, leaseMillis,
				).Scan(&epoch); err != nil {
					return fmt.Errorf("lease sandbox dependency cache gc row: %w", err)
				}
				projClaims = append(projClaims, storage.SandboxDependencyCacheGCClaim{
					TenantID:      project.tenantID,
					ProjectID:     project.projectID,
					Kind:          c.kind,
					CacheKey:      c.cacheKey,
					BundleRoot:    hex.EncodeToString(c.rootBytes),
					EvictionOwner: owner,
					EvictionEpoch: uint64(epoch),
				})
			}
			return nil
		})
		if err != nil {
			return deleted, claims, err
		}
		deleted += projDeleted
		claims = append(claims, projClaims...)
		budget -= int(projDeleted) + len(projClaims)
	}
	return deleted, claims, nil
}

// CompleteGarbage deletes a row strictly fenced on the caller's eviction lease
// owner and epoch. If the lease was already reclaimed by another GC pass, it
// safely leaves the row untouched and returns nil.
func (r *SandboxDependencyCacheRepository) CompleteGarbage(ctx context.Context, claim storage.SandboxDependencyCacheGCClaim) error {
	if claim.TenantID == "" || !claim.ProjectID.Valid() || claim.EvictionOwner == "" ||
		len(claim.EvictionOwner) > 128 || strings.ContainsAny(claim.EvictionOwner, "\r\n\x00") ||
		claim.EvictionEpoch == 0 || claim.EvictionEpoch > math.MaxInt64 {
		return storage.ErrContentRejected
	}
	if err := validateDepCacheKind(claim.Kind); err != nil {
		return err
	}
	if err := validateDepCacheKey(claim.CacheKey); err != nil {
		return err
	}
	if r == nil || r.shared == nil {
		return storage.ErrContentUnauthorized
	}
	_, err := r.shared.Exec(ctx, `
		DELETE FROM elitea_runtime.sandbox_dependency_cache
		WHERE tenant_id = $1 AND project_id = $2 AND bundle_kind = $3 AND cache_key = $4
		  AND state = 'evicting' AND eviction_owner = $5 AND eviction_epoch = $6`,
		claim.TenantID, claim.ProjectID, claim.Kind, claim.CacheKey, claim.EvictionOwner, int64(claim.EvictionEpoch),
	)
	if err != nil {
		return fmt.Errorf("complete sandbox dependency cache gc: %w", err)
	}
	return nil
}

var (
	_ storage.SandboxDependencyCacheStore   = (*SandboxDependencyCacheRepository)(nil)
	_ storage.SandboxDependencyCacheEvictor = (*SandboxDependencyCacheRepository)(nil)
)
