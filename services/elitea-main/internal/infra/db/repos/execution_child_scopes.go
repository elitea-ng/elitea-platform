package repos

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"sort"
	"strings"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	httpapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/httpaction"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/workloadidentity"
	scope "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executionchildscope"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/proto"
)

// ExecutionChildScopesRepository is the sole saved-child registry. Callers that
// already own an effect/recovery transaction use ReadRegisteredSavedChild.
type ExecutionChildScopesRepository struct {
	store    sharedStore
	catalog  storage.SavedChildCatalogSource
	purposes map[scope.Purpose]bool
}

func NewExecutionChildScopesRepository(pool *pgxpool.Pool, catalog storage.SavedChildCatalogSource, enabled []scope.Purpose) (*ExecutionChildScopesRepository, error) {
	store, err := newPostgresSharedStore(pool)
	if err != nil {
		return nil, scope.ErrUnavailable
	}
	purposes := map[scope.Purpose]bool{}
	for _, purpose := range enabled {
		if !purpose.Valid() || purposes[purpose] {
			return nil, scope.ErrDenied
		}
		purposes[purpose] = true
	}
	// Empty operator purposes leaves all resource/effect admission disabled.
	return &ExecutionChildScopesRepository{store, catalog, purposes}, nil
}

const savedChildClaimSQL = `SELECT e.content_bytes,j.resource_project_id,j.actor_id::uuid,j.tenant_id,j.projection_project_id,c.claim_id,c.lease_epoch,o.deadline
 FROM elitea_runtime.execution_jobs j
 JOIN elitea_runtime.execution_claims c USING(execution_id,generation)
 JOIN elitea_runtime.agent_execution_jobs a USING(execution_id,generation)
 JOIN elitea_runtime.workload_sessions ws ON ws.workload_session_id=c.workload_session_id AND ws.workload_identity=c.workload_identity AND ws.producer_id=c.producer_id
 JOIN elitea_runtime.input_bundle_entries e ON e.input_bundle_id=a.input_bundle_id AND e.entry_id=a.request_entry_id
 JOIN elitea_runtime.command_outbox o USING(execution_id,generation)
 WHERE c.claim_id=$1 AND c.execution_id=$2 AND c.generation=$3 AND c.workload_identity=$4 AND c.fence_token=$5
 AND c.released_at IS NULL AND c.lease_expires_at>clock_timestamp()
 AND ws.revoked_at IS NULL AND ws.issued_at<=clock_timestamp() AND ws.expires_at>clock_timestamp()
 AND j.capability_id IN ('agent.execute.application.v1','agent.execute.adhoc.v1')
 AND j.desired_state='RUNNING' AND j.state IN ('RUNNING','SUSPENDED') AND j.invocation_state='MAY_HAVE_STARTED'
 AND o.deadline>clock_timestamp() AND e.semantic_role='agent.execution_request' AND e.content_size<=8388608
 FOR SHARE OF j,c,ws,e`

// normalizeScopeTxErr preserves genuine authorization/validation denials while
// converting any transient DB, serialization, or context error to ErrUnavailable.
func normalizeScopeTxErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, scope.ErrDenied) {
		return scope.ErrDenied
	}
	return scope.ErrUnavailable
}

// classifyScopeQueryErr preserves fail-closed denial only when the locked row or
// authorization tuple is genuinely absent; transient DB errors (e.g. SQLSTATE
// 40P01/40001, connection resets, timeouts) stay retryable (ErrUnavailable).
func classifyScopeQueryErr(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return scope.ErrDenied
	}
	return scope.ErrUnavailable
}

