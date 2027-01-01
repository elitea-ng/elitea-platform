package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/foldervisibility"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applicationcomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolkitlaunch"
)

// launchTarget is what a launch starts, read in the transaction that admits it.
type launchTarget struct {
	applicationID objectids.ApplicationID
	versionID     objectids.ApplicationVersionID
	kind, name    string
	// definition is the version as it is now, before the freeze.
	definition []byte
	// nested are the saved agents that the launch puts into the run.
	nested       []objectids.ApplicationID
	toolkitTypes []string
	dataClasses  []string
	grantJSON    []byte
	grantDigest  string
}

// launchTargetRequest is the request with what the admission derived from it.
type launchTargetRequest struct {
	agentexecutionapp.AdmitDelegatedLaunchRequest
	schema     string
	access     foldervisibility.Access
	ancestors  []objectids.ApplicationID
	depth      uint32
	maxDepth   uint32
	hasReceipt bool
	toolkits   toolkitLaunches
}

// launchTarget reads what the request starts. It answers a refusal, or the
// uniform "not found".
func (r *OrchestratorCapabilitiesRepository) launchTarget(
	ctx context.Context, tx sqlExecutor, in launchTargetRequest,
) (launchTarget, *agentexecutionapp.AdmitDelegatedLaunchOutcome, error) {
	if in.Kind == toolkitlaunch.Kind {
		return r.toolkitTarget(ctx, tx, in)
	}
	return r.applicationTarget(ctx, tx, in)
}

