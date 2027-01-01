package repos

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"gopkg.in/yaml.v3"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	chatdiscoveryapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/chatdiscovery"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/foldervisibility"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applicationcomposition"
	scope "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executionchildscope"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/guardrails"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

// RootBudgetStore reads stored RootBudgetEnvelopeV1 rows for commandbus dispatch.
type RootBudgetStore struct {
	pool *pgxpool.Pool
}

// NewRootBudgetStore constructs a RootBudgetStore backed by pool.
func NewRootBudgetStore(pool *pgxpool.Pool) (*RootBudgetStore, error) {
	if pool == nil {
		return nil, errors.New("root budget store: pool is required")
	}
	return &RootBudgetStore{pool: pool}, nil
}

// WorkerRootBudget implements commandbus.RootBudgetResolver.
// Returns (nil, nil) when no root budget was recorded for the command's root
// execution, leaving non-orchestrator commands byte-identical.
func (s *RootBudgetStore) WorkerRootBudget(
	ctx context.Context,
	command *runtimev1.WorkerCommandV1,
) (*runtimev1.RootBudgetEnvelopeV1, error) {
	if s == nil || s.pool == nil || command == nil {
		return nil, nil
	}
	rootID := command.GetRootExecutionId()
	if rootID == "" {
		return nil, nil
	}
	var (
		maxTokens          int64
		maxCostMicros      int64
		maxChildSpawns     int32
		usedChildSpawns    int32
		maxDelegationDepth int32
		hardDeadline       time.Time
	)
	err := s.pool.QueryRow(ctx, `
SELECT max_tokens, max_cost_micros, max_child_spawns, used_child_spawns, max_delegation_depth, hard_deadline
FROM elitea_runtime.execution_root_budgets
WHERE root_execution_id = $1`, rootID).Scan(
		&maxTokens, &maxCostMicros, &maxChildSpawns, &usedChildSpawns, &maxDelegationDepth, &hardDeadline,
	)
	if errors.Is(err, pgx.ErrNoRows) || undefinedTable(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read root budget envelope: %w", err)
	}
	return &runtimev1.RootBudgetEnvelopeV1{
		RootExecutionId:    rootID,
		MaxTotalTokens:     uint64(max(maxTokens, 1)),
		MaxTotalCostMicros: uint64(max(maxCostMicros, 0)),
		HardDeadlineUnixMs: hardDeadline.UTC().UnixMilli(),
		MaxChildSpawns:     uint32(max(maxChildSpawns-usedChildSpawns, 0)),
		MaxDelegationDepth: uint32(max(maxDelegationDepth, 1)),
	}, nil
}

// OrchestratorCapabilitiesRepository serves Stage 1/2/3 capability discovery
// and delegated launch admission for unpinned Orchestrator turns.
type OrchestratorCapabilitiesRepository struct {
	pool            *pgxpool.Pool
	projects        projectStore
	allowedPurposes []scope.Purpose
	retiredLookup   func(context.Context, lifecycleQuerier, objectids.ProjectID, []objectids.ApplicationID) (map[objectids.ApplicationID]bool, error)
	accessResolver  func(context.Context, string, objectids.UserID) (foldervisibility.Access, error)
	clock           func() time.Time
	suspensions     SuspensionChecker
	toolkits        *chatdiscoveryapp.ToolkitRules
}

// WithToolkitRules makes toolkits findable in the mode that has them. Without
// it none is.
func (r *OrchestratorCapabilitiesRepository) WithToolkitRules(rules *chatdiscoveryapp.ToolkitRules) *OrchestratorCapabilitiesRepository {
	if r != nil {
		r.toolkits = rules
	}
	return r
}

// WithAllowedPurposes configures the operator policy ceiling recorded in
// execution_delegated_launches.allowed_purposes (unset = empty, fail closed).
func (r *OrchestratorCapabilitiesRepository) WithAllowedPurposes(enabled []scope.Purpose) *OrchestratorCapabilitiesRepository {
	if r == nil {
		return nil
	}
	copyPurposes := make([]scope.Purpose, 0, len(enabled))
	for _, p := range enabled {
		if p.Valid() && !slices.Contains(copyPurposes, p) {
			copyPurposes = append(copyPurposes, p)
		}
	}
	slices.Sort(copyPurposes)
	r.allowedPurposes = copyPurposes
	return r
}

var (
	_ agentexecutionapp.Stage1CapabilityReader        = (*OrchestratorCapabilitiesRepository)(nil)
	_ agentexecutionapp.OrchestratorCapabilityBackend = (*OrchestratorCapabilitiesRepository)(nil)
)

// NewOrchestratorCapabilitiesRepository constructs the repository.
func NewOrchestratorCapabilitiesRepository(
	pool *pgxpool.Pool,
) (*OrchestratorCapabilitiesRepository, error) {
	projects, err := newPostgresProjectStore(pool)
	if err != nil {
		return nil, err
	}
	return &OrchestratorCapabilitiesRepository{pool: pool, projects: projects}, nil
}

type orchestratorVersionDetailsQuerier interface {
	ResolveCurrentApplicationVersionDetails(
		context.Context,
		sqlcgen.ResolveCurrentApplicationVersionDetailsParams,
	) (sqlcgen.ResolveCurrentApplicationVersionDetailsRow, error)
}

func (r *OrchestratorCapabilitiesRepository) resolveAccess(
	ctx context.Context,
	schema string,
	actorUserID objectids.UserID,
) (foldervisibility.Access, error) {
	if _, ok := auth.UserFromContext(ctx); ok {
		return foldervisibility.Resolve(ctx, r.pool, schema)
	}
	if !actorUserID.Valid() {
		return foldervisibility.Access{}, foldervisibility.ErrIdentity
	}
	var state int32
	err := r.pool.QueryRow(ctx, `SELECT CASE
 WHEN to_regclass($1) IS NOT NULL AND to_regclass($2) IS NOT NULL AND to_regclass($3) IS NOT NULL THEN 1
 WHEN to_regclass($3) IS NULL THEN 0 ELSE -1 END::integer`,
		schema+".entity_folders", schema+".social_folder_items", schema+".folder_access_overrides").Scan(&state)
	if err != nil {
		return foldervisibility.Access{}, err
	}
	if state < 0 {
		return foldervisibility.Access{}, foldervisibility.ErrPartialProjection
	}
	return foldervisibility.Access{ActorID: actorUserID, FolderRestrictions: state == 1}, nil
}

func (r *OrchestratorCapabilitiesRepository) resolveAccessOrPropagate(
	ctx context.Context,
	schema string,
	actorUserID objectids.UserID,
) (foldervisibility.Access, error) {
	var (
		access foldervisibility.Access
		err    error
	)
	if r.accessResolver != nil {
		access, err = r.accessResolver(ctx, schema, actorUserID)
	} else {
		access, err = r.resolveAccess(ctx, schema, actorUserID)
	}
	if err != nil {
		if errors.Is(err, foldervisibility.ErrIdentity) {
			return foldervisibility.Access{}, agentexecutionapp.ErrCapabilityNotFound
		}
		return foldervisibility.Access{}, err
	}
	return access, nil
}

func (r *OrchestratorCapabilitiesRepository) checkRetired(
	ctx context.Context,
	projectID objectids.ProjectID,
	appIDs []objectids.ApplicationID,
) (map[objectids.ApplicationID]bool, error) {
	if r.retiredLookup != nil {
		return r.retiredLookup(ctx, r.pool, projectID, appIDs)
	}
	return retiredAgents(ctx, r.pool, projectID, appIDs)
}

func (r *OrchestratorCapabilitiesRepository) nowUTC() time.Time {
	if r.clock != nil {
		return r.clock().UTC()
	}
	return time.Now().UTC()
}

// ListActorVisibleCapabilities loads all actor-visible agents, pipelines,
// skills (excluding disable-model-invocation), and toolkits in projectID.
func (r *OrchestratorCapabilitiesRepository) ListActorVisibleCapabilities(
	ctx context.Context,
	projectID objectids.ProjectID,
	actorUserID objectids.UserID,
) ([]agentexecutionapp.CapabilityEntry, error) {
	if !projectID.Valid() || !actorUserID.Valid() {
		return nil, foldervisibility.ErrIdentity
	}
	schema, err := tenantSchema(projectID.String())
	if err != nil {
		return nil, err
	}
	access, err := r.resolveAccess(ctx, schema, actorUserID)
	if err != nil {
		return nil, err
	}
	var entries []agentexecutionapp.CapabilityEntry
	err = r.projects.WithinProjectTx(
		ctx,
		projectID,
		pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly},
		func(tx sqlExecutor) error {
			apps, err := listVisibleApplicationCapabilities(ctx, tx, schema, projectID, access)
			if err != nil {
				return err
			}
			entries = append(entries, apps...)

			skills, err := listVisibleSkillCapabilities(ctx, tx, schema, projectID, access)
			if err != nil {
				return err
			}
			entries = append(entries, skills...)

			toolkits, err := listVisibleToolkitCapabilities(ctx, tx, schema, access)
			if err != nil {
				return err
			}
			entries = append(entries, toolkits...)
			return nil
		},
	)
	if err != nil {
		return nil, err
	}
	return r.withoutSuspended(ctx, projectID, entries)
}

// SearchCapabilities searches actor-visible capabilities with relevance ranking.
func (r *OrchestratorCapabilitiesRepository) SearchCapabilities(
	ctx context.Context,
	req agentexecutionapp.SearchCapabilitiesRequest,
) (agentexecutionapp.SearchCapabilitiesOutcome, error) {
	if req.Mode.Governed() {
		return r.searchCapabilitiesByWords(ctx, req)
	}
	entries, err := r.ListActorVisibleCapabilities(ctx, req.ProjectID, req.ActorUserID)
	if err != nil {
		return agentexecutionapp.SearchCapabilitiesOutcome{}, err
	}
	items, total := agentexecutionapp.FilterAndRankCapabilities(entries, req)
	return agentexecutionapp.SearchCapabilitiesOutcome{
		Items:         items,
		TotalMatching: total,
	}, nil
}

// DescribeCapability loads bounded Stage 2 metadata inside a read tx, returning
// uniform ErrCapabilityNotFound for foreign, hidden, or missing entities.
func (r *OrchestratorCapabilitiesRepository) DescribeCapability(
	ctx context.Context,
	req agentexecutionapp.DescribeCapabilityRequest,
) (agentexecutionapp.DescribeCapabilityOutcome, error) {
	schema, err := tenantSchema(req.ProjectID.String())
	if err != nil {
		return agentexecutionapp.DescribeCapabilityOutcome{}, agentexecutionapp.ErrCapabilityNotFound
	}
	if err := r.describeSuspended(ctx, req); err != nil {
		return agentexecutionapp.DescribeCapabilityOutcome{}, err
	}
	access, err := r.resolveAccessOrPropagate(ctx, schema, req.ActorUserID)
	if err != nil {
		return agentexecutionapp.DescribeCapabilityOutcome{}, err
	}
	var rule findableApplications
	var toolkits findableToolkits
	if req.Mode.Governed() {
		if rule, err = r.findable(ctx, schema, req.ProjectID, access); err != nil {
			return agentexecutionapp.DescribeCapabilityOutcome{}, err
		}
		toolkits = findToolkits(ctx, r.toolkits, schema, req.ProjectID, access, req.Mode)
	}
	var outcome agentexecutionapp.DescribeCapabilityOutcome
	err = r.projects.WithinProjectTx(
		ctx,
		req.ProjectID,
		pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly},
		func(tx sqlExecutor) error {
			if req.Mode.Governed() {
				if req.Kind == "toolkit" {
					var err error
					outcome, err = toolkits.describe(ctx, tx, req)
					return err
				}
				if req.Kind != "agent" && req.Kind != "pipeline" {
					return agentexecutionapp.ErrCapabilityNotFound
				}
				version, err := rule.version(ctx, tx, req.Kind, req.ID, req.VersionID)
				if err != nil {
					return err
				}
				picked := req
				picked.VersionID = objectids.ObjectID(version)
				outcome, err = describeApplicationCapability(ctx, tx, schema, picked, access)
				return err
			}
			switch req.Kind {
			case "agent", "pipeline":
				var err error
				outcome, err = describeApplicationCapability(ctx, tx, schema, req, access)
				return err
			case "skill":
				var err error
				outcome, err = describeSkillCapability(ctx, tx, schema, req, access)
				return err
			case "toolkit":
				var err error
				outcome, err = describeToolkitCapability(ctx, tx, schema, req, access)
				return err
			default:
				return agentexecutionapp.ErrCapabilityNotFound
			}
		},
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return agentexecutionapp.DescribeCapabilityOutcome{}, agentexecutionapp.ErrCapabilityNotFound
		}
		return agentexecutionapp.DescribeCapabilityOutcome{}, err
	}
	return outcome, nil
}