func readSavedChildClaim(ctx context.Context, tx sqlExecutor, claim storage.ContentClaim) (storage.HTTPActionInput, error) {
	identity, err := workloadidentity.Certificate(claim.PeerCertificate)
	if err != nil || len(claim.FenceToken) != 32 {
		return storage.HTTPActionInput{}, scope.ErrDenied
	}
	var original storage.HTTPActionInput
	if err := tx.QueryRow(ctx, savedChildClaimSQL, claim.ClaimID, claim.ExecutionID, claim.Generation, identity, claim.FenceToken).Scan(&original.Payload, &original.ProjectID, &original.ActorID, &original.TenantID, &original.ProjectionProjectID, &original.ClaimID, &original.LeaseEpoch, &original.Deadline); err != nil {
		return storage.HTTPActionInput{}, classifyScopeQueryErr(err)
	}
	if !original.ProjectID.Valid() || !original.ActorID.Valid() || original.TenantID == "" || len(original.Payload) == 0 || len(original.Payload) > 8388608 {
		return storage.HTTPActionInput{}, scope.ErrDenied
	}
	return original, nil
}
func (repo *ExecutionChildScopesRepository) originalSavedChildRoot(ctx context.Context, tx sqlExecutor, original storage.HTTPActionInput, claim storage.ContentClaim) (scope.OwningDefinition, error) {
	var input runtimev1.AgentExecutionInputV1
	if proto.Unmarshal(original.Payload, &input) != nil {
		return scope.OwningDefinition{}, scope.ErrDenied
	}
	source, err := repo.readOriginalRootSourceUnderOriginalAccess(ctx, tx, original)
	if err != nil {
		return scope.OwningDefinition{}, err
	}
	return scope.OwningDefinition{ExecutionID: claim.ExecutionID, Generation: claim.Generation, SourceReference: &source.Reference, OriginalSource: &source, ThreadID: httpapp.RootGraphThread(original.TenantID, original.ProjectID, original.ProjectionProjectID, input.GetThreadId()), TenantID: original.TenantID, ResourceProjectID: original.ProjectID, ProjectionProjectID: original.ProjectionProjectID, ActorID: original.ActorID, RootInputSHA256: scope.Digest(original.Payload), ApplicationID: source.Reference.ApplicationID, VersionID: source.Reference.VersionID, FrozenDefinitionSHA256: source.Reference.SourceDefinitionSHA256, YAMLSHA256: source.Reference.YAMLSHA256, Instructions: source.Instructions, PreRedemptionVersion: bytes.Clone(source.PreRedemptionVersion)}, nil
}
func savedChildMatchesClaim(wire scope.Wire, original storage.HTTPActionInput, claim storage.ContentClaim) bool {
	return wire.ExecutionID == claim.ExecutionID && wire.Generation == claim.Generation && wire.TenantID == original.TenantID && wire.ResourceProjectID == original.ProjectID && wire.ProjectionProjectID == original.ProjectionProjectID && wire.ActorID == original.ActorID && wire.RootInputSHA256 == scope.Digest(original.Payload)
}
func readSavedChildWire(ctx context.Context, tx sqlExecutor, claim storage.ContentClaim, reference scope.Reference) (scope.Wire, []byte, error) {
	if reference.Validate() != nil {
		return scope.Wire{}, nil, scope.ErrDenied
	}
	var raw []byte
	var digest string
	err := tx.QueryRow(ctx, `SELECT canonical_wire,digest_sha256 FROM elitea_runtime.execution_saved_child_scopes WHERE execution_id=$1 AND generation=$2 AND scope_id=$3 AND revision=$4 AND state='active' FOR SHARE`, claim.ExecutionID, claim.Generation, reference.ScopeID, reference.Revision).Scan(&raw, &digest)
	if err != nil {
		return scope.Wire{}, nil, classifyScopeQueryErr(err)
	}
	wire, err := scope.DecodeWire(raw)
	if err != nil || wire.Reference() != reference || scope.Digest(raw) != digest {
		return scope.Wire{}, nil, scope.ErrDenied
	}
	return wire, raw, nil
}

// Caller tx is mandatory. Neither a selector nor a Worker checkpoint is a grant.
func (repo *ExecutionChildScopesRepository) ReadRegisteredSavedChild(ctx context.Context, tx sqlExecutor, claim storage.ContentClaim, reference scope.Reference, purpose scope.Purpose, owningThreadID string) (scope.OwningDefinition, error) {
	if repo == nil || tx == nil || !purpose.Valid() || !repo.purposes[purpose] {
		return scope.OwningDefinition{}, scope.ErrDenied
	}
	original, err := readSavedChildClaim(ctx, tx, claim)
	if err != nil {
		return scope.OwningDefinition{}, err
	}
	return repo.readRegistered(ctx, tx, claim, original, reference, &purpose, owningThreadID)
}

// ReadRegisteredSavedChildScope implements storage.SavedChildScopeReader by
// verifying the claim, active scope row, ancestor chain, and captured member
// inside a single transaction.
func (repo *ExecutionChildScopesRepository) ReadRegisteredSavedChildScope(ctx context.Context, claim storage.ContentClaim, reference scope.Reference, purpose scope.Purpose, owningThreadID string) (scope.OwningDefinition, error) {
	if repo == nil || repo.store == nil || !purpose.Valid() || !repo.purposes[purpose] {
		return scope.OwningDefinition{}, scope.ErrDenied
	}
	var owner scope.OwningDefinition
	// Use default read-write TxOptions (matching http_action_effects.go):
	// ReadRegisteredSavedChild locks the claim, scope, and captured definition
	// rows with SELECT ... FOR SHARE, which PostgreSQL rejects inside READ ONLY
	// transactions with SQLSTATE 25006.
	err := repo.store.WithinTx(ctx, pgx.TxOptions{}, func(tx sqlExecutor) error {
		var err error
		owner, err = repo.ReadRegisteredSavedChild(ctx, tx, claim, reference, purpose, owningThreadID)
		return err
	})
	if err != nil {
		return scope.OwningDefinition{}, normalizeScopeTxErr(err)
	}
	return owner, nil
}

// This same-package port is called only after the actual Main owner has locked
// and verified its current access (Worker claim, or signed Supervisor job grant).
// It consumes that owner's original Main input inside the same transaction;
// it neither fabricates a Worker certificate nor creates a new read authority.
func (repo *ExecutionChildScopesRepository) readRegisteredSavedChildUnderOriginalAccess(ctx context.Context, tx sqlExecutor, executionID string, generation uint64, original storage.HTTPActionInput, reference scope.Reference, purpose scope.Purpose, owningThreadID string) (scope.OwningDefinition, error) {
	if repo == nil || tx == nil || !purpose.Valid() || !repo.purposes[purpose] || executionID == "" || generation == 0 {
		return scope.OwningDefinition{}, scope.ErrDenied
	}
	return repo.readRegistered(ctx, tx, storage.ContentClaim{ExecutionID: executionID, Generation: generation}, original, reference, &purpose, owningThreadID)
}
func (repo *ExecutionChildScopesRepository) readRegistered(ctx context.Context, tx sqlExecutor, claim storage.ContentClaim, original storage.HTTPActionInput, reference scope.Reference, purpose *scope.Purpose, thread string) (scope.OwningDefinition, error) {
	root, err := repo.originalSavedChildRoot(ctx, tx, original, claim)
	if err != nil {
		return scope.OwningDefinition{}, err
	}
	owner, _, err := repo.readRegisteredWithRootAndChain(ctx, tx, claim, original, root, reference, purpose, thread)
	return owner, err
}

