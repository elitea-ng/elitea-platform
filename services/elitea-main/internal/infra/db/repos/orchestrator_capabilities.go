package repos

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"gopkg.in/yaml.v3"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/foldervisibility"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applicationcomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/guardrails"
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
	pool           *pgxpool.Pool
	projects       projectStore
	retiredLookup  func(context.Context, lifecycleQuerier, objectids.ProjectID, []objectids.ApplicationID) (map[objectids.ApplicationID]bool, error)
	accessResolver func(context.Context, string, objectids.UserID) (foldervisibility.Access, error)
	clock          func() time.Time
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
	return entries, nil
}

// SearchCapabilities searches actor-visible capabilities with relevance ranking.
func (r *OrchestratorCapabilitiesRepository) SearchCapabilities(
	ctx context.Context,
	req agentexecutionapp.SearchCapabilitiesRequest,
) (agentexecutionapp.SearchCapabilitiesOutcome, error) {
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
	access, err := r.resolveAccessOrPropagate(ctx, schema, req.ActorUserID)
	if err != nil {
		return agentexecutionapp.DescribeCapabilityOutcome{}, err
	}
	var outcome agentexecutionapp.DescribeCapabilityOutcome
	err = r.projects.WithinProjectTx(
		ctx,
		req.ProjectID,
		pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly},
		func(tx sqlExecutor) error {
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
// composition acyclicity/depth, and toolkit/delegation bounds inside a read tx.
func (r *OrchestratorCapabilitiesRepository) AdmitDelegatedLaunch(
	ctx context.Context,
	req agentexecutionapp.AdmitDelegatedLaunchRequest,
) (agentexecutionapp.AdmitDelegatedLaunchOutcome, error) {
	schema, err := tenantSchema(req.ProjectID.String())
	if err != nil {
		return agentexecutionapp.AdmitDelegatedLaunchOutcome{}, agentexecutionapp.ErrCapabilityNotFound
	}
	access, err := r.resolveAccessOrPropagate(ctx, schema, req.ActorUserID)
	if err != nil {
		return agentexecutionapp.AdmitDelegatedLaunchOutcome{}, err
	}
	var outcome agentexecutionapp.AdmitDelegatedLaunchOutcome
	err = r.projects.WithinProjectTx(
		ctx,
		req.ProjectID,
		pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite},
		func(tx sqlExecutor) error {
			rootExecID, refusal, parentErr := verifyParentExecutionAndBudget(ctx, tx, req, r.nowUTC())
			if parentErr != nil {
				return parentErr
			}
			if refusal != nil {
				outcome = *refusal
				return nil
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
			if slices.Contains(req.ActiveAncestorIDs, appID) {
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
			if err := applicationcomposition.Check(
				ctx,
				newCompositionSource(tx, schema),
				applicationcomposition.Identity{ApplicationID: appID, VersionID: versionID},
				nil,
			); err != nil {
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
			var versionSnapshot struct {
				Tools []struct {
					ID   objectids.ToolkitID `json:"id"`
					Type string              `json:"type"`
				} `json:"tools"`
			}
			_ = json.Unmarshal([]byte(detailsRow.ApplicationVersionDetailsJson), &versionSnapshot)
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
					return err
				}
				if hiddenCount > 0 {
					outcome = agentexecutionapp.AdmitDelegatedLaunchOutcome{
						Admitted:       false,
						RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
						RefusalMessage: "Required toolkit is hidden or outside the acting user's grant.",
					}
					return nil
				}
			}
			var meta struct {
				DataClasses []string `json:"data_classes"`
			}
			_ = json.Unmarshal(metaJSON, &meta)
			requiredTypes := make([]string, 0, len(toolkitTypeSet))
			for k := range toolkitTypeSet {
				requiredTypes = append(requiredTypes, k)
			}
			grantJSON, err := loadCalleeDelegationGrantsJSON(ctx, tx, schema, req.ProjectID, appID)
			if err != nil {
				return err
			}
			var newUsedSpawns int32
			err = tx.QueryRow(ctx, `
UPDATE elitea_runtime.execution_root_budgets
SET used_child_spawns = used_child_spawns + 1,
    epoch = epoch + 1
WHERE root_execution_id = $1
  AND project_id = $2
  AND used_child_spawns < max_child_spawns
  AND hard_deadline > $3
RETURNING used_child_spawns`, rootExecID, req.ProjectID, r.nowUTC()).Scan(&newUsedSpawns)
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
		},
	)
	if err != nil {
		if errors.Is(err, agentexecutionapp.ErrCapabilityNotFound) {
			return agentexecutionapp.AdmitDelegatedLaunchOutcome{}, agentexecutionapp.ErrCapabilityNotFound
		}
		return agentexecutionapp.AdmitDelegatedLaunchOutcome{}, err
	}
	return outcome, nil
}

func verifyParentExecutionAndBudget(
	ctx context.Context,
	tx sqlExecutor,
	req agentexecutionapp.AdmitDelegatedLaunchRequest,
	now time.Time,
) (string, *agentexecutionapp.AdmitDelegatedLaunchOutcome, error) {
	parentID := strings.TrimSpace(req.ParentExecutionID)
	if parentID == "" {
		return "", &agentexecutionapp.AdmitDelegatedLaunchOutcome{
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
		return "", &agentexecutionapp.AdmitDelegatedLaunchOutcome{
			Admitted:       false,
			RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
			RefusalMessage: "Parent execution was not found for delegation.",
		}, nil
	}
	if err != nil {
		return "", nil, fmt.Errorf("verify parent execution: %w", err)
	}
	if projectID != req.ProjectID || actorID != req.ActorUserID.String() ||
		desiredState == "CANCELLED" ||
		state == "SUCCEEDED" || state == "FAILED" || state == "CANCELLED" || state == "QUARANTINED" {
		return "", &agentexecutionapp.AdmitDelegatedLaunchOutcome{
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
			return "", &agentexecutionapp.AdmitDelegatedLaunchOutcome{
				Admitted:       false,
				RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
				RefusalMessage: "Parent execution does not have an active orchestrator root budget envelope.",
			}, nil
		}
		return "", nil, fmt.Errorf("read execution root budget: %w", budgetErr)
	}
	if budgetProjectID != req.ProjectID {
		return "", &agentexecutionapp.AdmitDelegatedLaunchOutcome{
			Admitted:       false,
			RefusalCode:    agentexecutionapp.LaunchRefusalDelegationMissing,
			RefusalMessage: "Execution root budget belongs to a different project.",
		}, nil
	}
	if !now.Before(hardDeadline.UTC()) || maxChildSpawns <= 0 || usedChildSpawns >= maxChildSpawns {
		return "", &agentexecutionapp.AdmitDelegatedLaunchOutcome{
			Admitted:       false,
			RefusalCode:    agentexecutionapp.LaunchRefusalBudgetExceeded,
			RefusalMessage: "The orchestrator execution deadline or spawn budget has expired.",
		}, nil
	}
	effectiveCallerDepth := max(req.CurrentDepth, uint32(len(req.ActiveAncestorIDs)))
	if maxDelegationDepth <= 0 || effectiveCallerDepth >= uint32(maxDelegationDepth) {
		return "", &agentexecutionapp.AdmitDelegatedLaunchOutcome{
			Admitted:       false,
			RefusalCode:    agentexecutionapp.LaunchRefusalCompositionInvalid,
			RefusalMessage: applicationcomposition.RuntimeMessage,
		}, nil
	}
	return rootExecID, nil, nil
}

func loadCalleeDelegationGrantsJSON(
	ctx context.Context,
	tx sqlExecutor,
	schema string,
	projectID objectids.ProjectID,
	calleeID objectids.ApplicationID,
) ([]byte, error) {
	rows, err := tx.Query(ctx, fmt.Sprintf(`
SELECT id, caller_entity_id, callee_entity_id, edge_kind, callee_version_id,
       grant_set, digest, state, governed
FROM %s.delegation_grants
WHERE project_id = $1
  AND callee_entity_id = $2
  AND state IN ('approved', 'stale')
ORDER BY seq DESC
LIMIT 64`, schema), projectID, calleeID)
	if err != nil {
		if undefinedTable(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("load delegation grants for capability %s: %w", calleeID, err)
	}
	defer rows.Close()
	type grantRecord struct {
		ID              objectids.ObjectID             `json:"id"`
		CallerEntityID  objectids.ApplicationID        `json:"caller_entity_id"`
		CalleeEntityID  objectids.ApplicationID        `json:"callee_entity_id"`
		EdgeKind        string                         `json:"edge_kind"`
		CalleeVersionID objectids.ApplicationVersionID `json:"callee_version_id"`
		GrantSet        json.RawMessage                `json:"grant_set"`
		Digest          string                         `json:"digest"`
		State           string                         `json:"state"`
		Governed        bool                           `json:"governed"`
	}
	var records []grantRecord
	for rows.Next() {
		var rec grantRecord
		if scanErr := rows.Scan(
			&rec.ID, &rec.CallerEntityID, &rec.CalleeEntityID, &rec.EdgeKind, &rec.CalleeVersionID,
			&rec.GrantSet, &rec.Digest, &rec.State, &rec.Governed,
		); scanErr != nil {
			return nil, scanErr
		}
		records = append(records, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, nil
	}
	encoded, err := json.Marshal(records)
	if err != nil {
		return nil, err
	}
	return encoded, nil
}

func listVisibleApplicationCapabilities(
	ctx context.Context,
	tx sqlExecutor,
	schema string,
	projectID objectids.ProjectID,
	access foldervisibility.Access,
) ([]agentexecutionapp.CapabilityEntry, error) {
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