// AdmitDelegatedLaunch verifies RBAC, folder visibility, retired state,
// composition acyclicity/depth, delegation grants, and toolkit bounds inside
// the admission transaction. When claim/lineage fields are supplied, it also
// verifies a live unreleased claim + active workload session + RUNNING job,
// derives depth and ancestors server-side from parent_launch_id, captures the
// frozen definition atomically, and inserts an immutable
// execution_delegated_launches receipt row.
func (r *OrchestratorCapabilitiesRepository) AdmitDelegatedLaunch(
	ctx context.Context,
	req agentexecutionapp.AdmitDelegatedLaunchRequest,
) (agentexecutionapp.AdmitDelegatedLaunchOutcome, error) {
	schema, err := tenantSchema(req.ProjectID.String())
	if err != nil {
		return agentexecutionapp.AdmitDelegatedLaunchOutcome{}, agentexecutionapp.ErrCapabilityNotFound
	}
	// The kill switch, live: a stopped agent is not started as a child. The
	// refusal comes before any other check, so the launch of a stopped agent
	// answers the same whatever else is wrong with it.
	launchSubject := safety.Subject{ProjectID: req.ProjectID, ApplicationID: objectids.ApplicationID(req.ID)}
	if refused, err := r.checkLaunchSuspension(ctx, launchSubject); err != nil {
		return agentexecutionapp.AdmitDelegatedLaunchOutcome{}, err
	} else if refused != nil {
		return *refused, nil
	}
	hasReceiptRequest := req.ClaimID != "" || len(req.FenceToken) > 0 ||
		req.ParentLaunchID != "" || req.CallID != "" || req.BatchEventID != "" ||
		req.Ordinal != 0 || req.ArgumentsSHA256 != ""
	var claim storage.ContentClaim
	if hasReceiptRequest {
		if !boundedLaunchText(req.ClaimID, 256) || len(req.FenceToken) != 32 ||
			!boundedLaunchText(req.CallID, 1024) || !boundedLaunchText(req.BatchEventID, 1024) ||
			req.Ordinal < 1 || req.Ordinal > maxDelegatedLaunchOrdinal ||
			!scope.ValidDigest(req.ArgumentsSHA256) ||
			(req.ParentLaunchID != "" && !scope.ValidDigest(req.ParentLaunchID)) {
			return agentexecutionapp.AdmitDelegatedLaunchOutcome{
				Admitted:       false,
				RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
				RefusalMessage: "Valid claim, fence token, and launch lineage are required for delegated launch admission.",
			}, nil
		}
		if req.ParentGeneration == 0 {
			return agentexecutionapp.AdmitDelegatedLaunchOutcome{
				Admitted:       false,
				RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
				RefusalMessage: "Parent execution generation is required for delegated launch receipt admission.",
			}, nil
		}
		claim = storage.ContentClaim{
			ExecutionID:     strings.TrimSpace(req.ParentExecutionID),
			Generation:      req.ParentGeneration,
			ClaimID:         req.ClaimID,
			FenceToken:      req.FenceToken,
			PeerCertificate: req.PeerCertificate,
		}
	}
	access, err := r.resolveAccessOrPropagate(ctx, schema, req.ActorUserID)
	if err != nil {
		return agentexecutionapp.AdmitDelegatedLaunchOutcome{}, err
	}
	var rule findableApplications
	if req.Mode.Governed() {
		if rule, err = r.findable(ctx, schema, req.ProjectID, access); err != nil {
			return agentexecutionapp.AdmitDelegatedLaunchOutcome{}, err
		}
	}
	asked := req
	var outcome agentexecutionapp.AdmitDelegatedLaunchOutcome
	err = r.projects.WithinProjectTx(
		ctx,
		req.ProjectID,
		pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite},
		func(tx sqlExecutor) error {
			// The admission fence, first, as for a root run: a suspension that
			// was written after the gate's snapshot still refuses this launch,
			// or, if the launch commits first, stops the run it belongs to.
			if refused, err := r.fenceLaunch(ctx, tx, launchSubject); err != nil {
				return err
			} else if refused != nil {
				outcome = *refused
				return nil
			}
			var (
				claimInput    storage.HTTPActionInput
				rootInputSHA  string
				parentReceipt *delegatedLaunchReceipt
			)
			if hasReceiptRequest {
				var claimErr error
				claimInput, claimErr = readSavedChildClaim(ctx, tx, claim)
				if claimErr != nil {
					if errors.Is(claimErr, scope.ErrDenied) {
						outcome = agentexecutionapp.AdmitDelegatedLaunchOutcome{
							Admitted:       false,
							RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
							RefusalMessage: "Execution claim is expired, released, or unauthorized for delegated launch.",
						}
						return nil
					}
					return fmt.Errorf("verify execution claim for delegated launch: %w", claimErr)
				}
				if claimInput.ProjectID != req.ProjectID || claimInput.ActorID != req.ActorUserID {
					outcome = agentexecutionapp.AdmitDelegatedLaunchOutcome{
						Admitted:       false,
						RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
						RefusalMessage: "Execution claim does not match the requested project or actor.",
					}
					return nil
				}
				var running bool
				if err := tx.QueryRow(ctx, `SELECT state='RUNNING' FROM elitea_runtime.execution_jobs WHERE execution_id=$1 AND generation=$2`, claim.ExecutionID, claim.Generation).Scan(&running); err != nil {
					return fmt.Errorf("check execution RUNNING state for delegated launch: %w", err)
				}
				if !running {
					outcome = agentexecutionapp.AdmitDelegatedLaunchOutcome{
						Admitted:       false,
						RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
						RefusalMessage: "Parent execution must be RUNNING to admit a delegated launch.",
					}
					return nil
				}
				rootInputSHA = scope.Digest(claimInput.Payload)
			}
			rootExecID, maxDelegationDepth, refusal, parentErr := verifyParentExecutionAndBudget(ctx, tx, req, r.nowUTC(), !hasReceiptRequest)
			if parentErr != nil {
				return parentErr
			}
			if refusal != nil {
				outcome = *refusal
				return nil
			}
			derivedDepth := uint32(1)
			derivedAncestors := []objectids.ApplicationID{}
			if hasReceiptRequest && req.ParentLaunchID != "" {
				// Walk the full parent_launch_id chain to root (bounded <= 6 hops,
				// cycle-guarded, FOR SHARE) so revoking any ancestor blocks launch.
				seenAnc := map[string]bool{}
				curID := req.ParentLaunchID
				var (
					directParent delegatedLaunchReceipt
					prevNode     *delegatedLaunchReceipt
				)
				for hop := 0; curID != ""; hop++ {
					if hop >= maxDelegatedLaunchDepth || seenAnc[curID] {
						outcome = agentexecutionapp.AdmitDelegatedLaunchOutcome{
							Admitted:       false,
							RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
							RefusalMessage: "Parent delegated launch chain is invalid or cyclic.",
						}
						return nil
					}
					seenAnc[curID] = true
					node, err := readDelegatedLaunchReceiptTx(ctx, tx, claim.ExecutionID, claim.Generation, curID)
					if err != nil {
						if errors.Is(err, scope.ErrDenied) {
							outcome = agentexecutionapp.AdmitDelegatedLaunchOutcome{
								Admitted:       false,
								RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
								RefusalMessage: "Parent delegated launch receipt is missing, revoked, or invalid.",
							}
							return nil
						}
						return fmt.Errorf("read parent delegated launch receipt: %w", err)
					}
					if node.State != "admitted" ||
						node.ResourceProjectID != req.ProjectID ||
						node.ProjectionProjectID != claimInput.ProjectionProjectID ||
						node.ActorID != req.ActorUserID ||
						node.RootInputSHA256 != rootInputSHA {
						outcome = agentexecutionapp.AdmitDelegatedLaunchOutcome{
							Admitted:       false,
							RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
							RefusalMessage: "Parent delegated launch receipt is unauthorized or revoked.",
						}
						return nil
					}
					if prevNode == nil {
						directParent = node
					} else {
						expectedPrevAnc := make([]objectids.ApplicationID, 0, len(node.AncestorIDs)+1)
						expectedPrevAnc = append(expectedPrevAnc, node.AncestorIDs...)
						expectedPrevAnc = append(expectedPrevAnc, node.ApplicationID)
						if prevNode.Depth != node.Depth+1 || !slices.Equal(prevNode.AncestorIDs, expectedPrevAnc) {
							outcome = agentexecutionapp.AdmitDelegatedLaunchOutcome{
								Admitted:       false,
								RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
								RefusalMessage: "Parent delegated launch receipt lineage is inconsistent.",
							}
							return nil
						}
					}
					nodeCopy := node
					prevNode = &nodeCopy
					curID = node.ParentLaunchID
				}
				if prevNode == nil || prevNode.Depth != 1 || len(prevNode.AncestorIDs) != 0 {
					outcome = agentexecutionapp.AdmitDelegatedLaunchOutcome{
						Admitted:       false,
						RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
						RefusalMessage: "Parent delegated launch chain does not terminate at a root receipt.",
					}
					return nil
				}
				effectiveMaxDepth := min(uint32(maxDelegationDepth), uint32(maxDelegatedLaunchDepth))
				if directParent.Depth >= effectiveMaxDepth {
					outcome = agentexecutionapp.AdmitDelegatedLaunchOutcome{
						Admitted:       false,
						RefusalCode:    agentexecutionapp.LaunchRefusalCompositionInvalid,
						RefusalMessage: applicationcomposition.RuntimeMessage,
					}
					return nil
				}
				parentReceipt = &directParent
				derivedDepth = directParent.Depth + 1
				derivedAncestors = make([]objectids.ApplicationID, 0, len(directParent.AncestorIDs)+1)
				derivedAncestors = append(derivedAncestors, directParent.AncestorIDs...)
				derivedAncestors = append(derivedAncestors, directParent.ApplicationID)
			}
			replayed := false
			if asked.Mode.Governed() {
				launchID := ""
				if hasReceiptRequest {
					launchID = delegatedLaunchID(
						claim.ExecutionID, claim.Generation, rootInputSHA,
						req.ParentLaunchID, req.CallID, req.BatchEventID, req.Ordinal,
					)
				}
				version, repeated, err := launchVersion(ctx, tx, rule, asked, claim.ExecutionID, launchID)
				if err != nil {
					return err
				}
				// The query below reads exactly this version.
				req.VersionID, replayed = objectids.ObjectID(version), repeated
			}
			var (
				appID     objectids.ApplicationID
				versionID objectids.ApplicationVersionID
				name      string
				agentType string
				metaJSON  []byte
			)
			query := fmt.Sprintf(`
SELECT a.id, av.id, a.name, av.agent_type, COALESCE(av.meta, '{}'::jsonb)
FROM %[1]s.applications AS a
JOIN %[1]s.application_versions AS av ON av.application_id = a.id
WHERE a.id = $1
  AND COALESCE(a.meta->>'system', '') = ''
  AND ($2::uuid = '00000000-0000-0000-0000-000000000000'::uuid OR av.id = $2::uuid)`, schema)
			args := []any{req.ID, req.VersionID}
			if access.FolderRestrictions {
				args = append(args, access.ActorID)
				query += fmt.Sprintf(`
  AND NOT EXISTS (
      SELECT 1
      FROM %[1]s.social_folder_items AS item
      JOIN %[1]s.folder_access_overrides AS access ON access.folder_id = item.folder_id
      WHERE item.entity IN ('agent', 'pipeline', 'application')
        AND item.entity_id = a.id
        AND access.user_id = $3
        AND access.access_level = 'no_access'
  )`, schema)
			}
			query += " ORDER BY (CASE WHEN av.name = 'latest' THEN 0 ELSE 1 END), av.created_at DESC, av.id DESC LIMIT 1"
			if err := tx.QueryRow(ctx, query, args...).Scan(&appID, &versionID, &name, &agentType, &metaJSON); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return agentexecutionapp.ErrCapabilityNotFound
				}
				return err
			}
			kind := "agent"
			if agentType == "pipeline" {
				kind = "pipeline"
			}
			if kind != req.Kind {
				return agentexecutionapp.ErrCapabilityNotFound
			}
			if slices.Contains(req.ActiveAncestorIDs, appID) || slices.Contains(derivedAncestors, appID) {
				outcome = agentexecutionapp.AdmitDelegatedLaunchOutcome{
					Admitted:       false,
					RefusalCode:    agentexecutionapp.LaunchRefusalCompositionInvalid,
					RefusalMessage: applicationcomposition.RuntimeMessage,
				}
				return nil
			}
			// Check retired state in elitea_lifecycle.agent_registry (fail closed on DB errors).
			retired, retErr := r.checkRetired(ctx, req.ProjectID, []objectids.ApplicationID{appID})
			if retErr != nil {
				return fmt.Errorf("check retired status for capability %s: %w", appID, retErr)
			}
			if retired[appID] {
				outcome = agentexecutionapp.AdmitDelegatedLaunchOutcome{
					Admitted:       false,
					RefusalCode:    agentexecutionapp.LaunchRefusalRetired,
					RefusalMessage: "The target agent or pipeline is retired and cannot be launched.",
				}
				return nil
			}
			// Composition cycle and depth check using dynamic MaxAgentTiers.
			compSource := newCompositionSource(tx, schema)
			compIdentity := applicationcomposition.Identity{ApplicationID: appID, VersionID: versionID}
			if err := applicationcomposition.Check(ctx, compSource, compIdentity, nil); err != nil {
				var boundErr *applicationcomposition.Violation
				if errors.As(err, &boundErr) {
					outcome = agentexecutionapp.AdmitDelegatedLaunchOutcome{
						Admitted:       false,
						RefusalCode:    agentexecutionapp.LaunchRefusalCompositionInvalid,
						RefusalMessage: applicationcomposition.RuntimeMessage,
					}
					return nil
				}
				return err
			}
			// The agents this launch puts into the run: the agent and the saved
			// agents attached below it. A stop of any of them stops the run.
			nestedApps, nestedComplete, nestedErr := launchNestedAgents(ctx, compSource, compIdentity)
			if nestedErr != nil {
				return nestedErr
			}
			if !nestedComplete {
				outcome = agentexecutionapp.AdmitDelegatedLaunchOutcome{
					Admitted:       false,
					RefusalCode:    agentexecutionapp.LaunchRefusalCompositionInvalid,
					RefusalMessage: applicationcomposition.RuntimeMessage,
				}
				return nil
			}
			if hasReceiptRequest {
				tiers, err := applicationcomposition.SubtreeTiers(ctx, compSource, []applicationcomposition.Identity{compIdentity})
				if err != nil {
					return err
				}
				effectiveMaxDepth := min(uint32(maxDelegationDepth), uint32(maxDelegatedLaunchDepth))
				if len(tiers) != 1 || tiers[0] == applicationcomposition.UnknownTiers ||
					(derivedDepth-1)+uint32(tiers[0]) > effectiveMaxDepth {
					outcome = agentexecutionapp.AdmitDelegatedLaunchOutcome{
						Admitted:       false,
						RefusalCode:    agentexecutionapp.LaunchRefusalCompositionInvalid,
						RefusalMessage: applicationcomposition.RuntimeMessage,
					}
					return nil
				}
			}
			// Load frozen application version details via sqlcgen.
			detailsQueries, ok := tx.(orchestratorVersionDetailsQuerier)
			if !ok {
				return errors.New("current application version details query is unavailable")
			}
			detailsRow, err := detailsQueries.ResolveCurrentApplicationVersionDetails(ctx, sqlcgen.ResolveCurrentApplicationVersionDetailsParams{
				ApplicationVersionID: versionID,
				ApplicationID:        appID,
			})
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return agentexecutionapp.ErrCapabilityNotFound
				}
				return err
			}
			// Check if any attached toolkit of the target is hidden from the actor.
			requiredTypes, toolkitRefusal, err := verifyAttachedToolkitsAccessibleTx(
				ctx, tx, schema, access, []byte(detailsRow.ApplicationVersionDetailsJson),
			)
			if err != nil {
				return err
			}
			if toolkitRefusal != nil {
				outcome = *toolkitRefusal
				return nil
			}
			var meta struct {
				DataClasses []string `json:"data_classes"`
			}
			_ = json.Unmarshal(metaJSON, &meta)
			grantJSON, grantDigest, grantRefusal, err := loadCalleeDelegationGrantsTx(ctx, tx, schema, req.ProjectID, appID, versionID, hasReceiptRequest)
			if err != nil {
				return err
			}
			if grantRefusal != nil {
				outcome = *grantRefusal
				return nil
			}
			if !hasReceiptRequest {
				if refusal, err := conversationLaunchRefusal(ctx, tx, req); err != nil || refusal != nil {
					if refusal != nil {
						outcome = *refusal
					}
					return err
				}
				var newUsedSpawns int32
				var newEpoch int64
				err = tx.QueryRow(ctx, `
UPDATE elitea_runtime.execution_root_budgets
SET used_child_spawns = used_child_spawns + 1,
    epoch = epoch + 1
WHERE root_execution_id = $1
  AND project_id = $2
  AND used_child_spawns < max_child_spawns
  AND hard_deadline > $3
RETURNING used_child_spawns, epoch`, rootExecID, req.ProjectID, r.nowUTC()).Scan(&newUsedSpawns, &newEpoch)
				if errors.Is(err, pgx.ErrNoRows) {
					outcome = agentexecutionapp.AdmitDelegatedLaunchOutcome{
						Admitted:       false,
						RefusalCode:    agentexecutionapp.LaunchRefusalBudgetExceeded,
						RefusalMessage: "The orchestrator execution deadline or spawn budget has expired.",
					}
					return nil
				}
				if err != nil {
					return fmt.Errorf("reserve orchestrator child spawn: %w", err)
				}
				if req.ParentGeneration > 0 {
					if err := recordNestedAgents(ctx, tx, strings.TrimSpace(req.ParentExecutionID),
						int64(req.ParentGeneration), req.ProjectID, nestedApps); err != nil {
						return err
					}
				}
				outcome = agentexecutionapp.AdmitDelegatedLaunchOutcome{
					Admitted:              true,
					ApplicationID:         appID,
					VersionID:             versionID,
					Kind:                  kind,
					Name:                  name,
					FrozenApplicationJSON: []byte(detailsRow.ApplicationVersionDetailsJson),
					GrantJSON:             grantJSON,
					RequiredToolkitTypes:  requiredTypes,
					RequiredDataClasses:   meta.DataClasses,
				}
				return nil
			}

			launchID := delegatedLaunchID(
				claim.ExecutionID, claim.Generation, rootInputSHA,
				req.ParentLaunchID, req.CallID, req.BatchEventID, req.Ordinal,
			)
			existing, found, existErr := lookupDelegatedLaunchReceiptTx(ctx, tx, claim.ExecutionID, claim.Generation, launchID)
			if existErr != nil {
				if errors.Is(existErr, scope.ErrDenied) {
					outcome = agentexecutionapp.AdmitDelegatedLaunchOutcome{
						Admitted:       false,
						RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
						RefusalMessage: "Delegated launch slot conflicts with an invalid or corrupted launch receipt.",
					}
					return nil
				}
				return fmt.Errorf("lookup existing delegated launch receipt: %w", existErr)
			}
			if found {
				if existing.State != "admitted" ||
					existing.ResourceProjectID != req.ProjectID ||
					existing.ProjectionProjectID != claimInput.ProjectionProjectID ||
					existing.ActorID != req.ActorUserID ||
					existing.RootInputSHA256 != rootInputSHA ||
					existing.ParentLaunchID != req.ParentLaunchID ||
					existing.ApplicationID != appID ||
					existing.VersionID != versionID ||
					existing.Kind != kind ||
					existing.CallID != req.CallID ||
					existing.BatchEventID != req.BatchEventID ||
					existing.Ordinal != req.Ordinal ||
					existing.ArgumentsSHA256 != req.ArgumentsSHA256 ||
					existing.GrantDigest != grantDigest {
					outcome = agentexecutionapp.AdmitDelegatedLaunchOutcome{
						Admitted:       false,
						RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
						RefusalMessage: "Delegated launch slot conflicts with an existing or revoked launch receipt.",
					}
					return nil
				}
				var storedDef []byte
				if err := tx.QueryRow(ctx, `SELECT definition_bytes FROM elitea_runtime.execution_captured_definitions WHERE resource_project_id=$1 AND application_id=$2 AND version_id=$3 AND definition_sha256=$4 FOR SHARE`,
					req.ProjectID, existing.ApplicationID, existing.VersionID, existing.DefinitionSHA256).Scan(&storedDef); err != nil {
					if errors.Is(err, pgx.ErrNoRows) {
						outcome = agentexecutionapp.AdmitDelegatedLaunchOutcome{
							Admitted:       false,
							RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
							RefusalMessage: "Captured definition for the delegated launch receipt is missing.",
						}
						return nil
					}
					return fmt.Errorf("read captured delegated launch definition: %w", err)
				}
				if scope.FrozenDefinitionDigest(req.ProjectID, existing.ApplicationID, existing.VersionID, storedDef) != existing.DefinitionSHA256 {
					outcome = agentexecutionapp.AdmitDelegatedLaunchOutcome{
						Admitted:       false,
						RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
						RefusalMessage: "Captured definition digest does not match the delegated launch receipt.",
					}
					return nil
				}
				if _, storedRefusal, err := verifyAttachedToolkitsAccessibleTx(ctx, tx, schema, access, storedDef); err != nil {
					return err
				} else if storedRefusal != nil {
					outcome = *storedRefusal
					return nil
				}
				if _, err := readSavedChildClaim(ctx, tx, claim); err != nil {
					if errors.Is(err, scope.ErrDenied) {
						outcome = agentexecutionapp.AdmitDelegatedLaunchOutcome{
							Admitted:       false,
							RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
							RefusalMessage: "Execution claim is expired, released, or unauthorized for delegated launch.",
						}
						return nil
					}
					return fmt.Errorf("recheck execution claim on launch replay: %w", err)
				}
				// Derive replay metadata strictly from immutable storedDef (never live
				// mutable version details) and re-intersect allowed purposes with
				// current operator policy (and parent receipt when nested).
				var parentPurposes []string
				if parentReceipt != nil {
					parentPurposes = parentReceipt.AllowedPurposes
				}
				replayOut, ok := replayOutcomeFromStoredDef(
					name, storedDef, existing, r.allowedPurposes, parentPurposes,
					grantJSON, existing.LaunchID, existing.DigestSHA256,
				)
				if !ok {
					outcome = agentexecutionapp.AdmitDelegatedLaunchOutcome{
						Admitted:       false,
						RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
						RefusalMessage: "Captured definition for the delegated launch receipt is invalid.",
					}
					return nil
				}
				outcome = replayOut
				return nil
			}

			// When not found on the current execution, check the verified
			// fanout_wake predecessor chain so a wake continuation replays an
			// already-admitted launch without double-charging spawns or reading
			// live draft edits. Revoked or conflicting predecessor slots fail closed.
			predReceipt, predFound, predErr := findPredecessorDelegatedLaunchTx(
				ctx, tx, claim.ExecutionID, req, appID, versionID, kind, parentReceipt, derivedAncestors,
			)
			if predErr != nil {
				if errors.Is(predErr, scope.ErrDenied) {
					outcome = agentexecutionapp.AdmitDelegatedLaunchOutcome{
						Admitted:       false,
						RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
						RefusalMessage: "Predecessor delegated launch receipt is invalid, conflicting, or cyclic.",
					}
					return nil
				}
				return fmt.Errorf("lookup predecessor delegated launch receipt: %w", predErr)
			}
			if predFound {
				if predReceipt.State != "admitted" ||
					predReceipt.ResourceProjectID != req.ProjectID ||
					predReceipt.ProjectionProjectID != claimInput.ProjectionProjectID ||
					predReceipt.ActorID != req.ActorUserID ||
					predReceipt.GrantDigest != grantDigest {
					outcome = agentexecutionapp.AdmitDelegatedLaunchOutcome{
						Admitted:       false,
						RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
						RefusalMessage: "Predecessor delegated launch receipt is revoked or unauthorized.",
					}
					return nil
				}
				var storedDef []byte
				if err := tx.QueryRow(ctx, `SELECT definition_bytes FROM elitea_runtime.execution_captured_definitions WHERE resource_project_id=$1 AND application_id=$2 AND version_id=$3 AND definition_sha256=$4 FOR SHARE`,
					req.ProjectID, predReceipt.ApplicationID, predReceipt.VersionID, predReceipt.DefinitionSHA256).Scan(&storedDef); err != nil {
					if errors.Is(err, pgx.ErrNoRows) {
						outcome = agentexecutionapp.AdmitDelegatedLaunchOutcome{
							Admitted:       false,
							RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
							RefusalMessage: "Captured definition for the predecessor delegated launch receipt is missing.",
						}
						return nil
					}
					return fmt.Errorf("read predecessor captured delegated launch definition: %w", err)
				}
				if scope.FrozenDefinitionDigest(req.ProjectID, predReceipt.ApplicationID, predReceipt.VersionID, storedDef) != predReceipt.DefinitionSHA256 {
					outcome = agentexecutionapp.AdmitDelegatedLaunchOutcome{
						Admitted:       false,
						RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
						RefusalMessage: "Captured definition digest does not match the predecessor delegated launch receipt.",
					}
					return nil
				}
				if _, storedRefusal, err := verifyAttachedToolkitsAccessibleTx(ctx, tx, schema, access, storedDef); err != nil {
					return err
				} else if storedRefusal != nil {
					outcome = *storedRefusal
					return nil
				}
				origSourceDef, srcErr := readPredecessorSourceDefinitionTx(ctx, tx, predReceipt)
				if srcErr != nil {
					if errors.Is(srcErr, scope.ErrDenied) {
						outcome = agentexecutionapp.AdmitDelegatedLaunchOutcome{
							Admitted:       false,
							RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
							RefusalMessage: "Original source definition for the predecessor delegated launch receipt is missing or invalid.",
						}
						return nil
					}
					return fmt.Errorf("read predecessor delegated launch source definition: %w", srcErr)
				}
				var parentPurposes []string
				if parentReceipt != nil {
					parentPurposes = parentReceipt.AllowedPurposes
				}
				replayPurposes := intersectReplayPurposes(predReceipt.AllowedPurposes, r.allowedPurposes, parentPurposes)
				if err := captureFrozenSavedChildVersionTx(ctx, tx, claimInput, claim, predReceipt.ApplicationID, predReceipt.VersionID, predReceipt.DefinitionSHA256, storedDef, origSourceDef); err != nil {
					if errors.Is(err, scope.ErrDenied) {
						outcome = agentexecutionapp.AdmitDelegatedLaunchOutcome{
							Admitted:       false,
							RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
							RefusalMessage: "Unable to atomically capture predecessor frozen delegated launch definition.",
						}
						return nil
					}
					return fmt.Errorf("capture predecessor frozen delegated launch definition: %w", err)
				}
				var budgetEpoch int64
				if err := tx.QueryRow(ctx, `
SELECT epoch
FROM elitea_runtime.execution_root_budgets
WHERE root_execution_id = $1
  AND project_id = $2
  AND hard_deadline > $3
FOR SHARE`, rootExecID, req.ProjectID, r.nowUTC()).Scan(&budgetEpoch); err != nil {
					if errors.Is(err, pgx.ErrNoRows) {
						return errDelegatedLaunchBudgetExceeded
					}
					return fmt.Errorf("read orchestrator budget epoch on wake replay: %w", err)
				}
				if _, err := readSavedChildClaim(ctx, tx, claim); err != nil {
					if errors.Is(err, scope.ErrDenied) {
						return errDelegatedLaunchClaimDenied
					}
					return fmt.Errorf("recheck execution claim before wake replay receipt insert: %w", err)
				}
				receipt := delegatedLaunchReceipt{
					ExecutionID:         claim.ExecutionID,
					Generation:          claim.Generation,
					LaunchID:            launchID,
					ParentLaunchID:      req.ParentLaunchID,
					ResourceProjectID:   req.ProjectID,
					ProjectionProjectID: claimInput.ProjectionProjectID,
					ActorID:             req.ActorUserID,
					RootInputSHA256:     rootInputSHA,
					ApplicationID:       predReceipt.ApplicationID,
					VersionID:           predReceipt.VersionID,
					Kind:                predReceipt.Kind,
					Depth:               derivedDepth,
					AncestorIDs:         derivedAncestors,
					DefinitionSHA256:    predReceipt.DefinitionSHA256,
					GrantDigest:         grantDigest,
					AllowedPurposes:     replayPurposes,
					BudgetEpoch:         budgetEpoch,
					CallID:              req.CallID,
					BatchEventID:        req.BatchEventID,
					Ordinal:             req.Ordinal,
					ArgumentsSHA256:     req.ArgumentsSHA256,
					State:               "admitted",
					AdmittedClaimID:     claimInput.ClaimID,
					AdmittedLeaseEpoch:  int64(claimInput.LeaseEpoch),
				}
				receipt.DigestSHA256 = delegatedLaunchDigest(receipt)
				if err := insertDelegatedLaunchReceiptTx(ctx, tx, receipt); err != nil {
					return err
				}
				if err := recordNestedAgents(ctx, tx, claim.ExecutionID, int64(claim.Generation), req.ProjectID, nestedApps); err != nil {
					return err
				}
				replayOut, ok := replayOutcomeFromStoredDef(
					name, storedDef, predReceipt, r.allowedPurposes, parentPurposes,
					grantJSON, receipt.LaunchID, receipt.DigestSHA256,
				)
				if !ok {
					return errDelegatedLaunchClaimDenied
				}
				outcome = replayOut
				return nil
			}

			if replayed {
				// The version came from a receipt that the checks above did not
				// find again: it is not the version of a new launch.
				return agentexecutionapp.ErrCapabilityNotFound
			}
			// A replay above is no new launch, so only a new one is counted.
			if refusal, err := conversationLaunchRefusal(ctx, tx, req); err != nil || refusal != nil {
				if refusal != nil {
					outcome = *refusal
				}
				return err
			}
			// Compute allowed purposes strictly as operator policy ∩ parent receipt.
			allowedPurposes := make([]string, 0, len(r.allowedPurposes))
			for _, p := range r.allowedPurposes {
				if parentReceipt == nil || launchAllowsPurpose(parentReceipt.AllowedPurposes, p) {
					allowedPurposes = append(allowedPurposes, string(p))
				}
			}
			sort.Strings(allowedPurposes)

			sourceBytes := []byte(detailsRow.ApplicationVersionDetailsJson)
			frozenBytes, freezeErr := storage.FreezeHTTPChildVersion(appID, versionID, sourceBytes)
			if freezeErr != nil {
				outcome = agentexecutionapp.AdmitDelegatedLaunchOutcome{
					Admitted:       false,
					RefusalCode:    agentexecutionapp.LaunchRefusalCompositionInvalid,
					RefusalMessage: applicationcomposition.RuntimeMessage,
				}
				return nil
			}
			defSHA256 := scope.FrozenDefinitionDigest(req.ProjectID, appID, versionID, frozenBytes)
			if err := captureFrozenSavedChildVersionTx(ctx, tx, claimInput, claim, appID, versionID, defSHA256, frozenBytes, sourceBytes); err != nil {
				if errors.Is(err, scope.ErrDenied) {
					outcome = agentexecutionapp.AdmitDelegatedLaunchOutcome{
						Admitted:       false,
						RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
						RefusalMessage: "Unable to atomically capture frozen delegated launch definition.",
					}
					return nil
				}
				return fmt.Errorf("capture frozen delegated launch definition: %w", err)
			}
			var newUsedSpawns int32
			var budgetEpoch int64
			err = tx.QueryRow(ctx, `
UPDATE elitea_runtime.execution_root_budgets
SET used_child_spawns = used_child_spawns + 1,
    epoch = epoch + 1
WHERE root_execution_id = $1
  AND project_id = $2
  AND used_child_spawns < max_child_spawns
  AND hard_deadline > $3
RETURNING used_child_spawns, epoch`, rootExecID, req.ProjectID, r.nowUTC()).Scan(&newUsedSpawns, &budgetEpoch)
			if errors.Is(err, pgx.ErrNoRows) {
				return errDelegatedLaunchBudgetExceeded
			}
			if err != nil {
				return fmt.Errorf("reserve orchestrator child spawn: %w", err)
			}
			// Recheck claim/session/deadline after lock waits before committing receipt.
			if _, err := readSavedChildClaim(ctx, tx, claim); err != nil {
				if errors.Is(err, scope.ErrDenied) {
					return errDelegatedLaunchClaimDenied
				}
				return fmt.Errorf("recheck execution claim before receipt insert: %w", err)
			}
			receipt := delegatedLaunchReceipt{
				ExecutionID:         claim.ExecutionID,
				Generation:          claim.Generation,
				LaunchID:            launchID,
				ParentLaunchID:      req.ParentLaunchID,
				ResourceProjectID:   req.ProjectID,
				ProjectionProjectID: claimInput.ProjectionProjectID,
				ActorID:             req.ActorUserID,
				RootInputSHA256:     rootInputSHA,
				ApplicationID:       appID,
				VersionID:           versionID,
				Kind:                kind,
				Depth:               derivedDepth,
				AncestorIDs:         derivedAncestors,
				DefinitionSHA256:    defSHA256,
				GrantDigest:         grantDigest,
				AllowedPurposes:     allowedPurposes,
				BudgetEpoch:         budgetEpoch,
				CallID:              req.CallID,
				BatchEventID:        req.BatchEventID,
				Ordinal:             req.Ordinal,
				ArgumentsSHA256:     req.ArgumentsSHA256,
				State:               "admitted",
				AdmittedClaimID:     claimInput.ClaimID,
				AdmittedLeaseEpoch:  int64(claimInput.LeaseEpoch),
			}
			receipt.DigestSHA256 = delegatedLaunchDigest(receipt)
			if err := insertDelegatedLaunchReceiptTx(ctx, tx, receipt); err != nil {
				return err
			}
			if err := recordNestedAgents(ctx, tx, claim.ExecutionID, int64(claim.Generation), req.ProjectID, nestedApps); err != nil {
				return err
			}
			outcome = agentexecutionapp.AdmitDelegatedLaunchOutcome{
				Admitted:               true,
				ApplicationID:          appID,
				VersionID:              versionID,
				Kind:                   kind,
				Name:                   name,
				FrozenApplicationJSON:  frozenBytes,
				GrantJSON:              grantJSON,
				RequiredToolkitTypes:   requiredTypes,
				RequiredDataClasses:    meta.DataClasses,
				LaunchID:               receipt.LaunchID,
				LaunchDigestSHA256:     receipt.DigestSHA256,
				DefinitionSHA256:       receipt.DefinitionSHA256,
				AdmittedDepth:          receipt.Depth,
				AllowedPurposes:        allowedPurposes,
				DurableThreadSupported: true,
			}
			return nil
		},
	)
	if err != nil {
		if errors.Is(err, errDelegatedLaunchBudgetExceeded) {
			return agentexecutionapp.AdmitDelegatedLaunchOutcome{
				Admitted:       false,
				RefusalCode:    agentexecutionapp.LaunchRefusalBudgetExceeded,
				RefusalMessage: "The orchestrator execution deadline or spawn budget has expired.",
			}, nil
		}
		if errors.Is(err, errDelegatedLaunchClaimDenied) {
			return agentexecutionapp.AdmitDelegatedLaunchOutcome{
				Admitted:       false,
				RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
				RefusalMessage: "Execution claim is expired, conflicted, or unauthorized for delegated launch.",
			}, nil
		}
		if errors.Is(err, agentexecutionapp.ErrCapabilityNotFound) {
			return agentexecutionapp.AdmitDelegatedLaunchOutcome{}, agentexecutionapp.ErrCapabilityNotFound
		}
		return agentexecutionapp.AdmitDelegatedLaunchOutcome{}, err
	}
	return outcome, nil
}