func (repo *ExecutionChildScopesRepository) readRegisteredWithRootAndChain(ctx context.Context, tx sqlExecutor, claim storage.ContentClaim, original storage.HTTPActionInput, root scope.OwningDefinition, reference scope.Reference, purpose *scope.Purpose, thread string) (scope.OwningDefinition, []scope.Wire, error) {
	wire, raw, err := readSavedChildWire(ctx, tx, claim, reference)
	if err != nil {
		return scope.OwningDefinition{}, nil, err
	}
	if !savedChildMatchesClaim(wire, original, claim) || purpose != nil && !wire.Allows(*purpose) {
		return scope.OwningDefinition{}, nil, scope.ErrDenied
	}
	member, err := wire.Member(thread)
	if err != nil {
		return scope.OwningDefinition{}, nil, err
	}
	chain := []scope.Wire{wire}
	ancestors := []scope.Reference{}
	seen := map[string]bool{wire.ScopeID: true}
	current := wire
	for current.Parent != nil {
		if len(ancestors) == scope.MaxAncestors || seen[current.Parent.ScopeID] {
			return scope.OwningDefinition{}, nil, scope.ErrDenied
		}
		seen[current.Parent.ScopeID] = true
		parent, _, err := readSavedChildWire(ctx, tx, claim, *current.Parent)
		if err != nil {
			return scope.OwningDefinition{}, nil, err
		}
		if !savedChildMatchesClaim(parent, original, claim) {
			return scope.OwningDefinition{}, nil, scope.ErrDenied
		}
		if _, err = parent.Member(current.Family.ParentThreadID); err != nil {
			return scope.OwningDefinition{}, nil, scope.ErrDenied
		}
		chain = append(chain, parent)
		ancestors = append(ancestors, *current.Parent)
		current = parent
	}
	if err := verifyDelegatedLaunchChainTx(ctx, tx, chain); err != nil {
		return scope.OwningDefinition{}, nil, err
	}
	if current.Family.ParentThreadID != root.ThreadID {
		return scope.OwningDefinition{}, nil, scope.ErrDenied
	}
	var definition []byte
	if err := tx.QueryRow(ctx, `SELECT d.definition_bytes FROM elitea_runtime.execution_saved_child_definitions m JOIN elitea_runtime.execution_captured_definitions d USING(resource_project_id,application_id,version_id,definition_sha256) WHERE m.execution_id=$1 AND m.generation=$2 AND m.scope_id=$3 AND m.member_path=$4 AND m.graph_thread_id=$5 AND m.definition_sha256=$6 AND m.resource_project_id=$7 FOR SHARE OF m,d`, claim.ExecutionID, claim.Generation, reference.ScopeID, member.MemberPath, member.ThreadID, member.FrozenDefinitionSHA256, original.ProjectID).Scan(&definition); err != nil {
		return scope.OwningDefinition{}, nil, classifyScopeQueryErr(err)
	}
	capturedSource, err := readCapturedRootSource(ctx, tx, *member.SourceReference, original.ProjectID, original.ActorID)
	if err != nil {
		return scope.OwningDefinition{}, nil, normalizeScopeTxErr(err)
	}
	if capturedSource.Reference.ApplicationID != member.ApplicationID || capturedSource.Reference.VersionID != member.VersionID || capturedSource.Reference.YAMLSHA256 != member.YAMLSHA256 {
		return scope.OwningDefinition{}, nil, scope.ErrDenied
	}
	owner, err := wire.OwningDefinition(raw, definition, thread, ancestors)
	if err != nil {
		return scope.OwningDefinition{}, nil, err
	}
	owner.OriginalSource = &capturedSource
	return owner, chain, nil
}

// Per-(execution_id, generation) caps on registered saved-child scopes to
// bound database row/byte amplification from a single live claim.
const (
	maxSavedChildScopesPerExecution     int64  = 256
	maxSavedChildScopeBytesPerExecution int64  = 8 * 1024 * 1024
	maxSavedChildGraphStep              uint64 = 100000
)