// applicationTarget is a saved agent or pipeline.
func (r *OrchestratorCapabilitiesRepository) applicationTarget(
	ctx context.Context, tx sqlExecutor, in launchTargetRequest,
) (launchTarget, *agentexecutionapp.AdmitDelegatedLaunchOutcome, error) {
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
  AND ($2::uuid = '00000000-0000-0000-0000-000000000000'::uuid OR av.id = $2::uuid)`, in.schema)
	args := []any{in.ID, in.VersionID}
	if in.access.FolderRestrictions {
		args = append(args, in.access.ActorID)
		query += fmt.Sprintf(`
  AND NOT EXISTS (
      SELECT 1
      FROM %[1]s.social_folder_items AS item
      JOIN %[1]s.folder_access_overrides AS access ON access.folder_id = item.folder_id
      WHERE item.entity IN ('agent', 'pipeline', 'application')
        AND item.entity_id = a.id
        AND access.user_id = $3
        AND access.access_level = 'no_access'
  )`, in.schema)
	}
	query += " ORDER BY (CASE WHEN av.name = 'latest' THEN 0 ELSE 1 END), av.created_at DESC, av.id DESC LIMIT 1"
	if err := tx.QueryRow(ctx, query, args...).Scan(&appID, &versionID, &name, &agentType, &metaJSON); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return launchTarget{}, nil, agentexecutionapp.ErrCapabilityNotFound
		}
		return launchTarget{}, nil, err
	}
	kind := "agent"
	if agentType == "pipeline" {
		kind = "pipeline"
	}
	if kind != in.Kind {
		return launchTarget{}, nil, agentexecutionapp.ErrCapabilityNotFound
	}
	if slices.Contains(in.ActiveAncestorIDs, appID) || slices.Contains(in.ancestors, appID) {
		return launchTarget{}, &agentexecutionapp.AdmitDelegatedLaunchOutcome{
			Admitted:       false,
			RefusalCode:    agentexecutionapp.LaunchRefusalCompositionInvalid,
			RefusalMessage: applicationcomposition.RuntimeMessage,
		}, nil
	}
	// Check retired state in elitea_lifecycle.agent_registry (fail closed on DB errors).
	retired, retErr := r.checkRetired(ctx, in.ProjectID, []objectids.ApplicationID{appID})
	if retErr != nil {
		return launchTarget{}, nil, fmt.Errorf("check retired status for capability %s: %w", appID, retErr)
	}
	if retired[appID] {
		return launchTarget{}, &agentexecutionapp.AdmitDelegatedLaunchOutcome{
			Admitted:       false,
			RefusalCode:    agentexecutionapp.LaunchRefusalRetired,
			RefusalMessage: "The target agent or pipeline is retired and cannot be launched.",
		}, nil
	}
	// Composition cycle and depth check using dynamic MaxAgentTiers.
	compSource := newCompositionSource(tx, in.schema)
	compIdentity := applicationcomposition.Identity{ApplicationID: appID, VersionID: versionID}
	if err := applicationcomposition.Check(ctx, compSource, compIdentity, nil); err != nil {
		var boundErr *applicationcomposition.Violation
		if errors.As(err, &boundErr) {
			return launchTarget{}, &agentexecutionapp.AdmitDelegatedLaunchOutcome{
				Admitted:       false,
				RefusalCode:    agentexecutionapp.LaunchRefusalCompositionInvalid,
				RefusalMessage: applicationcomposition.RuntimeMessage,
			}, nil
		}
		return launchTarget{}, nil, err
	}
	// The agents this launch puts into the run: the agent and the saved
	// agents attached below it. A stop of any of them stops the run.
	nestedApps, nestedComplete, nestedErr := launchNestedAgents(ctx, compSource, compIdentity)
	if nestedErr != nil {
		return launchTarget{}, nil, nestedErr
	}
	if !nestedComplete {
		return launchTarget{}, &agentexecutionapp.AdmitDelegatedLaunchOutcome{
			Admitted:       false,
			RefusalCode:    agentexecutionapp.LaunchRefusalCompositionInvalid,
			RefusalMessage: applicationcomposition.RuntimeMessage,
		}, nil
	}
	if in.hasReceipt {
		tiers, err := applicationcomposition.SubtreeTiers(ctx, compSource, []applicationcomposition.Identity{compIdentity})
		if err != nil {
			return launchTarget{}, nil, err
		}
		effectiveMaxDepth := min(in.maxDepth, uint32(maxDelegatedLaunchDepth))
		if len(tiers) != 1 || tiers[0] == applicationcomposition.UnknownTiers ||
			(in.depth-1)+uint32(tiers[0]) > effectiveMaxDepth {
			return launchTarget{}, &agentexecutionapp.AdmitDelegatedLaunchOutcome{
				Admitted:       false,
				RefusalCode:    agentexecutionapp.LaunchRefusalCompositionInvalid,
				RefusalMessage: applicationcomposition.RuntimeMessage,
			}, nil
		}
	}
	// Load frozen application version details via sqlcgen.
	detailsQueries, ok := tx.(orchestratorVersionDetailsQuerier)
	if !ok {
		return launchTarget{}, nil, errors.New("current application version details query is unavailable")
	}
	detailsRow, err := detailsQueries.ResolveCurrentApplicationVersionDetails(ctx, sqlcgen.ResolveCurrentApplicationVersionDetailsParams{
		ApplicationVersionID: versionID,
		ApplicationID:        appID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return launchTarget{}, nil, agentexecutionapp.ErrCapabilityNotFound
		}
		return launchTarget{}, nil, err
	}
	// Check if any attached toolkit of the target is hidden from the actor.
	requiredTypes, toolkitRefusal, err := verifyAttachedToolkitsAccessibleTx(
		ctx, tx, in.schema, in.access, []byte(detailsRow.ApplicationVersionDetailsJson),
	)
	if err != nil {
		return launchTarget{}, nil, err
	}
	if toolkitRefusal != nil {
		return launchTarget{}, toolkitRefusal, nil
	}
	var meta struct {
		DataClasses []string `json:"data_classes"`
	}
	_ = json.Unmarshal(metaJSON, &meta)
	grantJSON, grantDigest, grantRefusal, err := loadCalleeDelegationGrantsTx(ctx, tx, in.schema, in.ProjectID, appID, versionID, in.hasReceipt)
	if err != nil {
		return launchTarget{}, nil, err
	}
	if grantRefusal != nil {
		return launchTarget{}, grantRefusal, nil
	}
	return launchTarget{
		applicationID: appID, versionID: versionID, kind: kind, name: name,
		definition: []byte(detailsRow.ApplicationVersionDetailsJson), nested: nestedApps,
		toolkitTypes: requiredTypes, dataClasses: meta.DataClasses, grantJSON: grantJSON, grantDigest: grantDigest,
	}, nil, nil
}
