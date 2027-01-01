package repos

// What Auto-discovery in a chat can find in the modes after legacy (ADR-0080).
// This file holds the rule once. The list in the prompt, both passes of the
// search, the names a search without a result shows, the description, the
// launch and the probe behind "nothing to find" all read it, so none of them
// can offer an item that another one refuses. The rule for toolkits is in
// findable_toolkits.go. Legacy has its own queries, in
// orchestrator_capabilities.go, which this rule does not touch.

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/foldervisibility"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chatdiscovery"
)

// findableApplications is the rule for the agents and pipelines of a project.
type findableApplications struct {
	schema    string
	projectID objectids.ProjectID
	// access is the person's folder restrictions. The probe asks for no
	// person and leaves it empty.
	access foldervisibility.Access
	// allStopped and stopped are the state of the kill switch.
	allStopped bool
	stopped    []string
}

// sql selects one row for each findable agent or pipeline, in the columns of
// visibleApplicationsSQL: id, version_id, kind, name, description, tags and
// is_foreign, which is always false here.
//
// The version is the item's default version: the recorded one, else the one
// named "base". An item with neither is not findable, so that a draft beside
// the default version, or a version named "latest", is never used. The rest of
// the rule reads the version that was picked, outside of the pick: an item that
// is switched off does not come back with another version.
//
// Left out are the items that come from another project, the platform's own, the
// retired, the stopped, the switched off, and the copies inside an installed
// agent (status "embedded"), which no page shows and nobody could switch off.
func (f findableApplications) sql() (string, []any) {
	stopped := f.stopped
	if stopped == nil {
		stopped = []string{}
	}
	args := []any{f.projectID, f.allStopped, stopped}
	folders := ""
	if f.access.FolderRestrictions {
		args = append(args, f.access.ActorID)
		folders = fmt.Sprintf(`
      AND NOT EXISTS (
          SELECT 1
          FROM %[1]s.social_folder_items AS item
          JOIN %[1]s.folder_access_overrides AS access ON access.folder_id = item.folder_id
          WHERE item.entity IN ('agent', 'pipeline', 'application')
            AND item.entity_id = a.id
            AND access.user_id = $%[2]d
            AND access.access_level = 'no_access')`, f.schema, len(args))
	}
	return fmt.Sprintf(`
SELECT picked.id, picked.version_id, picked.kind, picked.name, picked.description,
       COALESCE((SELECT array_agg(t.name ORDER BY t.name)
                 FROM %[1]s.application_version_tag_association AS avta
                 JOIN %[1]s.tags AS t ON t.id = avta.tag_id
                 WHERE avta.version_id = picked.version_id), '{}'::text[]) AS tags,
       false AS is_foreign
FROM (
    SELECT DISTINCT ON (a.id)
           a.id, av.id AS version_id,
           CASE WHEN av.agent_type = 'pipeline' THEN 'pipeline' ELSE 'agent' END AS kind,
           a.name, COALESCE(a.description, '') AS description, av.meta, av.status
    FROM %[1]s.applications AS a
    JOIN %[1]s.application_versions AS av ON av.application_id = a.id
    WHERE (%[2]s)
      AND (a.shared_owner_id IS NULL OR a.shared_owner_id = $1)
      AND (av.id::text = COALESCE(a.meta ->> '%[3]s', '') OR av.name = 'base')%[4]s
    ORDER BY a.id, (av.id::text = COALESCE(a.meta ->> '%[3]s', '')) DESC, av.id
) AS picked
WHERE NOT $2::boolean
  AND picked.id <> ALL ($3::uuid[])
  AND COALESCE(picked.status, '') <> 'embedded'
  AND NOT %[5]s
  AND NOT EXISTS (
      SELECT 1 FROM elitea_lifecycle.agent_registry AS registry
      WHERE registry.tenant_project_id = $1 AND registry.application_id = picked.id AND registry.lifecycle_state <> 'active')`,
		f.schema, NotSystemApplicationSQL("a"), defaultVersionMetaKey, folders, discoveryOffSQL("picked.meta")), args
}