func (repo *ExecutionChildScopesRepository) prepareSavedChildRegistrationTx(ctx context.Context, tx sqlExecutor, claim storage.ContentClaim, original storage.HTTPActionInput, request scope.Registration) (scope.OwningDefinition, scope.Wire, error) {
	root, err := repo.originalSavedChildRoot(ctx, tx, original, claim)
	if err != nil {
		return scope.OwningDefinition{}, scope.Wire{}, err
	}
	parent := root
	var parentChain []scope.Wire
	if request.Parent != nil {
		parent, parentChain, err = repo.readRegisteredWithRootAndChain(ctx, tx, claim, original, root, *request.Parent, nil, request.Family.ParentThreadID)
		if err != nil {
			return scope.OwningDefinition{}, scope.Wire{}, err
		}
		// M1 / SEC-PR2-01: enforce ancestor MemberPath allowance across all kinds,
		// require node allowance for graph/fan-out kinds, restrict nested
		// agent_native registrations strictly to non-pipeline parents, and
		// restrict nested orchestrator_launch strictly to orchestrator_launch parents.
		if !parentMemberPathAllowed(parent) {
			return scope.OwningDefinition{}, scope.Wire{}, scope.ErrDenied
		}
		switch request.Family.Kind {
		case "agent_native":
			if isPipeline, ok := savedChildIsPipeline(parent.PreRedemptionVersion); !ok || isPipeline {
				return scope.OwningDefinition{}, scope.Wire{}, scope.ErrDenied
			}
		case "orchestrator_launch":
			if parent.Family.Kind != "orchestrator_launch" || parent.Family.DelegatedLaunch == nil || parent.MemberPath != "" {
				return scope.OwningDefinition{}, scope.Wire{}, scope.ErrDenied
			}
		default:
			if !parent.AllowsNode(request.Family.NodeID) {
				return scope.OwningDefinition{}, scope.Wire{}, scope.ErrDenied
			}
		}
	}
	if parent.ThreadID != request.Family.ParentThreadID {
		return scope.OwningDefinition{}, scope.Wire{}, scope.ErrDenied
	}
	var launchReceipt *delegatedLaunchReceipt
	if request.Family.Kind == "orchestrator_launch" {
		if request.Family.DelegatedLaunch == nil || request.Selected.MemberPath != "" {
			return scope.OwningDefinition{}, scope.Wire{}, scope.ErrDenied
		}
		receipt, err := readDelegatedLaunchReceiptTx(ctx, tx, claim.ExecutionID, claim.Generation, request.Family.DelegatedLaunch.LaunchID)
		if err != nil {
			return scope.OwningDefinition{}, scope.Wire{}, err
		}
		if receipt.State != "admitted" ||
			receipt.DigestSHA256 != request.Family.DelegatedLaunch.DigestSHA256 ||
			receipt.ResourceProjectID != original.ProjectID ||
			receipt.ProjectionProjectID != original.ProjectionProjectID ||
			receipt.ActorID != original.ActorID ||
			receipt.RootInputSHA256 != scope.Digest(original.Payload) ||
			receipt.ApplicationID != request.Selected.ApplicationID ||
			receipt.VersionID != request.Selected.VersionID ||
			receipt.DefinitionSHA256 != request.Selected.FrozenDefinitionSHA256 ||
			receipt.CallID != request.Family.OriginalCallID ||
			scope.Digest([]byte(receipt.BatchEventID)) != request.Family.OriginalBatchSHA256 ||
			receipt.Ordinal != request.Family.Ordinal ||
			receipt.ArgumentsSHA256 != request.Family.InputSHA256 ||
			request.Family.ChildThreadID != scope.OrchestratorLaunchChildThread(parent.ThreadID, receipt.LaunchID, receipt.DigestSHA256) ||
			int(receipt.Depth)+maxRequestedMemberDepth(request.Members) > scope.MaxMemberPathTiers {
			return scope.OwningDefinition{}, scope.Wire{}, scope.ErrDenied
		}
		if request.Parent == nil {
			if parent.ThreadID != root.ThreadID || receipt.ParentLaunchID != "" || receipt.Depth != 1 {
				return scope.OwningDefinition{}, scope.Wire{}, scope.ErrDenied
			}
		} else if receipt.ParentLaunchID != parent.Family.DelegatedLaunch.LaunchID || receipt.Depth < 2 {
			return scope.OwningDefinition{}, scope.Wire{}, scope.ErrDenied
		}
		launchReceipt = &receipt
	} else {
		if verifyCapturedSavedToolFamily(root, parent, request.Family) != nil {
			return scope.OwningDefinition{}, scope.Wire{}, scope.ErrDenied
		}
		// Enforce cumulative cross-scope depth <= MaxMemberPathTiers across
		// all parent-chained scopes (orchestrator_launch and static chains).
		if request.Parent != nil {
			enclosingDepth, err := enclosingScopeStaticDepthFromChainTx(ctx, tx, claim, parentChain, parent.MemberPath)
			if err != nil {
				return scope.OwningDefinition{}, scope.Wire{}, err
			}
			memberDepth := maxRequestedMemberDepth(request.Members)
			hop := 0
			if request.Family.Kind == "agent_native" || request.Family.Kind == "agent_graph" {
				hop = 1
			} else if (request.Family.Kind == "map_item" || request.Family.Kind == "parallel_branch") && memberDepth == 0 {
				// Direct-owned nested fan-out (e.g. code/http/db) adds no
				// MemberPath tier, so charge one hop to refuse effective depth 7
				// while preserving valid 5 + 0 + 1 = 6 ETL shapes.
				hop = 1
			}
			if enclosingDepth+hop+memberDepth > scope.MaxMemberPathTiers {
				return scope.OwningDefinition{}, scope.Wire{}, scope.ErrDenied
			}
		} else if request.Family.Kind == "agent_graph" || request.Family.Kind == "agent_native" {
			// A root agent_graph/agent_native scope places its selected child at
			// MemberPath == "", so entering it already consumes one hop.
			if 1+maxRequestedMemberDepth(request.Members) > scope.MaxMemberPathTiers {
				return scope.OwningDefinition{}, scope.Wire{}, scope.ErrDenied
			}
		}
	}
	candidate := scope.Wire{SchemaVersion: scope.Schema, Revision: 1, ExecutionID: claim.ExecutionID, Generation: claim.Generation, TenantID: original.TenantID, ResourceProjectID: original.ProjectID, ProjectionProjectID: original.ProjectionProjectID, ActorID: original.ActorID, RootInputSHA256: scope.Digest(original.Payload), Parent: request.Parent, Family: request.Family, Selected: request.Selected, RequestedPurposes: append([]scope.Purpose(nil), request.Purposes...)}
	parentAllowed := map[scope.Purpose]bool{}
	if request.Parent != nil {
		for _, p := range parent.Purposes {
			parentAllowed[p] = true
		}
	}
	for _, purpose := range request.Purposes {
		if repo.purposes[purpose] && (request.Parent == nil || parentAllowed[purpose]) &&
			(launchReceipt == nil || launchAllowsPurpose(launchReceipt.AllowedPurposes, purpose)) {
			candidate.Purposes = append(candidate.Purposes, purpose)
		}
	}
	// SEC-5E4-01: NestedDB executes directly from Worker after scope
	// verification rather than proxying through a Main action RPC, so
	// fail closed without committing or returning a scope when NestedDB
	// was requested but disallowed by operator policy or parent narrowing.
	if slices.Contains(request.Purposes, scope.NestedDB) && !candidate.Allows(scope.NestedDB) {
		return scope.OwningDefinition{}, scope.Wire{}, scope.ErrDenied
	}
	candidate.ScopeID = candidate.OccurrenceID()
	return parent, candidate, nil
}