var (
	errDelegatedLaunchBudgetExceeded = errors.New("delegated launch budget exceeded")
	errDelegatedLaunchClaimDenied    = errors.New("delegated launch claim denied")
)

func verifyAttachedToolkitsAccessibleTx(
	ctx context.Context,
	tx sqlExecutor,
	schema string,
	access foldervisibility.Access,
	rawJSON []byte,
) ([]string, *agentexecutionapp.AdmitDelegatedLaunchOutcome, error) {
	var versionSnapshot struct {
		Tools []struct {
			ID   objectids.ToolkitID `json:"id"`
			Type string              `json:"type"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(rawJSON, &versionSnapshot); err != nil {
		return nil, &agentexecutionapp.AdmitDelegatedLaunchOutcome{
			Admitted:       false,
			RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
			RefusalMessage: "Application version definition is invalid.",
		}, nil
	}
	var toolkitIDs []objectids.ToolkitID
	toolkitTypeSet := map[string]struct{}{}
	for _, tool := range versionSnapshot.Tools {
		if tool.Type != "" && tool.Type != "application" {
			toolkitTypeSet[guardrails.CanonicalKey(tool.Type)] = struct{}{}
		}
		if tool.ID.Valid() && tool.Type != "application" {
			toolkitIDs = append(toolkitIDs, tool.ID)
		}
	}
	if access.FolderRestrictions && len(toolkitIDs) > 0 {
		var hiddenCount int64
		err := tx.QueryRow(ctx, fmt.Sprintf(`
SELECT COUNT(*)
FROM %[1]s.social_folder_items AS item
JOIN %[1]s.folder_access_overrides AS access ON access.folder_id = item.folder_id
WHERE item.entity IN ('toolkit', 'mcp')
  AND item.entity_id = ANY($1::uuid[])
  AND access.user_id = $2
  AND access.access_level = 'no_access'`, schema), toolkitIDs, access.ActorID).Scan(&hiddenCount)
		if err != nil {
			return nil, nil, err
		}
		if hiddenCount > 0 {
			return nil, &agentexecutionapp.AdmitDelegatedLaunchOutcome{
				Admitted:       false,
				RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
				RefusalMessage: "Required toolkit is hidden or outside the acting user's grant.",
			}, nil
		}
	}
	requiredTypes := make([]string, 0, len(toolkitTypeSet))
	for k := range toolkitTypeSet {
		requiredTypes = append(requiredTypes, k)
	}
	sort.Strings(requiredTypes)
	return requiredTypes, nil, nil
}

func readPredecessorSourceDefinitionTx(
	ctx context.Context,
	tx sqlExecutor,
	predReceipt delegatedLaunchReceipt,
) ([]byte, error) {
	var sourceWire, origSourceDef []byte
	err := tx.QueryRow(ctx, `
SELECT r.canonical_wire, s.definition_bytes
FROM elitea_runtime.execution_saved_child_captures c
JOIN elitea_runtime.execution_definition_source_refs r
  ON r.source_id = c.source_id AND r.digest_sha256 = c.source_digest_sha256
JOIN elitea_runtime.execution_captured_definitions s
  ON s.resource_project_id = r.resource_project_id
 AND s.application_id = r.application_id
 AND s.version_id = r.version_id
 AND s.definition_sha256 = r.definition_sha256
WHERE c.execution_id = $1 AND c.generation = $2
  AND c.application_id = $3 AND c.version_id = $4
  AND c.definition_sha256 = $5
  AND c.resource_project_id = $6 AND c.actor_id = $7
  AND c.root_input_sha256 = $8
  AND r.resource_project_id = c.resource_project_id
  AND r.actor_id = c.actor_id
  AND r.application_id = c.application_id
  AND r.version_id = c.version_id
FOR SHARE OF c, r, s`,
		predReceipt.ExecutionID,
		predReceipt.Generation,
		predReceipt.ApplicationID,
		predReceipt.VersionID,
		predReceipt.DefinitionSHA256,
		predReceipt.ResourceProjectID,
		predReceipt.ActorID,
		predReceipt.RootInputSHA256,
	).Scan(&sourceWire, &origSourceDef)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, scope.ErrDenied
		}
		return nil, err
	}
	var wire scope.SourceWire
	if json.Unmarshal(sourceWire, &wire) != nil || wire.ApplicationID != predReceipt.ApplicationID || wire.VersionID != predReceipt.VersionID {
		return nil, scope.ErrDenied
	}
	if _, err := scope.DecodeSourceWire(sourceWire, origSourceDef, wire.Reference(), predReceipt.ResourceProjectID, predReceipt.ActorID); err != nil {
		return nil, scope.ErrDenied
	}
	return origSourceDef, nil
}

func intersectReplayPurposes(existing []string, operator []scope.Purpose, parent []string) []string {
	out := make([]string, 0, len(existing))
	for _, p := range existing {
		if !slices.Contains(operator, scope.Purpose(p)) {
			continue
		}
		if parent != nil && !launchAllowsPurpose(parent, scope.Purpose(p)) {
			continue
		}
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func replayOutcomeFromStoredDef(
	fallbackName string,
	storedDef []byte,
	receipt delegatedLaunchReceipt,
	operatorPurposes []scope.Purpose,
	parentPurposes []string,
	grantJSON []byte,
	launchID string,
	launchDigest string,
) (agentexecutionapp.AdmitDelegatedLaunchOutcome, bool) {
	replayName := fallbackName
	var storedMeta struct {
		Name        string   `json:"name"`
		DataClasses []string `json:"data_classes"`
		Meta        struct {
			DataClasses []string `json:"data_classes"`
		} `json:"meta"`
		Tools []struct {
			Type string `json:"type"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(storedDef, &storedMeta); err != nil {
		return agentexecutionapp.AdmitDelegatedLaunchOutcome{}, false
	}
	if storedMeta.Name != "" {
		replayName = storedMeta.Name
	}
	replayTypeSet := map[string]struct{}{}
	for _, tool := range storedMeta.Tools {
		if tool.Type != "" && tool.Type != "application" {
			replayTypeSet[guardrails.CanonicalKey(tool.Type)] = struct{}{}
		}
	}
	replayTypes := make([]string, 0, len(replayTypeSet))
	for k := range replayTypeSet {
		replayTypes = append(replayTypes, k)
	}
	sort.Strings(replayTypes)
	replayDataClasses := storedMeta.DataClasses
	if len(replayDataClasses) == 0 {
		replayDataClasses = storedMeta.Meta.DataClasses
	}
	replayPurposes := intersectReplayPurposes(receipt.AllowedPurposes, operatorPurposes, parentPurposes)
	return agentexecutionapp.AdmitDelegatedLaunchOutcome{
		Admitted:               true,
		ApplicationID:          receipt.ApplicationID,
		VersionID:              receipt.VersionID,
		Kind:                   receipt.Kind,
		Name:                   replayName,
		FrozenApplicationJSON:  storedDef,
		GrantJSON:              grantJSON,
		RequiredToolkitTypes:   replayTypes,
		RequiredDataClasses:    replayDataClasses,
		LaunchID:               launchID,
		LaunchDigestSHA256:     launchDigest,
		DefinitionSHA256:       receipt.DefinitionSHA256,
		AdmittedDepth:          receipt.Depth,
		AllowedPurposes:        replayPurposes,
		DurableThreadSupported: true,
	}, true
}

// conversationLaunchRefusal refuses a launch when the conversation of the run
// has started MaxConversationLaunches agents and pipelines, counted from the
// receipts. One call counts once, and never against itself: a run that is
// delivered again or continued writes the receipt of the same call again.
func conversationLaunchRefusal(
	ctx context.Context, tx sqlExecutor, req agentexecutionapp.AdmitDelegatedLaunchRequest,
) (*agentexecutionapp.AdmitDelegatedLaunchOutcome, error) {
	if req.MaxConversationLaunches <= 0 {
		return nil, nil
	}
	var launches int
	if err := tx.QueryRow(ctx, `
SELECT count(DISTINCT (launch.call_id, launch.batch_event_id, launch.ordinal))
FROM elitea_runtime.agent_execution_jobs AS current_run
JOIN elitea_runtime.agent_execution_jobs AS run ON run.client_stream_id = current_run.client_stream_id
JOIN elitea_runtime.execution_delegated_launches AS launch
  ON launch.execution_id = run.execution_id AND launch.generation = run.generation
WHERE current_run.execution_id = $1
  AND current_run.generation = $2
  AND launch.resource_project_id = $3
  AND NOT (launch.call_id = $4 AND launch.batch_event_id = $5 AND launch.ordinal = $6)`,
		strings.TrimSpace(req.ParentExecutionID), int64(req.ParentGeneration), req.ProjectID,
		req.CallID, req.BatchEventID, int32(req.Ordinal)).Scan(&launches); err != nil {
		return nil, fmt.Errorf("count the launches of the conversation: %w", err)
	}
	if launches < req.MaxConversationLaunches {
		return nil, nil
	}
	return &agentexecutionapp.AdmitDelegatedLaunchOutcome{
		RefusalCode: agentexecutionapp.LaunchRefusalBudgetExceeded,
		RefusalMessage: agentexecutionapp.LimitReached + "this conversation can start no more agents or pipelines. " +
			"Answer with what you have, or tell the person to start a new conversation.",
	}, nil
}

func insertDelegatedLaunchReceiptTx(ctx context.Context, tx sqlExecutor, receipt delegatedLaunchReceipt) error {
	var parentPtr *string
	if receipt.ParentLaunchID != "" {
		parentPtr = &receipt.ParentLaunchID
	}
	tag, err := tx.Exec(ctx, `
INSERT INTO elitea_runtime.execution_delegated_launches (
    execution_id, generation, launch_id, digest_sha256, parent_launch_id,
    resource_project_id, projection_project_id, actor_id, root_input_sha256,
    application_id, version_id, kind, depth, ancestor_ids, definition_sha256,
    grant_digest, allowed_purposes, budget_epoch, call_id, batch_event_id,
    ordinal, arguments_sha256, state, admitted_claim_id, admitted_lease_epoch
) VALUES (
    $1, $2, $3, $4, $5,
    $6, $7, $8, $9,
    $10, $11, $12, $13, $14, $15,
    $16, $17, $18, $19, $20,
    $21, $22, 'admitted', $23, $24
) ON CONFLICT DO NOTHING`,
		receipt.ExecutionID, int64(receipt.Generation), receipt.LaunchID, receipt.DigestSHA256, parentPtr,
		receipt.ResourceProjectID, receipt.ProjectionProjectID, receipt.ActorID, receipt.RootInputSHA256,
		receipt.ApplicationID, receipt.VersionID, receipt.Kind, int16(receipt.Depth), receipt.AncestorIDs, receipt.DefinitionSHA256,
		receipt.GrantDigest, receipt.AllowedPurposes, receipt.BudgetEpoch, receipt.CallID, receipt.BatchEventID,
		int32(receipt.Ordinal), receipt.ArgumentsSHA256, receipt.AdmittedClaimID, receipt.AdmittedLeaseEpoch,
	)
	if err != nil {
		return fmt.Errorf("insert delegated launch receipt: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return errDelegatedLaunchClaimDenied
	}
	return nil
}

func verifyParentExecutionAndBudget(
	ctx context.Context,
	tx sqlExecutor,
	req agentexecutionapp.AdmitDelegatedLaunchRequest,
	now time.Time,
	enforceClientDepth bool,
) (string, int32, *agentexecutionapp.AdmitDelegatedLaunchOutcome, error) {
	parentID := strings.TrimSpace(req.ParentExecutionID)
	if parentID == "" {
		return "", 0, &agentexecutionapp.AdmitDelegatedLaunchOutcome{
			Admitted:       false,
			RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
			RefusalMessage: "Parent execution identity is required for delegated launch.",
		}, nil
	}
	var (
		actorID      string
		projectID    objectids.ProjectID
		state        string
		desiredState string
		rootExecID   string
	)
	err := tx.QueryRow(ctx, `
SELECT j.actor_id, j.resource_project_id, j.state, j.desired_state,
       COALESCE(
           (SELECT l.root_execution_id FROM elitea_runtime.run_chain_links AS l WHERE l.execution_id = j.execution_id LIMIT 1),
           j.execution_id
       )
FROM elitea_runtime.execution_jobs AS j
WHERE j.execution_id = $1
  AND ($2::bigint = 0 OR j.generation = $2::bigint)
ORDER BY j.generation DESC
LIMIT 1`, parentID, int64(req.ParentGeneration)).Scan(&actorID, &projectID, &state, &desiredState, &rootExecID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, &agentexecutionapp.AdmitDelegatedLaunchOutcome{
			Admitted:       false,
			RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
			RefusalMessage: "Parent execution was not found for delegation.",
		}, nil
	}
	if err != nil {
		return "", 0, nil, fmt.Errorf("verify parent execution: %w", err)
	}
	if projectID != req.ProjectID || actorID != req.ActorUserID.String() ||
		desiredState == "CANCELLED" ||
		state == "SUCCEEDED" || state == "FAILED" || state == "CANCELLED" || state == "QUARANTINED" {
		return "", 0, &agentexecutionapp.AdmitDelegatedLaunchOutcome{
			Admitted:       false,
			RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
			RefusalMessage: "Parent execution is unauthorized or no longer active.",
		}, nil
	}
	var (
		budgetProjectID    objectids.ProjectID
		maxChildSpawns     int32
		usedChildSpawns    int32
		maxDelegationDepth int32
		hardDeadline       time.Time
	)
	budgetErr := tx.QueryRow(ctx, `
SELECT project_id, max_child_spawns, used_child_spawns, max_delegation_depth, hard_deadline
FROM elitea_runtime.execution_root_budgets
WHERE root_execution_id = $1
FOR UPDATE`, rootExecID).Scan(&budgetProjectID, &maxChildSpawns, &usedChildSpawns, &maxDelegationDepth, &hardDeadline)
	if budgetErr != nil {
		if errors.Is(budgetErr, pgx.ErrNoRows) {
			return "", 0, &agentexecutionapp.AdmitDelegatedLaunchOutcome{
				Admitted:       false,
				RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
				RefusalMessage: "Parent execution does not have an active orchestrator root budget envelope.",
			}, nil
		}
		return "", 0, nil, fmt.Errorf("read execution root budget: %w", budgetErr)
	}
	if budgetProjectID != req.ProjectID {
		return "", 0, &agentexecutionapp.AdmitDelegatedLaunchOutcome{
			Admitted:       false,
			RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
			RefusalMessage: "Execution root budget belongs to a different project.",
		}, nil
	}
	if !now.Before(hardDeadline.UTC()) || maxChildSpawns <= 0 {
		return "", 0, &agentexecutionapp.AdmitDelegatedLaunchOutcome{
			Admitted:       false,
			RefusalCode:    agentexecutionapp.LaunchRefusalBudgetExceeded,
			RefusalMessage: "The orchestrator execution deadline or spawn budget has expired.",
		}, nil
	}
	if maxDelegationDepth <= 0 {
		return "", 0, &agentexecutionapp.AdmitDelegatedLaunchOutcome{
			Admitted:       false,
			RefusalCode:    agentexecutionapp.LaunchRefusalCompositionInvalid,
			RefusalMessage: applicationcomposition.RuntimeMessage,
		}, nil
	}
	if enforceClientDepth {
		if usedChildSpawns >= maxChildSpawns {
			return "", 0, &agentexecutionapp.AdmitDelegatedLaunchOutcome{
				Admitted:       false,
				RefusalCode:    agentexecutionapp.LaunchRefusalBudgetExceeded,
				RefusalMessage: "The orchestrator execution deadline or spawn budget has expired.",
			}, nil
		}
		effectiveCallerDepth := max(req.CurrentDepth, uint32(len(req.ActiveAncestorIDs)))
		if effectiveCallerDepth >= uint32(maxDelegationDepth) {
			return "", 0, &agentexecutionapp.AdmitDelegatedLaunchOutcome{
				Admitted:       false,
				RefusalCode:    agentexecutionapp.LaunchRefusalCompositionInvalid,
				RefusalMessage: applicationcomposition.RuntimeMessage,
			}, nil
		}
	}
	return rootExecID, maxDelegationDepth, nil, nil
}

func loadCalleeDelegationGrantsTx(
	ctx context.Context,
	tx sqlExecutor,
	schema string,
	projectID objectids.ProjectID,
	calleeID objectids.ApplicationID,
	calleeVersionID objectids.ApplicationVersionID,
	enforce bool,
) ([]byte, string, *agentexecutionapp.AdmitDelegatedLaunchOutcome, error) {
	rows, err := tx.Query(ctx, fmt.Sprintf(`
SELECT id, caller_entity_id, callee_entity_id, edge_kind, callee_version_id,
       grant_set, digest, state, governed, proposed_by, approved_by, second_approver_required
FROM %s.delegation_grants
WHERE project_id = $1
  AND callee_entity_id = $2
  AND state IN ('approved', 'stale')
ORDER BY seq DESC
LIMIT 65`, schema), projectID, calleeID)
	if err != nil {
		if undefinedTable(err) {
			if enforce {
				return nil, "", &agentexecutionapp.AdmitDelegatedLaunchOutcome{
					Admitted:       false,
					RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
					RefusalMessage: "Delegation grant store is unavailable for enforced launch admission.",
				}, nil
			}
			return nil, "", nil, nil
		}
		return nil, "", nil, fmt.Errorf("load delegation grants for capability %s: %w", calleeID, err)
	}
	defer rows.Close()
	type grantRecord struct {
		ID                     objectids.ObjectID             `json:"id"`
		CallerEntityID         objectids.ApplicationID        `json:"caller_entity_id"`
		CalleeEntityID         objectids.ApplicationID        `json:"callee_entity_id"`
		EdgeKind               string                         `json:"edge_kind"`
		CalleeVersionID        objectids.ApplicationVersionID `json:"callee_version_id"`
		GrantSet               json.RawMessage                `json:"grant_set"`
		Digest                 string                         `json:"digest"`
		State                  string                         `json:"state"`
		Governed               bool                           `json:"governed"`
		ProposedBy             *objectids.UserID              `json:"-"`
		ApprovedBy             *objectids.UserID              `json:"-"`
		SecondApproverRequired bool                           `json:"-"`
	}
	var (
		approved           []grantRecord
		rowCount           int
		sawStale           bool
		sawVersionMismatch bool
	)
	for rows.Next() {
		rowCount++
		if rowCount > 64 {
			return nil, "", &agentexecutionapp.AdmitDelegatedLaunchOutcome{
				Admitted:       false,
				RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
				RefusalMessage: "Too many delegation grants exist for the target capability to verify safely.",
			}, nil
		}
		var rec grantRecord
		if scanErr := rows.Scan(
			&rec.ID, &rec.CallerEntityID, &rec.CalleeEntityID, &rec.EdgeKind, &rec.CalleeVersionID,
			&rec.GrantSet, &rec.Digest, &rec.State, &rec.Governed, &rec.ProposedBy, &rec.ApprovedBy, &rec.SecondApproverRequired,
		); scanErr != nil {
			return nil, "", nil, scanErr
		}
		if rec.State == "stale" {
			sawStale = true
			continue
		}
		if rec.State != "approved" {
			continue
		}
		if enforce && rec.CalleeVersionID != calleeVersionID {
			sawVersionMismatch = true
			continue
		}
		if (rec.Governed || rec.SecondApproverRequired) && (rec.ProposedBy == nil || rec.ApprovedBy == nil || *rec.ApprovedBy == *rec.ProposedBy) {
			return nil, "", &agentexecutionapp.AdmitDelegatedLaunchOutcome{
				Admitted:       false,
				RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
				RefusalMessage: "Delegation grant lacks valid distinct-approver authorization.",
			}, nil
		}
		if enforce && !scope.ValidDigest(rec.Digest) {
			return nil, "", &agentexecutionapp.AdmitDelegatedLaunchOutcome{
				Admitted:       false,
				RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
				RefusalMessage: "Approved delegation grant has an invalid digest.",
			}, nil
		}
		approved = append(approved, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, "", nil, err
	}
	// Do not mask co-existing stale or version-mismatched grants when enforcing:
	// an unpinned Orchestrator launch has no static caller edge to disambiguate
	// which caller's grant row applies.
	if enforce && (sawStale || sawVersionMismatch) {
		return nil, "", &agentexecutionapp.AdmitDelegatedLaunchOutcome{
			Admitted:       false,
			RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
			RefusalMessage: "Delegation grant is stale or does not approve the target version.",
		}, nil
	}
	if len(approved) == 0 {
		if sawStale || sawVersionMismatch {
			return nil, "", &agentexecutionapp.AdmitDelegatedLaunchOutcome{
				Admitted:       false,
				RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
				RefusalMessage: "Delegation grant is stale or does not approve the target version.",
			}, nil
		}
		return nil, "", nil, nil
	}
	encoded, err := json.Marshal(approved)
	if err != nil {
		return nil, "", nil, err
	}
	digest := scope.Digest(append([]byte("elitea.runtime.delegated-launch-grants.v1\x00"), encoded...))
	return encoded, digest, nil, nil
}

// visibleApplicationsSQL selects the agents and pipelines of a project that the
// actor can see, one row each: id, version, kind, name, description, tags and
// whether it comes from another project. The listing and the search by words
// share it, so a search never ranks or counts what a listing leaves out.
func visibleApplicationsSQL(schema string, projectID objectids.ProjectID, access foldervisibility.Access) (string, []any) {
	query := fmt.Sprintf(`
SELECT DISTINCT ON (a.id)
       a.id,
       av.id,
       CASE WHEN av.agent_type = 'pipeline' THEN 'pipeline' ELSE 'agent' END AS kind,
       a.name,
       COALESCE(a.description, ''),
       COALESCE(array_agg(t.name ORDER BY t.name) FILTER (WHERE t.name IS NOT NULL), '{}'::text[]),
       (a.shared_owner_id IS NOT NULL AND a.shared_owner_id <> $1) AS is_foreign
FROM %[1]s.applications AS a
JOIN %[1]s.application_versions AS av ON av.application_id = a.id
LEFT JOIN %[1]s.application_version_tag_association AS avta ON avta.version_id = av.id
LEFT JOIN %[1]s.tags AS t ON t.id = avta.tag_id`, schema)
	args := []any{projectID}
	where := " WHERE COALESCE(a.meta->>'system', '') = ''"
	if access.FolderRestrictions {
		args = append(args, access.ActorID)
		where += fmt.Sprintf(`
  AND NOT EXISTS (
      SELECT 1
      FROM %[1]s.social_folder_items AS item
      JOIN %[1]s.folder_access_overrides AS access ON access.folder_id = item.folder_id
      WHERE item.entity IN ('agent', 'pipeline', 'application')
        AND item.entity_id = a.id
        AND access.user_id = $2
        AND access.access_level = 'no_access'
  )`, schema)
	}
	query += where + `
GROUP BY a.id, av.id, av.agent_type, a.name, a.description, a.shared_owner_id, av.name, av.created_at
ORDER BY a.id, (CASE WHEN av.name = 'latest' THEN 0 ELSE 1 END), av.created_at DESC, av.id DESC`
	return query, args
}

func listVisibleApplicationCapabilities(
	ctx context.Context,
	tx sqlExecutor,
	schema string,
	projectID objectids.ProjectID,
	access foldervisibility.Access,
) ([]agentexecutionapp.CapabilityEntry, error) {
	query, args := visibleApplicationsSQL(schema, projectID, access)
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list visible application capabilities: %w", err)
	}
	defer rows.Close()
	var out []agentexecutionapp.CapabilityEntry
	for rows.Next() {
		var (
			id         objectids.ApplicationID
			versionID  objectids.ApplicationVersionID
			kind, name string
			summary    string
			tags       []string
			isForeign  bool
		)
		if err := rows.Scan(&id, &versionID, &kind, &name, &summary, &tags, &isForeign); err != nil {
			return nil, err
		}
		trust := "trusted"
		if isForeign {
			trust = "untrusted"
		}
		out = append(out, agentexecutionapp.CapabilityEntry{
			ID: objectids.ObjectID(id), VersionID: objectids.ObjectID(versionID), Kind: kind, Name: name, Tags: tags, Summary: summary, Trust: trust,
		})
	}
	return out, rows.Err()
}

func listVisibleSkillCapabilities(
	ctx context.Context,
	tx sqlExecutor,
	schema string,
	projectID objectids.ProjectID,
	access foldervisibility.Access,
) ([]agentexecutionapp.CapabilityEntry, error) {
	var hasSkills, hasTrust bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL, to_regclass($2) IS NOT NULL`,
		schema+".skills", schema+".skill_trust").Scan(&hasSkills, &hasTrust); err != nil {
		return nil, err
	}
	if !hasSkills {
		return nil, nil
	}
	var args []any
	trustSelect := `'trusted'`
	trustJoin := ""
	if hasTrust {
		args = append(args, projectID.String())
		trustSelect = fmt.Sprintf(`CASE
 WHEN COALESCE(sv.meta ->> 'parent_project_id', '') <> ''
  AND sv.meta ->> 'parent_project_id' IS DISTINCT FROM $%d::text
  AND st.id IS NULL THEN 'untrusted'
 ELSE 'trusted' END`, len(args))
		trustJoin = fmt.Sprintf(`
LEFT JOIN %[1]s.skill_trust AS st
  ON st.skill_id = s.id
 AND st.revoked_at IS NULL
 AND st.revision = encode(sha256(convert_to(COALESCE(sv.instructions, ''), 'UTF8')), 'hex')`, schema)
	}
	query := fmt.Sprintf(`
SELECT DISTINCT ON (s.id)
       s.id,
       sv.id,
       s.name,
       COALESCE(s.description, ''),
       COALESCE(array_agg(t.name ORDER BY t.name) FILTER (WHERE t.name IS NOT NULL), '{}'::text[]),
       %[2]s AS trust
FROM %[1]s.skills AS s
JOIN %[1]s.skill_versions AS sv ON sv.skill_id = s.id
%[3]s
LEFT JOIN %[1]s.skill_version_tag_association AS svta ON svta.version_id = sv.id
LEFT JOIN %[1]s.tags AS t ON t.id = svta.tag_id
WHERE LOWER(COALESCE(sv.meta ->> 'disable_model_invocation', sv.meta ->> 'disable-model-invocation', 'false')) <> 'true'`, schema, trustSelect, trustJoin)
	frozenFilter, err := frozenSkillVersionFilter(ctx, tx, schema, "sv")
	if err != nil {
		return nil, err
	}
	query += frozenFilter
	if access.FolderRestrictions {
		args = append(args, access.ActorID)
		query += fmt.Sprintf(`
  AND NOT EXISTS (
      SELECT 1
      FROM %[1]s.social_folder_items AS item
      JOIN %[1]s.folder_access_overrides AS access ON access.folder_id = item.folder_id
      WHERE item.entity = 'skill'
        AND item.entity_id = s.id
        AND access.user_id = $%d
        AND access.access_level = 'no_access'
  )`, schema, len(args))
	}
	query += `
GROUP BY s.id, sv.id, s.name, s.description, sv.meta, sv.instructions, sv.created_at`
	if hasTrust {
		query += `, st.id`
	}
	query += `
ORDER BY s.id, (CASE WHEN sv.name = 'base' THEN 0 ELSE 1 END), sv.created_at DESC, sv.id DESC`
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list visible skill capabilities: %w", err)
	}
	defer rows.Close()
	var out []agentexecutionapp.CapabilityEntry
	for rows.Next() {
		var (
			id                objectids.SkillID
			versionID         objectids.SkillVersionID
			name, summary, tr string
			tags              []string
		)
		if err := rows.Scan(&id, &versionID, &name, &summary, &tags, &tr); err != nil {
			return nil, err
		}
		out = append(out, agentexecutionapp.CapabilityEntry{
			ID: objectids.ObjectID(id), VersionID: objectids.ObjectID(versionID), Kind: "skill", Name: name, Tags: tags, Summary: summary, Trust: tr,
		})
	}
	return out, rows.Err()
}

func listVisibleToolkitCapabilities(
	ctx context.Context,
	tx sqlExecutor,
	schema string,
	access foldervisibility.Access,
) ([]agentexecutionapp.CapabilityEntry, error) {
	query := fmt.Sprintf(`
SELECT id, name, type, COALESCE(description, '')
FROM %[1]s.elitea_tools AS tool
WHERE tool.type <> 'application'`, schema)
	var args []any
	if access.FolderRestrictions {
		args = append(args, access.ActorID)
		query += fmt.Sprintf(`
  AND NOT EXISTS (
      SELECT 1
      FROM %[1]s.social_folder_items AS item
      JOIN %[1]s.folder_access_overrides AS access ON access.folder_id = item.folder_id
      WHERE item.entity IN ('toolkit', 'mcp')
        AND item.entity_id = tool.id
        AND access.user_id = $1
        AND access.access_level = 'no_access'
  )`, schema)
	}
	query += " ORDER BY tool.created_at, tool.id"
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list visible toolkit capabilities: %w", err)
	}
	defer rows.Close()
	var out []agentexecutionapp.CapabilityEntry
	for rows.Next() {
		var id objectids.ToolkitID
		var name, tkType, desc string
		if err := rows.Scan(&id, &name, &tkType, &desc); err != nil {
			return nil, err
		}
		out = append(out, agentexecutionapp.CapabilityEntry{
			ID: objectids.ObjectID(id), Kind: "toolkit", Name: name, Tags: []string{tkType}, Summary: desc, Trust: "not_required",
		})
	}
	return out, rows.Err()
}

func describeApplicationCapability(
	ctx context.Context,
	tx sqlExecutor,
	schema string,
	req agentexecutionapp.DescribeCapabilityRequest,
	access foldervisibility.Access,
) (agentexecutionapp.DescribeCapabilityOutcome, error) {
	query := fmt.Sprintf(`
SELECT a.id, av.id, a.name, COALESCE(a.description, ''), av.agent_type,
       COALESCE(av.instructions, ''), COALESCE(av.meta, '{}'::jsonb),
       (a.shared_owner_id IS NOT NULL AND a.shared_owner_id <> $3) AS is_foreign
FROM %[1]s.applications AS a
JOIN %[1]s.application_versions AS av ON av.application_id = a.id
WHERE a.id = $1
  AND COALESCE(a.meta->>'system', '') = ''
  AND ($2::uuid = '00000000-0000-0000-0000-000000000000'::uuid OR av.id = $2::uuid)`, schema)
	args := []any{req.ID, req.VersionID, req.ProjectID}
	if access.FolderRestrictions {
		args = append(args, access.ActorID)
		query += fmt.Sprintf(`
  AND NOT EXISTS (
      SELECT 1
      FROM %[1]s.social_folder_items AS item
      JOIN %[1]s.folder_access_overrides AS access ON access.folder_id = item.folder_id
      WHERE item.entity IN ('agent', 'pipeline', 'application')
        AND item.entity_id = a.id
        AND access.user_id = $4
        AND access.access_level = 'no_access'
  )`, schema)
	}
	query += " ORDER BY (CASE WHEN av.name = 'latest' THEN 0 ELSE 1 END), av.created_at DESC, av.id DESC LIMIT 1"
	var (
		appID                 objectids.ApplicationID
		versionID             objectids.ApplicationVersionID
		name, desc, agentType string
		instructions          string
		metaJSON              []byte
		isForeign             bool
	)
	if err := tx.QueryRow(ctx, query, args...).Scan(&appID, &versionID, &name, &desc, &agentType, &instructions, &metaJSON, &isForeign); err != nil {
		return agentexecutionapp.DescribeCapabilityOutcome{}, err
	}
	kind := "agent"
	if agentType == "pipeline" {
		kind = "pipeline"
	}
	if kind != req.Kind {
		return agentexecutionapp.DescribeCapabilityOutcome{}, agentexecutionapp.ErrCapabilityNotFound
	}
	// Load attached toolkits (names & types only, never settings/credentials) and variables (names/types only).
	var attached []map[string]string
	tkRows, err := tx.Query(ctx, fmt.Sprintf(`
SELECT t.name, t.type
FROM %[1]s.entity_tool_mapping AS m
JOIN %[1]s.elitea_tools AS t ON t.id = m.tool_id
WHERE m.entity_type = 'agent' AND m.entity_version_id = $1
ORDER BY t.created_at, t.id`, schema), versionID)
	if err == nil {
		defer tkRows.Close()
		for tkRows.Next() {
			var tkName, tkType string
			if tkRows.Scan(&tkName, &tkType) == nil {
				attached = append(attached, map[string]string{"name": tkName, "type": tkType})
			}
		}
	}
	var variables []map[string]string
	varRows, err := tx.Query(ctx, fmt.Sprintf(`
SELECT name, COALESCE(value, '')
FROM %[1]s.application_variables
WHERE application_version_id = $1
ORDER BY id`, schema), versionID)
	if err == nil {
		defer varRows.Close()
		for varRows.Next() {
			var varName, varVal string
			if varRows.Scan(&varName, &varVal) == nil {
				// Never return raw secret values; expose key and whether a default exists.
				variables = append(variables, map[string]string{
					"name":        varName,
					"has_default": strconv.FormatBool(varVal != ""),
				})
			}
		}
	}
	var meta struct {
		InternalTools []string `json:"internal_tools"`
		DataClasses   []string `json:"data_classes"`
	}
	_ = json.Unmarshal(metaJSON, &meta)
	spec := map[string]any{
		"id":          appID,
		"version_id":  versionID,
		"kind":        kind,
		"name":        name,
		"description": desc,
	}
	if kind == "agent" {
		requiresHitl := false
		for _, it := range meta.InternalTools {
			if it == "ask_user" {
				requiresHitl = true
				break
			}
		}
		spec["variables"] = variables
		spec["attached_toolkits"] = attached
		spec["data_classes"] = meta.DataClasses
		spec["requires_hitl_hint"] = requiresHitl || len(attached) > 0
	} else {
		var parsedPipeline struct {
			State map[string]any `yaml:"state"`
			Nodes []struct {
				ID   string `yaml:"id"`
				Type string `yaml:"type"`
			} `yaml:"nodes"`
		}
		_ = yaml.Unmarshal([]byte(instructions), &parsedPipeline)
		stateInputs := make([]string, 0, len(parsedPipeline.State))
		for k := range parsedPipeline.State {
			if !strings.HasPrefix(k, "_") && k != "messages" {
				stateInputs = append(stateInputs, k)
			}
		}
		nodeSummary := make([]map[string]string, 0, len(parsedPipeline.Nodes))
		hasHitl, hasPrinter := false, false
		for _, n := range parsedPipeline.Nodes {
			nodeSummary = append(nodeSummary, map[string]string{"id": n.ID, "type": n.Type})
			if n.Type == "hitl" {
				hasHitl = true
			}
			if n.Type == "printer" {
				hasPrinter = true
			}
		}
		spec["state_inputs"] = stateInputs
		spec["node_summary"] = nodeSummary
		spec["trigger_compatibility"] = map[string]bool{
			"has_hitl":    hasHitl,
			"has_printer": hasPrinter,
		}
	}
	specJSON, err := json.Marshal(spec)
	if err != nil {
		return agentexecutionapp.DescribeCapabilityOutcome{}, err
	}
	trust := "trusted"
	if isForeign {
		trust = "untrusted"
	}
	return agentexecutionapp.DescribeCapabilityOutcome{
		ID: objectids.ObjectID(appID), VersionID: objectids.ObjectID(versionID), Kind: kind, Name: name, Trust: trust, SpecJSON: specJSON,
	}, nil
}

func describeSkillCapability(
	ctx context.Context,
	tx sqlExecutor,
	schema string,
	req agentexecutionapp.DescribeCapabilityRequest,
	access foldervisibility.Access,
) (agentexecutionapp.DescribeCapabilityOutcome, error) {
	query := fmt.Sprintf(`
SELECT s.id, sv.id, s.name, COALESCE(s.description, ''), COALESCE(sv.instructions, ''), COALESCE(sv.meta, '{}'::jsonb)
FROM %[1]s.skills AS s
JOIN %[1]s.skill_versions AS sv ON sv.skill_id = s.id
WHERE s.id = $1
  AND ($2::uuid = '00000000-0000-0000-0000-000000000000'::uuid OR sv.id = $2::uuid)`, schema)
	frozenFilter, err := frozenSkillVersionFilter(ctx, tx, schema, "sv")
	if err != nil {
		return agentexecutionapp.DescribeCapabilityOutcome{}, err
	}
	query += frozenFilter
	args := []any{req.ID, req.VersionID}
	if access.FolderRestrictions {
		args = append(args, access.ActorID)
		query += fmt.Sprintf(`
  AND NOT EXISTS (
      SELECT 1
      FROM %[1]s.social_folder_items AS item
      JOIN %[1]s.folder_access_overrides AS access ON access.folder_id = item.folder_id
      WHERE item.entity = 'skill'
        AND item.entity_id = s.id
        AND access.user_id = $3
        AND access.access_level = 'no_access'
  )`, schema)
	}
	query += " ORDER BY (CASE WHEN sv.name = 'base' THEN 0 ELSE 1 END), sv.created_at DESC, sv.id DESC LIMIT 1"
	var (
		skillID                  objectids.SkillID
		versionID                objectids.SkillVersionID
		name, desc, instructions string
		metaJSON                 []byte
	)
	if err := tx.QueryRow(ctx, query, args...).Scan(&skillID, &versionID, &name, &desc, &instructions, &metaJSON); err != nil {
		return agentexecutionapp.DescribeCapabilityOutcome{}, err
	}
	var meta map[string]any
	_ = json.Unmarshal(metaJSON, &meta)
	trust := "trusted"
	if parentProj, ok := meta["parent_project_id"]; ok && parentProj != nil && fmt.Sprint(parentProj) != "" && fmt.Sprint(parentProj) != req.ProjectID.String() {
		var hasTrust bool
		if err := tx.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, schema+".skill_trust").Scan(&hasTrust); err != nil {
			return agentexecutionapp.DescribeCapabilityOutcome{}, err
		}
		if hasTrust {
			sum := sha256.Sum256([]byte(instructions))
			rev := hex.EncodeToString(sum[:])
			var activeCount int64
			if err := tx.QueryRow(ctx, fmt.Sprintf(`
SELECT COUNT(*) FROM %s.skill_trust WHERE skill_id = $1 AND revision = $2 AND revoked_at IS NULL`, schema),
				skillID, rev).Scan(&activeCount); err != nil {
				return agentexecutionapp.DescribeCapabilityOutcome{}, err
			}
			if activeCount == 0 {
				trust = "untrusted"
			}
		}
	}
	spec := map[string]any{
		"id":            skillID,
		"version_id":    versionID,
		"kind":          "skill",
		"name":          name,
		"description":   desc,
		"argument_hint": meta["argument_hint"],
		"trust":         trust,
		"frontmatter_flags": map[string]any{
			"disable_model_invocation": meta["disable_model_invocation"],
			"user_invocable":           meta["user_invocable"],
		},
	}
	specJSON, err := json.Marshal(spec)
	if err != nil {
		return agentexecutionapp.DescribeCapabilityOutcome{}, err
	}
	return agentexecutionapp.DescribeCapabilityOutcome{
		ID: objectids.ObjectID(skillID), VersionID: objectids.ObjectID(versionID), Kind: "skill", Name: name, Trust: trust, SpecJSON: specJSON,
	}, nil
}

func describeToolkitCapability(
	ctx context.Context,
	tx sqlExecutor,
	schema string,
	req agentexecutionapp.DescribeCapabilityRequest,
	access foldervisibility.Access,
) (agentexecutionapp.DescribeCapabilityOutcome, error) {
	query := fmt.Sprintf(`
SELECT id, name, type, COALESCE(description, ''), COALESCE(settings, '{}'::jsonb)
FROM %[1]s.elitea_tools AS tool
WHERE tool.id = $1 AND tool.type <> 'application'`, schema)
	args := []any{req.ID}
	if access.FolderRestrictions {
		args = append(args, access.ActorID)
		query += fmt.Sprintf(`
  AND NOT EXISTS (
      SELECT 1
      FROM %[1]s.social_folder_items AS item
      JOIN %[1]s.folder_access_overrides AS access ON access.folder_id = item.folder_id
      WHERE item.entity IN ('toolkit', 'mcp')
        AND item.entity_id = tool.id
        AND access.user_id = $2
        AND access.access_level = 'no_access'
  )`, schema)
	}
	var (
		id                 objectids.ToolkitID
		name, tkType, desc string
		settingsJSON       []byte
	)
	if err := tx.QueryRow(ctx, query, args...).Scan(&id, &name, &tkType, &desc, &settingsJSON); err != nil {
		return agentexecutionapp.DescribeCapabilityOutcome{}, err
	}
	// Never expose credential fields from settings: only selected_tools!
	var settings struct {
		SelectedTools []string `json:"selected_tools"`
	}
	_ = json.Unmarshal(settingsJSON, &settings)
	selected := make([]map[string]any, 0, len(settings.SelectedTools))
	for _, tName := range settings.SelectedTools {
		selected = append(selected, map[string]any{"name": tName})
	}
	specJSON, err := json.Marshal(map[string]any{
		"id":             id,
		"kind":           "toolkit",
		"name":           name,
		"toolkit_type":   tkType,
		"description":    desc,
		"selected_tools": selected,
	})
	if err != nil {
		return agentexecutionapp.DescribeCapabilityOutcome{}, err
	}
	return agentexecutionapp.DescribeCapabilityOutcome{
		ID: objectids.ObjectID(id), Kind: "toolkit", Name: name, Trust: "not_required", SpecJSON: specJSON,
	}, nil
}

// frozenSkillVersionFilter is the predicate that keeps the copies an agent
// publish froze (#3714, skill_freeze.go) out of the capability catalogue: they
// are part of a published agent, not skills of the project. A schema whose
// skill_versions has no status column (one built before tenant/0122) holds no
// frozen copy, and gets no predicate.
func frozenSkillVersionFilter(ctx context.Context, tx sqlExecutor, schema, alias string) (string, error) {
	var hasStatus bool
	if err := tx.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM pg_attribute
               WHERE attrelid = to_regclass($1) AND attname = 'status' AND NOT attisdropped)`,
		schema+".skill_versions").Scan(&hasStatus); err != nil {
		return "", fmt.Errorf("probe skill_versions.status: %w", err)
	}
	if !hasStatus {
		return "", nil
	}
	return fmt.Sprintf("\n  AND %s.status <> '%s'", alias, FrozenSkillVersionStatus), nil
}