// list reads every findable agent and pipeline.
func (f findableApplications) list(ctx context.Context, tx sqlExecutor) ([]agentexecutionapp.CapabilityEntry, error) {
	query, args := f.sql()
	var found agentexecutionapp.SearchCapabilitiesOutcome
	if err := readSearchRows(ctx, tx, "SELECT found.*, count(*) OVER () FROM ("+query+") AS found ORDER BY found.id", args, false, &found); err != nil {
		return nil, fmt.Errorf("list findable agents and pipelines: %w", err)
	}
	return found.Items, nil
}

// version is the one version of an item that can be found. shown is the version
// that the caller saw, or none: it is only compared, so a caller that names
// another version, or saw one that is no longer the default, gets the same "not
// found" as for an item that does not exist.
func (f findableApplications) version(
	ctx context.Context, tx sqlExecutor, kind string, id, shown objectids.ObjectID,
) (objectids.ApplicationVersionID, error) {
	query, args := f.sql()
	args = append(args, id, kind)
	var version objectids.ApplicationVersionID
	err := tx.QueryRow(ctx, fmt.Sprintf("SELECT found.version_id FROM (%s) AS found WHERE found.id = $%d AND found.kind = $%d",
		query, len(args)-1, len(args)), args...).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && shown.Valid() && shown != objectids.ObjectID(version)) {
		return objectids.ApplicationVersionID{}, agentexecutionapp.ErrCapabilityNotFound
	}
	if err != nil {
		return objectids.ApplicationVersionID{}, fmt.Errorf("find the default version of an agent or pipeline: %w", err)
	}
	return version, nil
}

// findable is the rule for one person, with the live state of the kill switch.
func (r *OrchestratorCapabilitiesRepository) findable(
	ctx context.Context, schema string, projectID objectids.ProjectID, access foldervisibility.Access,
) (findableApplications, error) {
	allStopped, stopped, err := r.stoppedApplications(ctx, projectID)
	if err != nil {
		return findableApplications{}, err
	}
	return findableApplications{schema: schema, projectID: projectID, access: access, allStopped: allStopped, stopped: stopped}, nil
}

// ListFindableCapabilities is the list of the modes after legacy: the findable
// agents, pipelines and toolkits, and the skills as in legacy.
func (r *OrchestratorCapabilitiesRepository) ListFindableCapabilities(
	ctx context.Context, projectID objectids.ProjectID, actorUserID objectids.UserID, mode chatdiscovery.Mode,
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
	rule, err := r.findable(ctx, schema, projectID, access)
	if err != nil {
		return nil, err
	}
	toolkits := findToolkits(ctx, r.toolkits, schema, projectID, access, mode)
	var entries []agentexecutionapp.CapabilityEntry
	err = r.projects.WithinProjectTx(ctx, projectID,
		pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly},
		func(tx sqlExecutor) error {
			found, err := rule.list(ctx, tx)
			if err != nil {
				return err
			}
			foundToolkits, err := toolkits.list(ctx, tx)
			if err != nil {
				return err
			}
			skills, err := listVisibleSkillCapabilities(ctx, tx, schema, projectID, access)
			entries = slices.Concat(found, toolkitEntries(foundToolkits), skills)
			return err
		})
	if err != nil {
		return nil, err
	}
	return entries, nil
}

// launchVersion is the version that a launch in the modes after legacy starts,
// read in the transaction that freezes it. The id a worker sends is only
// compared (findableApplications.version).
//
// A launch that Main admitted before, and that a paused or repeated turn asks
// for again, keeps the version of its receipt: what was started goes on when
// the default version changes or the item is switched off. replayed is then
// true, and the caller admits nothing but that receipt.
func launchVersion(
	ctx context.Context, tx sqlExecutor, rule findableApplications, req agentexecutionapp.AdmitDelegatedLaunchRequest,
	executionID, launchID string,
) (version objectids.ApplicationVersionID, replayed bool, err error) {
	if launchID != "" {
		version, replayed, err = admittedLaunchVersion(ctx, tx, req, executionID, launchID)
		if err != nil || replayed {
			return version, replayed, err
		}
	}
	version, err = rule.version(ctx, tx, req.Kind, req.ID, req.VersionID)
	return version, false, err
}