func sameSavedChildInput(a, b storage.HTTPActionInput) bool {
	return a.ProjectID == b.ProjectID &&
		a.ProjectionProjectID == b.ProjectionProjectID &&
		a.ActorID == b.ActorID &&
		a.TenantID == b.TenantID &&
		bytes.Equal(a.Payload, b.Payload)
}

func (repo *ExecutionChildScopesRepository) replaySavedChildTx(ctx context.Context, tx sqlExecutor, claim storage.ContentClaim, original storage.HTTPActionInput, request scope.Registration, stored []byte) (scope.Wire, error) {
	existing, err := scope.DecodeWire(stored)
	if err != nil || !savedChildMatchesClaim(existing, original, claim) || !sameSavedChildRegistration(existing, request) {
		return scope.Wire{}, scope.ErrDenied
	}
	if slices.Contains(request.Purposes, scope.NestedDB) && !existing.Allows(scope.NestedDB) {
		return scope.Wire{}, scope.ErrDenied
	}
	// Every ancestor is rechecked. A mutable version is never re-fetched on replay.
	if _, err = repo.readRegistered(ctx, tx, claim, original, existing.Reference(), nil, existing.Family.ChildThreadID); err != nil {
		return scope.Wire{}, err
	}
	return existing, nil
}

func (repo *ExecutionChildScopesRepository) RegisterSavedChild(ctx context.Context, claim storage.ContentClaim, request scope.Registration) (scope.Wire, error) {
	if repo == nil || repo.catalog == nil || request.Validate() != nil || request.Family.GraphStep > maxSavedChildGraphStep {
		return scope.Wire{}, scope.ErrDenied
	}
	var (
		preOriginal  storage.HTTPActionInput
		preParent    scope.OwningDefinition
		preCandidate scope.Wire
		replayed     bool
		result       scope.Wire
	)
	// Phase 1: validate claim, RUNNING state, parent chain, and check replay
	// or caps without holding pg_advisory_xact_lock or claim locks across
	// CaptureSavedChildCatalog (which may call ReadFrozenSavedChildVersion in
	// its own pooled Serializable transaction).
	err := repo.store.WithinTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx sqlExecutor) error {
		original, err := readSavedChildClaim(ctx, tx, claim)
		if err != nil {
			return err
		}
		var running bool
		if err := tx.QueryRow(ctx, `SELECT state='RUNNING' FROM elitea_runtime.execution_jobs WHERE execution_id=$1 AND generation=$2`, claim.ExecutionID, claim.Generation).Scan(&running); err != nil {
			return classifyScopeQueryErr(err)
		}
		if !running {
			return scope.ErrDenied
		}
		parent, candidate, err := repo.prepareSavedChildRegistrationTx(ctx, tx, claim, original, request)
		if err != nil {
			return err
		}
		var stored []byte
		existingErr := tx.QueryRow(ctx, `SELECT canonical_wire FROM elitea_runtime.execution_saved_child_scopes WHERE execution_id=$1 AND generation=$2 AND scope_id=$3`, claim.ExecutionID, claim.Generation, candidate.ScopeID).Scan(&stored)
		if existingErr == nil {
			existing, err := repo.replaySavedChildTx(ctx, tx, claim, original, request, stored)
			if err != nil {
				return err
			}
			result = existing
			replayed = true
			return nil
		}
		if !errors.Is(existingErr, pgx.ErrNoRows) {
			return scope.ErrUnavailable
		}
		var scopeCount, scopeBytes int64
		if err := tx.QueryRow(ctx, `SELECT count(*),COALESCE(sum(octet_length(canonical_wire)),0) FROM elitea_runtime.execution_saved_child_scopes WHERE execution_id=$1 AND generation=$2`, claim.ExecutionID, claim.Generation).Scan(&scopeCount, &scopeBytes); err != nil {
			return scope.ErrUnavailable
		}
		if scopeCount >= maxSavedChildScopesPerExecution || scopeBytes >= maxSavedChildScopeBytesPerExecution {
			return scope.ErrDenied
		}
		preOriginal = original
		preParent = parent
		preCandidate = candidate
		return nil
	})
	if err != nil {
		return scope.Wire{}, normalizeScopeTxErr(err)
	}
	if replayed {
		return result, nil
	}

	// Phase 2: fetch immutable frozen catalog and parse YAML outside any DB
	// transaction or advisory lock so pooled Serializable reads cannot form an
	// AB-BA deadlock with FOR SHARE/FOR UPDATE claim locks.
	captured, err := repo.catalog.CaptureSavedChildCatalog(ctx, claim, preOriginal, preParent, request)
	if err != nil {
		return scope.Wire{}, normalizeScopeTxErr(err)
	}

	// Phase 3: serialize writes under pg_advisory_xact_lock with the original
	// lock order (FOR SHARE OF j,c,ws,e -> pg_advisory_xact_lock), re-verifying
	// claim, RUNNING state, ancestors, and caps before INSERT.
	err = repo.store.WithinTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx sqlExecutor) error {
		original, err := readSavedChildClaim(ctx, tx, claim)
		if err != nil {
			return err
		}
		if !sameSavedChildInput(original, preOriginal) {
			return scope.ErrDenied
		}
		// Registration dispatch requires RUNNING; SUSPENDED is read-only recovery.
		var running bool
		if err := tx.QueryRow(ctx, `SELECT state='RUNNING' FROM elitea_runtime.execution_jobs WHERE execution_id=$1 AND generation=$2`, claim.ExecutionID, claim.Generation).Scan(&running); err != nil {
			return classifyScopeQueryErr(err)
		}
		if !running {
			return scope.ErrDenied
		}
		// Serialize same-(execution_id, generation) registrations with a
		// transaction-scoped advisory lock so concurrent fan-out children keep
		// linearizable scope/byte caps and idempotent replay without PG SSI
		// 40001 aborts or execution_jobs write-lock contention.
		if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('elitea.saved_child_scope:' || $1 || ':' || ($2::bigint)::text, 0))`, claim.ExecutionID, claim.Generation); err != nil {
			return scope.ErrUnavailable
		}
		var stored []byte
		existingErr := tx.QueryRow(ctx, `SELECT canonical_wire FROM elitea_runtime.execution_saved_child_scopes WHERE execution_id=$1 AND generation=$2 AND scope_id=$3 FOR UPDATE`, claim.ExecutionID, claim.Generation, preCandidate.ScopeID).Scan(&stored)
		if existingErr == nil {
			existing, err := repo.replaySavedChildTx(ctx, tx, claim, original, request, stored)
			if err != nil {
				return err
			}
			result = existing
			return nil
		}
		if !errors.Is(existingErr, pgx.ErrNoRows) {
			return scope.ErrUnavailable
		}
		var scopeCount, scopeBytes int64
		if err := tx.QueryRow(ctx, `SELECT count(*),COALESCE(sum(octet_length(canonical_wire)),0) FROM elitea_runtime.execution_saved_child_scopes WHERE execution_id=$1 AND generation=$2`, claim.ExecutionID, claim.Generation).Scan(&scopeCount, &scopeBytes); err != nil {
			return scope.ErrUnavailable
		}
		if scopeCount >= maxSavedChildScopesPerExecution || scopeBytes >= maxSavedChildScopeBytesPerExecution {
			return scope.ErrDenied
		}
		parent, candidate, err := repo.prepareSavedChildRegistrationTx(ctx, tx, claim, original, request)
		if err != nil {
			return err
		}
		if candidate.ScopeID != preCandidate.ScopeID ||
			parent.ApplicationID != preParent.ApplicationID ||
			parent.VersionID != preParent.VersionID ||
			parent.FrozenDefinitionSHA256 != preParent.FrozenDefinitionSHA256 ||
			!bytes.Equal(parent.PreRedemptionVersion, preParent.PreRedemptionVersion) {
			return scope.ErrDenied
		}
		candidate.Members = slices.Clone(captured.Members)
		ownedFanout := request.Family.Kind == "map_item" || request.Family.Kind == "parallel_branch"
		for i, member := range candidate.Members {
			if ownedFanout && member.MemberPath == "" && parent.SourceReference != nil &&
				member.ApplicationID == parent.ApplicationID && member.VersionID == parent.VersionID &&
				member.FrozenDefinitionSHA256 == parent.FrozenDefinitionSHA256 {
				refCopy := *parent.SourceReference
				candidate.Members[i].SourceReference = &refCopy
				continue
			}
			source, err := readCapturedSavedChildSource(ctx, tx, original, claim, member.ApplicationID, member.VersionID, member.FrozenDefinitionSHA256)
			if err != nil {
				return err
			}
			candidate.Members[i].SourceReference = &source.Reference
		}
		candidate.Canonicalize()
		raw := candidate.CanonicalBytes()
		if _, err = scope.DecodeWire(raw); err != nil {
			return err
		}
		if scopeBytes+int64(len(raw)) > maxSavedChildScopeBytesPerExecution {
			return scope.ErrDenied
		}
		// Recheck expiry after locked ancestor/source reads; no insert is authorized by an old read.
		if _, err = readSavedChildClaim(ctx, tx, claim); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO elitea_runtime.execution_saved_child_scopes(execution_id,generation,scope_id,revision,digest_sha256,canonical_wire,parent_scope_id,state,registration_claim_id,registration_lease_epoch) VALUES($1,$2,$3,1,$4,$5,$6,'active',$7,$8) ON CONFLICT(execution_id,generation,scope_id) DO NOTHING`, claim.ExecutionID, claim.Generation, candidate.ScopeID, candidate.Reference().DigestSHA256, raw, parentScopeID(request.Parent), original.ClaimID, original.LeaseEpoch)
		if err != nil {
			return scope.ErrUnavailable
		}
		if tag.RowsAffected() != 1 {
			return scope.ErrDenied
		}
		total := 0
		for _, member := range candidate.Members {
			definition := captured.Definitions[member.FrozenDefinitionSHA256]
			total += len(definition)
			if total > scope.MaxCatalogBytes || scope.FrozenDefinitionDigest(original.ProjectID, member.ApplicationID, member.VersionID, definition) != member.FrozenDefinitionSHA256 {
				return scope.ErrDenied
			}
			if err = captureMainDefinition(ctx, tx, original.ProjectID, member.ApplicationID, member.VersionID, member.FrozenDefinitionSHA256, definition); err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, `INSERT INTO elitea_runtime.execution_saved_child_definitions(execution_id,generation,scope_id,member_path,graph_thread_id,resource_project_id,application_id,version_id,definition_sha256,yaml_sha256) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, claim.ExecutionID, claim.Generation, candidate.ScopeID, member.MemberPath, member.ThreadID, original.ProjectID, member.ApplicationID, member.VersionID, member.FrozenDefinitionSHA256, member.YAMLSHA256); err != nil {
				return scope.ErrUnavailable
			}
		}
		result = candidate
		return nil
	})
	return result, normalizeScopeTxErr(err)
}
func parentScopeID(reference *scope.Reference) any {
	if reference == nil {
		return nil
	}
	return reference.ScopeID
}
func sameSavedChildRegistration(wire scope.Wire, request scope.Registration) bool {
	expected := scope.Registration{SchemaVersion: wire.SchemaVersion, Parent: wire.Parent, Family: wire.Family, Selected: wire.Selected, Purposes: wire.RequestedPurposes}
	for _, member := range wire.Members {
		expected.Members = append(expected.Members, scope.RequestedMember{MemberPath: member.MemberPath, ThreadID: member.ThreadID, FrozenDefinitionSHA256: member.FrozenDefinitionSHA256})
	}
	// Lists are canonicalized on both sides; nothing outside exact membership is accepted.
	canonical := func(value scope.Registration) []byte {
		probe := scope.Wire{Family: value.Family, Purposes: value.Purposes}
		probe.Canonicalize()
		value.Family = probe.Family
		value.Purposes = probe.Purposes
		// Requested member order is immaterial; member bytes and names are not.
		sort.Slice(value.Members, func(i, j int) bool { return value.Members[i].MemberPath < value.Members[j].MemberPath })
		raw, _ := json.Marshal(value)
		return raw
	}
	return bytes.Equal(canonical(expected), canonical(request))
}

// Only the authenticated registration path admits a capture. Consumers never
// turn these fields into permission; they read the immutable Main row instead.
func verifyCapturedSavedToolFamily(root, parent scope.OwningDefinition, family scope.OriginalFamily) error {
	if family.Kind == "map_item" || family.Kind == "parallel_branch" {
		if !storage.FanoutCodeChildThread(family.Kind, family.ChildThreadID, root.ThreadID) ||
			family.ChildThreadID == parent.ThreadID ||
			strings.Contains(family.ChildThreadID, "/") {
			return scope.ErrDenied
		}
		return nil
	}
	if family.Kind != "agent_graph" && family.Kind != "agent_native" {
		return scope.ErrDenied
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(family.OriginalLineageWireB64)
	if err != nil || len(raw) == 0 || len(raw) > 12288 || base64.StdEncoding.EncodeToString(raw) != family.OriginalLineageWireB64 {
		return scope.ErrDenied
	}
	var lineage struct {
		Schema    string `json:"schema"`
		Batch     string `json:"original_batch_event_id"`
		Ordinal   uint32 `json:"original_ordinal"`
		Call      string `json:"parent_call_id"`
		Tool      string `json:"tool_name"`
		Arguments string `json:"arguments_digest"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&lineage) != nil || decoder.Decode(new(any)) != io.EOF {
		return scope.ErrDenied
	}
	canonical, _ := json.Marshal(lineage)
	if !bytes.Equal(canonical, raw) || lineage.Schema != "elitea.pipeline.tool-call.v1" || lineage.Ordinal < 1 || lineage.Ordinal > 16 || lineage.Ordinal != family.Ordinal || lineage.Call != family.OriginalCallID || scope.Digest([]byte(lineage.Batch)) != family.OriginalBatchSHA256 || lineage.Arguments != family.InputSHA256 || lineage.Tool == "" || family.Kind == "agent_native" && lineage.Tool != family.NodeID {
		return scope.ErrDenied
	}
	// The declaration owns the selected application. A captured name must be the
	// generated selected-ID name, not another same-named editable alias.
	selected, err := storage.SavedChildEdge(parent.PreRedemptionVersion, family, parent.ResourceProjectID)
	if err != nil || lineage.Tool != storage.SavedApplicationCallName(selected.ApplicationID, selected.VersionID) {
		return scope.ErrDenied
	}
	hash := sha256.New()
	_, _ = hash.Write([]byte("elitea.pipeline.static-tool-thread.v1\x00"))
	_, _ = hash.Write([]byte(root.ThreadID))
	_, _ = hash.Write(raw)
	expectedStatic := root.ThreadID + "/static-v1:" + hex.EncodeToString(hash.Sum(nil))
	if family.ChildThreadID == expectedStatic {
		return nil
	}
	// Fan-out member Agent calling a saved pipeline tool runs on a durable
	// `/pt1:` nested thread derived from the member Agent's thread + lineage.
	if family.Kind == "agent_native" && parent.ThreadID != root.ThreadID {
		expectedDurable := durableToolPipelineThread(parent.ThreadID, lineage.Batch, lineage.Ordinal, lineage.Call, lineage.Tool, lineage.Arguments)
		if family.ChildThreadID == expectedDurable {
			return nil
		}
	}
	// Graph Agent node running a saved pipeline runs on ADK's `<parent>/<node>` subgraph thread.
	if family.Kind == "agent_graph" && storage.SavedCodeChildThread(parent.ThreadID, family.NodeID, family.ChildThreadID) {
		return nil
	}
	return scope.ErrDenied
}

// durableToolPipelineThread mirrors Worker `tool_pipeline_threads.rs::tool_pipeline_thread`.
func durableToolPipelineThread(agentThread, batch string, ordinal uint32, call, tool, arguments string) string {
	var ord [8]byte
	binary.BigEndian.PutUint64(ord[:], uint64(ordinal))
	hash := sha256.New()
	_, _ = hash.Write([]byte("elitea.pipeline.tool-thread.v1\x00"))
	for _, field := range [][]byte{[]byte(agentThread), []byte(batch), ord[:], []byte(call), []byte(tool), []byte(arguments)} {
		var length [8]byte
		binary.BigEndian.PutUint64(length[:], uint64(len(field)))
		_, _ = hash.Write(length[:])
		_, _ = hash.Write(field)
	}
	return agentThread + "/pt1:" + base64.RawURLEncoding.EncodeToString(hash.Sum(nil))
}

func wireMemberByPath(wire scope.Wire, memberPath string) (scope.Member, bool) {
	for _, member := range wire.Members {
		if member.MemberPath == memberPath {
			return member, true
		}
	}
	return scope.Member{}, false
}

func memberAllowsNode(member scope.Member, node string) bool {
	for _, allowed := range member.AllowedNodeIDs {
		if allowed == node {
			return true
		}
	}
	return false
}

func parentMemberPathAllowed(parent scope.OwningDefinition) bool {
	parentWire, err := scope.DecodeWire(parent.CanonicalWire)
	if err != nil {
		return false
	}
	if parent.MemberPath == "" {
		_, ok := wireMemberByPath(parentWire, "")
		return ok
	}
	ancPath := ""
	for _, seg := range strings.Split(parent.MemberPath, "/") {
		ancMember, ok := wireMemberByPath(parentWire, ancPath)
		if !ok || !memberAllowsNode(ancMember, seg) {
			return false
		}
		if ancPath == "" {
			ancPath = seg
		} else {
			ancPath += "/" + seg
		}
	}
	return true
}

func savedChildIsPipeline(raw []byte) (bool, bool) {
	var version struct {
		AgentType string `json:"agent_type"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &version) != nil {
		return false, false
	}
	return version.AgentType == "pipeline", true
}

func (repo *ExecutionChildScopesRepository) WithSavedChildCatalog(catalog storage.SavedChildCatalogSource) *ExecutionChildScopesRepository {
	if repo == nil {
		return nil
	}
	copy := *repo
	copy.catalog = catalog
	return &copy
}

// AllowsPurpose reports whether purpose is enabled in this repository's operator policy.
func (repo *ExecutionChildScopesRepository) AllowsPurpose(purpose scope.Purpose) bool {
	return repo != nil && purpose.Valid() && repo.purposes[purpose]
}

// AllowedPurposes returns the sorted operator-policy purpose allowlist.
func (repo *ExecutionChildScopesRepository) AllowedPurposes() []scope.Purpose {
	if repo == nil || len(repo.purposes) == 0 {
		return nil
	}
	out := make([]scope.Purpose, 0, len(repo.purposes))
	for purpose, allowed := range repo.purposes {
		if allowed && purpose.Valid() {
			out = append(out, purpose)
		}
	}
	slices.Sort(out)
	return out
}

// HasCatalog reports whether a Main-owned SavedChildCatalogSource is attached.
func (repo *ExecutionChildScopesRepository) HasCatalog() bool {
	return repo != nil && repo.catalog != nil
}
