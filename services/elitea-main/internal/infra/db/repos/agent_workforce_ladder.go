package repos

// The ladder stages of the agent workforce (ADR-0050 decision 5g, issue
// 1616), each applied in the approving decision's transaction, and their
// reversal: the appeal and the reinstatement.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/safety"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentworkforce"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/publicproject"
)

// applyStage applies one stage and answers what it did and the suspensions
// it wrote (for the kill switch gate's invalidation after the commit).
func (s *AgentWorkforce) applyStage(ctx context.Context, tx pgx.Tx, agent WorkforceAgent, stage agentworkforce.Stage, proposal WorkforceProposal, decision Decision) (map[string]any, []objectids.ObjectID, error) {
	switch stage {
	case agentworkforce.StageWatch:
		return map[string]any{"under_review": true}, nil, setWatch(ctx, tx, agent)
	case agentworkforce.StageDemote:
		applied, err := s.demote(ctx, tx, agent, proposal.Narrowing, decision.Actor.UserID, proposal.ID)
		return applied, nil, err
	case agentworkforce.StageSuspend:
		id, err := suspendForDismissal(ctx, tx, agent, decision.Actor.UserID, proposal.ID)
		if err != nil {
			return nil, nil, err
		}
		return map[string]any{"suspension_id": id}, []objectids.ObjectID{id}, nil
	case agentworkforce.StageRetire:
		impact, err := impactOf(ctx, tx, agent.ProjectID, agent.ApplicationID)
		if err != nil {
			return nil, nil, err
		}
		if len(impact.NestedBy) > 0 && !decision.ConfirmNested {
			return nil, nil, &agentworkforce.Refusal{Code: agentworkforce.ConfirmNestedCode,
				Message: "Other agents use this agent as a sub-agent; their runs will fail with nested_agent_retired. Confirm to retire it anyway.",
				Detail:  map[string]any{"nested_by": impact.NestedBy}}
		}
		applied, err := s.retire(ctx, tx, agent, decision.Actor.UserID)
		return applied, nil, err
	case agentworkforce.StageDelete:
		applied, err := s.purge(ctx, tx, agent)
		return applied, nil, err
	}
	return nil, nil, agentworkforce.Refuse(agentworkforce.InvalidCode, "Unknown stage.")
}

/* ── watch ─────────────────────────────────────────────────────────────── */

func setWatch(ctx context.Context, tx pgx.Tx, agent WorkforceAgent) error {
	if _, err := tx.Exec(ctx, `
UPDATE elitea_lifecycle.agent_registry
SET under_review = true, under_review_since = COALESCE(under_review_since, clock_timestamp()), updated_at = clock_timestamp()
WHERE tenant_project_id = $1 AND application_id = $2`, agent.ProjectID, agent.ApplicationID); err != nil {
		return fmt.Errorf("agent workforce: set the watch flag: %w", err)
	}
	return nil
}

func clearWatch(ctx context.Context, tx pgx.Tx, agent WorkforceAgent) error {
	if _, err := tx.Exec(ctx, `
UPDATE elitea_lifecycle.agent_registry
SET under_review = false, under_review_since = NULL, updated_at = clock_timestamp()
WHERE tenant_project_id = $1 AND application_id = $2`, agent.ProjectID, agent.ApplicationID); err != nil {
		return fmt.Errorf("agent workforce: clear the watch flag: %w", err)
	}
	return nil
}

/* ── demote ────────────────────────────────────────────────────────────── */

// demote applies the narrowing and drops the agent as a lead (ADR-0050
// decision 5b as amended for issue 1873). The approval is the review: no
// ADR-0040 change request is opened, and no release gate runs.
//
//   - The published release: every version of status published is
//     narrowed in place (meta, toolkit attachments and its catalogue twin's
//     meta), its earlier releases are withdrawn, and a new release is
//     recorded from it through the publish path's release recorder
//     (AgentReleases.RecordPublishedTx: definition, digest, toolkit pins,
//     head pointer). The narrowing is live at once: a run of any published
//     version resolves its new release, and the head points at the new
//     release of the version it pointed at before. A rollback cannot
//     re-widen the agent, because the wide releases are withdrawn. When
//     the head's version has nothing to narrow, no release is recorded
//     and the head stays; an older published version it narrowed runs as
//     its narrowed row (publishNarrowing says why).
//   - The drafts: the same narrowing is applied to every draft version (a
//     backup an MCP update wrote and a fork are drafts too), and
//     nothing else in them changes. So the owner's unpublished edits stay,
//     and a later publish of the draft does not undo the demotion. An open
//     change request whose candidate is the draft goes stale (its candidate
//     digest changed); the owner submits it again.
//   - No published version: only the draft is narrowed. Nothing is live,
//     so there is nothing to publish.
//   - Embedded versions (status embedded) are frozen sub-agent copies that
//     another agent's release pins. They are not this agent's release and
//     stay as they are.
//
// A narrowing that changes nothing in a version (the toolkit is not
// attached, the capability is absent) records no release for it.
func (s *AgentWorkforce) demote(ctx context.Context, tx pgx.Tx, agent WorkforceAgent, narrowing agentworkforce.Narrowing, actorID objectids.UserID, proposalID objectids.ObjectID) (map[string]any, error) {
	schema, err := tenantschema.Quote(agent.ProjectID.String())
	if err != nil {
		return nil, agentworkforce.Refuse(agentworkforce.InvalidCode, "The project id is invalid.")
	}
	applied := map[string]any{}
	published := false
	if narrowing.TouchesVersion() {
		releases, err := s.publishNarrowing(ctx, tx, agent, schema, narrowing, actorID, proposalID)
		if err != nil {
			return nil, err
		}
		// Every draft is narrowed, not one: a backup that an MCP update writes
		// and a fork are drafts too, and a change request or a direct publish
		// may take any of them as its candidate.
		type draftRow struct {
			id   objectids.ApplicationVersionID
			meta []byte
		}
		var drafts []draftRow
		if err := collect(ctx, tx, fmt.Sprintf(`
SELECT id, COALESCE(meta, '{}'::jsonb)::text::bytea FROM %s.application_versions
WHERE application_id = $1 AND status = 'draft'
ORDER BY created_at DESC, id DESC FOR UPDATE`, schema), []any{agent.ApplicationID}, func(r pgx.Rows) error {
			var row draftRow
			if err := r.Scan(&row.id, &row.meta); err != nil {
				return err
			}
			drafts = append(drafts, row)
			return nil
		}); err != nil {
			return nil, fmt.Errorf("agent workforce: read the drafts: %w", err)
		}
		if len(drafts) == 0 && len(releases.Versions) == 0 {
			return nil, agentworkforce.Refuse(agentworkforce.StateConflictCode, "The agent has no published or draft version to narrow.")
		}
		if len(drafts) > 0 {
			// draft_version_id is the newest draft, as before; the toolkits
			// detached from any draft are listed once.
			detachedAll := []objectids.ToolkitID{}
			for _, draft := range drafts {
				_, detached, err := narrowVersion(ctx, tx, schema, draft.id, draft.meta, narrowing)
				if err != nil {
					return nil, err
				}
				for _, id := range detached {
					if !slices.Contains(detachedAll, id) {
						detachedAll = append(detachedAll, id)
					}
				}
			}
			applied["draft_version_id"] = drafts[0].id
			// detached_toolkit_ids are the drafts', as before issue 1873;
			// each published version lists its own in published_versions.
			applied["detached_toolkit_ids"] = detachedAll
		}
		applied["published_versions"] = releases.Versions
		for _, version := range releases.Versions {
			published = published || version.Narrowed
		}
		// release_id is the narrowed release the head points at now; it is
		// absent when the head's own version had nothing to narrow (the
		// head stayed where it was).
		if releases.ReleaseID.Valid() {
			applied["release_id"] = releases.ReleaseID
			applied["published_version_id"] = releases.VersionID
		}
	}
	if narrowing.ProactivityOff {
		stopped, err := stopHeartbeat(ctx, tx, schema, agent.ApplicationID)
		if err != nil {
			return nil, err
		}
		applied["heartbeat_stopped"] = stopped
	}
	if narrowing.RemoveLead {
		leads, err := dropLeads(ctx, tx, schema, agent.ApplicationID, agent.ProjectID)
		if err != nil {
			return nil, err
		}
		applied["leads_removed"] = leads
	}
	applied["narrowing"] = narrowing
	// published: at least one new release carries the narrowing and is
	// live now.
	// publish_needed stays in the record for older readers; it is always
	// false now, because nothing waits for the owner to publish.
	applied["published"] = published
	applied["publish_needed"] = false
	return applied, nil
}

// narrowedRelease is one published version a demotion narrowed.
type narrowedRelease struct {
	VersionID objectids.ApplicationVersionID `json:"version_id"`
	// Narrowed: the narrowing changed the version (it is live now).
	Narrowed bool `json:"narrowed"`
	// ReleaseID is the release recorded from the narrowed version; zero
	// when the version did not change, or when the head's version did not
	// change (publishNarrowing says why).
	ReleaseID          objectids.ReleaseID   `json:"release_id"`
	DetachedToolkitIDs []objectids.ToolkitID `json:"detached_toolkit_ids"`
}

// narrowedPublish is what publishNarrowing did.
type narrowedPublish struct {
	Versions []narrowedRelease
	// VersionID and ReleaseID: the published release the head points at
	// after the demotion, when the demotion recorded it.
	VersionID objectids.ApplicationVersionID
	ReleaseID objectids.ReleaseID
}

// publishNarrowing narrows every published version of the agent and
// records a release from each one it changed (demote has the rules). The
// head release's version goes last, so the head ends on its new release.
func (s *AgentWorkforce) publishNarrowing(ctx context.Context, tx pgx.Tx, agent WorkforceAgent, schema string, narrowing agentworkforce.Narrowing, actorID objectids.UserID, proposalID objectids.ObjectID) (narrowedPublish, error) {
	out := narrowedPublish{Versions: []narrowedRelease{}}
	type versionRow struct {
		id   objectids.ApplicationVersionID
		name string
		meta []byte
	}
	var rows []versionRow
	if err := collect(ctx, tx, fmt.Sprintf(`
SELECT id, name, COALESCE(meta, '{}'::jsonb)::text::bytea FROM %s.application_versions
WHERE application_id = $1 AND status = 'published'
ORDER BY created_at, id FOR UPDATE`, schema), []any{agent.ApplicationID}, func(r pgx.Rows) error {
		var row versionRow
		if err := r.Scan(&row.id, &row.name, &row.meta); err != nil {
			return err
		}
		rows = append(rows, row)
		return nil
	}); err != nil {
		return out, fmt.Errorf("agent workforce: read the published versions: %w", err)
	}
	if len(rows) == 0 {
		return out, nil
	}
	// The head's version. The head row is locked after the version rows,
	// in the publish path's order.
	var headVersionID objectids.ApplicationVersionID
	err := tx.QueryRow(ctx, `
SELECT r.application_version_id
FROM elitea_lifecycle.application_release_heads AS h
JOIN elitea_lifecycle.application_releases AS r ON r.id = h.release_id
WHERE h.tenant_project_id = $1 AND h.application_id = $2
FOR UPDATE OF h`, agent.ProjectID, agent.ApplicationID).Scan(&headVersionID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return out, fmt.Errorf("agent workforce: read the release head: %w", err)
	}
	// The head's version last; without a head, the newest version is last.
	slices.SortStableFunc(rows, func(a, b versionRow) int {
		switch {
		case a.id == headVersionID:
			return 1
		case b.id == headVersionID:
			return -1
		}
		return 0
	})
	// Pass one: narrow every published version in place, its catalogue
	// twin with it, and withdraw its wide releases (so a rollback cannot
	// point the head back at them).
	changed := make([]bool, len(rows))
	for i, row := range rows {
		versionChanged, detached, err := narrowVersion(ctx, tx, schema, row.id, row.meta, narrowing)
		if err != nil {
			return out, err
		}
		changed[i] = versionChanged
		out.Versions = append(out.Versions, narrowedRelease{VersionID: row.id, Narrowed: versionChanged, DetachedToolkitIDs: detached})
		if !versionChanged {
			continue
		}
		if err := narrowPublicTwins(ctx, tx, agent.ProjectID, row.id, narrowing); err != nil {
			return out, err
		}
		if err := withdrawVersions(ctx, pgxExecutor{queryer: tx}, agent.ProjectID, []objectids.ApplicationVersionID{row.id}, actorID); err != nil {
			return out, err
		}
	}
	// Pass two: record the new releases, the head's version last, so the
	// head release keeps the highest id. The run resolver reads a head
	// older than a version's own newest release as a rollback and runs the
	// head instead (resolveRunRelease), so a new release of an older
	// version under an unchanged head would make that version run the
	// head's definition. When the head's version had nothing to narrow, no
	// release is recorded: the head stays as it is, and a run of a
	// narrowed older version executes the narrowed row as it stands (its
	// wide releases are withdrawn).
	if !changed[len(rows)-1] {
		if slices.Contains(changed, true) {
			return out, s.appendDemotionPublished(ctx, tx, agent, actorID, proposalID, nil)
		}
		return out, nil
	}
	releases := &AgentReleases{publicProjectID: func() objectids.ProjectID { return publicproject.ID() }}
	recorded := []objectids.ReleaseID{}
	for i, row := range rows {
		if !changed[i] {
			continue
		}
		// The release is cut from the published version itself, so the
		// version is its own source. RecordPublishedTx is the publish
		// path's release recorder: definition, digest, toolkit pins and
		// the head pointer.
		releaseID, err := releases.RecordPublishedTx(ctx, tx, agent.ProjectID, agent.ApplicationID, row.id, row.id, row.name, actorID)
		if err != nil {
			return out, fmt.Errorf("agent workforce: record the narrowed release: %w", err)
		}
		out.Versions[i].ReleaseID = releaseID
		recorded = append(recorded, releaseID)
	}
	out.VersionID, out.ReleaseID = rows[len(rows)-1].id, recorded[len(recorded)-1]
	if _, err := tx.Exec(ctx, `
UPDATE elitea_lifecycle.application_release_heads SET reason = $3
WHERE tenant_project_id = $1 AND application_id = $2 AND release_id = $4`,
		agent.ProjectID, agent.ApplicationID, fmt.Sprintf("Demotion approved on workforce proposal %s.", proposalID), out.ReleaseID); err != nil {
		return out, fmt.Errorf("agent workforce: label the release head: %w", err)
	}
	return out, s.appendDemotionPublished(ctx, tx, agent, actorID, proposalID, recorded)
}

// appendDemotionPublished records, in the decision's transaction, that a
// demotion narrowed the published versions and the releases it recorded.
func (s *AgentWorkforce) appendDemotionPublished(ctx context.Context, tx pgx.Tx, agent WorkforceAgent, actorID objectids.UserID, proposalID objectids.ObjectID, recorded []objectids.ReleaseID) error {
	reasons := []string{"agent:" + agent.ApplicationID.String()}
	for _, id := range recorded {
		reasons = append(reasons, "release:"+id.String())
	}
	return s.append(ctx, tx, agent.ProjectID, "agent.workforce.demotion_published", personRef(actorID),
		proposalRef(proposalID), "", reasons...)
}

// narrowVersion applies the version-level narrowing to one version: its
// meta (only the keys NarrowMeta narrows) and its toolkit attachments.
// changed reports whether anything in the version changed.
func narrowVersion(ctx context.Context, tx pgx.Tx, schema string, versionID objectids.ApplicationVersionID, rawMeta []byte, narrowing agentworkforce.Narrowing) (bool, []objectids.ToolkitID, error) {
	meta := map[string]any{}
	if err := json.Unmarshal(rawMeta, &meta); err != nil {
		return false, nil, fmt.Errorf("agent workforce: decode the version meta: %w", err)
	}
	before, err := json.Marshal(meta)
	if err != nil {
		return false, nil, fmt.Errorf("agent workforce: encode the version meta: %w", err)
	}
	after, err := json.Marshal(agentworkforce.NarrowMeta(meta, narrowing))
	if err != nil {
		return false, nil, fmt.Errorf("agent workforce: encode the version meta: %w", err)
	}
	changed := string(before) != string(after)
	if changed {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s.application_versions SET meta = $2::jsonb WHERE id = $1`, schema),
			versionID, string(after)); err != nil {
			return false, nil, fmt.Errorf("agent workforce: write the version meta: %w", err)
		}
	}
	detached, err := detachToolkits(ctx, tx, schema, versionID, narrowing)
	if err != nil {
		return false, nil, err
	}
	return changed || len(detached) > 0, detached, nil
}

// narrowPublicTwins applies the meta narrowing to the catalogue twins of a
// published version in the public project's schema (the twin carries no
// toolkit attachments; see eliteacore's catalog_mirror.go). The public
// project's own versions have no twin.
func narrowPublicTwins(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, versionID objectids.ApplicationVersionID, narrowing agentworkforce.Narrowing) error {
	public := publicproject.ID()
	if projectID == public {
		return nil
	}
	schema, err := tenantschema.Quote(public.String())
	if err != nil {
		return nil
	}
	schemaName, err := tenantschema.Name(public.String())
	if err != nil {
		return nil
	}
	var hasTwins bool
	if err := tx.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM information_schema.columns
               WHERE table_schema = $1 AND table_name = 'application_versions' AND column_name = 'shared_owner_id')`,
		schemaName).Scan(&hasTwins); err != nil {
		return fmt.Errorf("agent workforce: probe the catalogue: %w", err)
	}
	if !hasTwins {
		return nil
	}
	type twin struct {
		id   objectids.ApplicationVersionID
		meta []byte
	}
	var twins []twin
	if err := collect(ctx, tx, fmt.Sprintf(`
SELECT id, COALESCE(meta, '{}'::jsonb)::text::bytea FROM %s.application_versions
WHERE shared_owner_id = $1 AND shared_id = $2 FOR UPDATE`, schema), []any{projectID, versionID}, func(r pgx.Rows) error {
		var row twin
		if err := r.Scan(&row.id, &row.meta); err != nil {
			return err
		}
		twins = append(twins, row)
		return nil
	}); err != nil {
		return fmt.Errorf("agent workforce: read the catalogue twins: %w", err)
	}
	for _, row := range twins {
		meta := map[string]any{}
		if err := json.Unmarshal(row.meta, &meta); err != nil {
			return fmt.Errorf("agent workforce: decode the catalogue twin meta: %w", err)
		}
		encoded, err := json.Marshal(agentworkforce.NarrowMeta(meta, narrowing))
		if err != nil {
			return fmt.Errorf("agent workforce: encode the catalogue twin meta: %w", err)
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s.application_versions SET meta = $2::jsonb WHERE id = $1`, schema),
			row.id, string(encoded)); err != nil {
			return fmt.Errorf("agent workforce: narrow the catalogue twin: %w", err)
		}
	}
	return nil
}

// stopHeartbeat disables the agent's heartbeat (tenant 0166, #1618) at
// once. A demotion also narrows the release's proactivity block (the block
// the heartbeat reads), and a retirement unpublishes it; the row is
// disabled too, so the heartbeat stops in this transaction whatever the
// release carries. stopped is false without an enabled row, or on a tenant
// schema older than 0166.
func stopHeartbeat(ctx context.Context, tx pgx.Tx, schema string, applicationID objectids.ApplicationID) (bool, error) {
	exists, err := relationExists(ctx, tx, schema+".agent_heartbeat_settings")
	if err != nil || !exists {
		return false, err
	}
	tag, err := tx.Exec(ctx, fmt.Sprintf(`
UPDATE %s.agent_heartbeat_settings SET enabled = false, updated_at = clock_timestamp()
WHERE application_id = $1 AND enabled`, schema), applicationID)
	if err != nil {
		return false, fmt.Errorf("agent workforce: stop the heartbeat: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// detachToolkits removes the named toolkits, and those of a type outside
// the ceiling, from one version (a published version or the draft): only
// the attachment rows go, the toolkit rows stay. Sub-agent entries are not
// toolkits and stay.
func detachToolkits(ctx context.Context, tx pgx.Tx, schema string, versionID objectids.ApplicationVersionID, narrowing agentworkforce.Narrowing) ([]objectids.ToolkitID, error) {
	if len(narrowing.RemoveToolkitIDs) == 0 && len(narrowing.ToolkitTypeCeiling) == 0 {
		return []objectids.ToolkitID{}, nil
	}
	ceiling := narrowing.ToolkitTypeCeiling
	if ceiling == nil {
		ceiling = []string{}
	}
	rows, err := tx.Query(ctx, fmt.Sprintf(`
DELETE FROM %[1]s.entity_tool_mapping AS mapping
USING %[1]s.elitea_tools AS tool
WHERE tool.id = mapping.tool_id AND mapping.entity_version_id = $1 AND mapping.entity_type IN ('agent', 'application')
  AND tool.type <> 'application'
  AND (mapping.tool_id = ANY($2)
       OR (cardinality($3::text[]) > 0 AND NOT (lower(tool.type) = ANY($3::text[]))))
RETURNING mapping.tool_id`, schema), versionID, narrowing.RemoveToolkitIDs, ceiling)
	if err != nil {
		return nil, fmt.Errorf("agent workforce: detach the toolkits: %w", err)
	}
	defer rows.Close()
	detached := []objectids.ToolkitID{}
	for rows.Next() {
		var id objectids.ToolkitID
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("agent workforce: detach the toolkits: %w", err)
		}
		detached = append(detached, id)
	}
	slices.SortFunc(detached, objectids.ToolkitID.Compare)
	return slices.Compact(detached), rows.Err()
}

// agentParticipantsSQL is the participants of the project's conversations
// that are this agent (entity_meta id, and project when it names one).
const agentParticipantsSQL = `
SELECT participant.id FROM %[1]s.chat_participants AS participant
WHERE participant.entity_name = 'application'
  AND participant.entity_meta ->> 'id' = $1::text
  AND (participant.entity_meta ->> 'project_id' IS NULL OR participant.entity_meta ->> 'project_id' = $2::text)`

// dropLeads clears the agent as the lead of every conversation it leads:
// the floor goes back to addressed.
func dropLeads(ctx context.Context, tx pgx.Tx, schema string, applicationID objectids.ApplicationID, projectID objectids.ProjectID) (int64, error) {
	tag, err := tx.Exec(ctx, fmt.Sprintf(`
UPDATE %[1]s.chat_conversations AS conversation
SET meta = conversation.meta - 'floor'
WHERE conversation.meta -> 'floor' ->> 'lead_participant_id' IN (
    SELECT participant.id::text FROM (`+agentParticipantsSQL+`) AS participant)`, schema),
		applicationID.String(), projectID.String())
	if err != nil {
		return 0, fmt.Errorf("agent workforce: drop the lead roles: %w", err)
	}
	return tag.RowsAffected(), nil
}

/* ── suspend ───────────────────────────────────────────────────────────── */

func suspendForDismissal(ctx context.Context, tx pgx.Tx, agent WorkforceAgent, actorID objectids.UserID, proposalID objectids.ObjectID) (objectids.ObjectID, error) {
	if agent.SuspensionID != nil {
		return objectids.ObjectID{}, agentworkforce.Refuse(agentworkforce.StateConflictCode, "The agent is already suspended.")
	}
	created, err := (&ExecutionSuspensionRepository{}).CreateSuspensionTx(ctx, tx, safety.NewSuspension{
		Target:  safety.Target{Scope: safety.ScopeAgent, ProjectID: agent.ProjectID, ApplicationID: agent.ApplicationID},
		Reason:  fmt.Sprintf("Dismissal ladder: suspension approved on workforce proposal %s.", proposalID),
		ActorID: actorID, Source: safety.SourceDismissal, ResumeRequires: safety.ResumeAnyAdmin,
		Detail: map[string]any{"workforce_proposal_id": proposalID},
	})
	var already *safety.AlreadySuspendedError
	if errors.As(err, &already) {
		return objectids.ObjectID{}, agentworkforce.Refuse(agentworkforce.StateConflictCode, "The agent is already suspended.")
	}
	if err != nil {
		return objectids.ObjectID{}, fmt.Errorf("agent workforce: suspend the agent: %w", err)
	}
	return created.ID, nil
}

// resumeDismissalSuspension resumes the agent's active dismissal
// suspension. Another source's suspension stays (the breaker's, a
// certification lapse, an administrator's).
func resumeDismissalSuspension(ctx context.Context, tx pgx.Tx, agent WorkforceAgent, actorID objectids.UserID, reason string) ([]objectids.ObjectID, error) {
	rows, err := tx.Query(ctx, `
UPDATE elitea_runtime.execution_suspensions
SET resumed_at = greatest(clock_timestamp(), created_at), resumed_by = $3, resume_reason = $4
WHERE scope = 'agent' AND project_id = $1 AND scope_key = $2 AND resumed_at IS NULL AND source = 'dismissal'
RETURNING id`, agent.ProjectID, agent.ApplicationID.String(), actorID, reason)
	if err != nil {
		return nil, fmt.Errorf("agent workforce: resume the dismissal suspension: %w", err)
	}
	defer rows.Close()
	var ids []objectids.ObjectID
	for rows.Next() {
		var id objectids.ObjectID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	signalSuspensionEnds(ctx, tx, ids, actorID)
	return ids, nil
}

// resumeSuspensionByID resumes one active dismissal suspension of the
// agent, the one a proposal made. Already resumed, or not a dismissal one:
// nothing.
func resumeSuspensionByID(ctx context.Context, tx pgx.Tx, agent WorkforceAgent, id objectids.ObjectID, actorID objectids.UserID, reason string) ([]objectids.ObjectID, error) {
	tag, err := tx.Exec(ctx, `
UPDATE elitea_runtime.execution_suspensions
SET resumed_at = greatest(clock_timestamp(), created_at), resumed_by = $4, resume_reason = $5
WHERE id = $3 AND scope = 'agent' AND project_id = $1 AND scope_key = $2 AND resumed_at IS NULL AND source = 'dismissal'`,
		agent.ProjectID, agent.ApplicationID.String(), id, actorID, reason)
	if err != nil {
		return nil, fmt.Errorf("agent workforce: resume the dismissal suspension: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil, nil
	}
	signalSuspensionEnds(ctx, tx, []objectids.ObjectID{id}, actorID)
	return []objectids.ObjectID{id}, nil
}

/* ── retire ────────────────────────────────────────────────────────────── */

// retireSnapshot is what retirement changed, so a reinstatement restores it.
type retireSnapshot struct {
	PublishedVersions []snapshotVersion     `json:"published_versions"`
	WithdrawnReleases []objectids.ReleaseID `json:"withdrawn_releases"`
	// HeadReleaseID is empty when the agent had no head release.
	HeadReleaseID *objectids.ReleaseID `json:"head_release_id"`
	Rosters       []snapshotRoster     `json:"rosters"`
	Leads         []snapshotLead       `json:"leads"`
	Schedules     []objectids.ObjectID `json:"schedules"`
	Triggers      []objectids.ObjectID `json:"triggers"`
	Teams         []snapshotTeam       `json:"teams"`
	// Heartbeat: retirement disabled the agent's heartbeat row (#1618).
	Heartbeat bool `json:"heartbeat,omitempty"`
	// PublicTwins: the catalogue entries retirement removed.
	PublicTwins snapshotTwins `json:"public_twins,omitzero"`
}

// snapshotTwins are the public project's rows of a published agent's
// catalogue entry, whole (to_jsonb), as the retirement deleted them.
type snapshotTwins struct {
	Applications []json.RawMessage `json:"applications,omitempty"`
	Versions     []json.RawMessage `json:"versions,omitempty"`
}

type snapshotVersion struct {
	ID     objectids.ApplicationVersionID `json:"id"`
	Status string                         `json:"status"`
}

type snapshotRoster struct {
	ConversationID objectids.ConversationID `json:"conversation_id"`
	ParticipantID  objectids.ParticipantID  `json:"participant_id"`
	EntitySettings json.RawMessage          `json:"entity_settings"`
	Persona        json.RawMessage          `json:"persona,omitempty"`
}

type snapshotLead struct {
	ConversationID objectids.ConversationID `json:"conversation_id"`
	Floor          json.RawMessage          `json:"floor"`
}

type snapshotTeam struct {
	TeamID   objectids.AgentTeamID          `json:"team_id"`
	Position int                            `json:"position"`
	Version  objectids.ApplicationVersionID `json:"version_id"`
	Name     string                         `json:"name"`
	// LeadPosition: the team's lead was this member (the team falls back to
	// addressed while it is retired).
	Lead bool `json:"lead"`
}

// retire unpublishes the agent, takes it out of rosters, leads, saved teams
// and schedules, records all of it in the retire snapshot, and moves the
// registry to retired.
func (s *AgentWorkforce) retire(ctx context.Context, tx pgx.Tx, agent WorkforceAgent, actorID objectids.UserID) (map[string]any, error) {
	schema, err := tenantschema.Quote(agent.ProjectID.String())
	if err != nil {
		return nil, agentworkforce.Refuse(agentworkforce.InvalidCode, "The project id is invalid.")
	}
	app := agent.ApplicationID.String()
	project := agent.ProjectID.String()
	var snap retireSnapshot

	// Published versions: back to draft, their catalogue twins gone, their
	// releases withdrawn (the same three steps as the unpublish route).
	if err := collect(ctx, tx, fmt.Sprintf(`
UPDATE %s.application_versions AS v SET status = 'draft'
FROM (SELECT id, status FROM %s.application_versions WHERE application_id = $1 AND status IN ('published', 'embedded') FOR UPDATE) AS old
WHERE v.id = old.id
RETURNING old.id, old.status`, schema, schema), []any{agent.ApplicationID}, func(rows pgx.Rows) error {
		var version snapshotVersion
		if err := rows.Scan(&version.ID, &version.Status); err != nil {
			return err
		}
		snap.PublishedVersions = append(snap.PublishedVersions, version)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("agent workforce: unpublish: %w", err)
	}
	versionIDs := make([]objectids.ApplicationVersionID, 0, len(snap.PublishedVersions))
	for _, version := range snap.PublishedVersions {
		versionIDs = append(versionIDs, version.ID)
	}
	if err := tx.QueryRow(ctx, `
SELECT (SELECT release_id FROM elitea_lifecycle.application_release_heads
        WHERE tenant_project_id = $1 AND application_id = $2)`,
		agent.ProjectID, agent.ApplicationID).Scan(&snap.HeadReleaseID); err != nil {
		return nil, fmt.Errorf("agent workforce: read the release head: %w", err)
	}
	if err := collect(ctx, tx, `
SELECT id FROM elitea_lifecycle.application_releases
WHERE tenant_project_id = $1 AND application_version_id = ANY($2) AND state = 'published'`,
		[]any{agent.ProjectID, versionIDs}, func(rows pgx.Rows) error {
			var id objectids.ReleaseID
			if err := rows.Scan(&id); err != nil {
				return err
			}
			snap.WithdrawnReleases = append(snap.WithdrawnReleases, id)
			return nil
		}); err != nil {
		return nil, fmt.Errorf("agent workforce: read the releases: %w", err)
	}
	if len(versionIDs) > 0 {
		twins, err := removePublicTwins(ctx, tx, agent.ProjectID, versionIDs)
		if err != nil {
			return nil, err
		}
		snap.PublicTwins = twins
		if err := withdrawVersions(ctx, pgxExecutor{queryer: tx}, agent.ProjectID, versionIDs, actorID); err != nil {
			return nil, err
		}
	}

	// Leads first (they name a participant the roster removal deletes).
	if err := collect(ctx, tx, fmt.Sprintf(`
WITH led AS (
    SELECT conversation.id, conversation.meta -> 'floor' AS floor
    FROM %[1]s.chat_conversations AS conversation
    WHERE conversation.meta -> 'floor' ->> 'lead_participant_id' IN (
        SELECT participant.id::text FROM (`+agentParticipantsSQL+`) AS participant)
    FOR UPDATE
)
UPDATE %[1]s.chat_conversations AS conversation
SET meta = conversation.meta - 'floor'
FROM led WHERE led.id = conversation.id
RETURNING conversation.id, led.floor::text`, schema), []any{app, project}, func(rows pgx.Rows) error {
		var lead snapshotLead
		var floor string
		if err := rows.Scan(&lead.ConversationID, &floor); err != nil {
			return err
		}
		lead.Floor = json.RawMessage(floor)
		snap.Leads = append(snap.Leads, lead)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("agent workforce: drop the lead roles: %w", err)
	}
	if err := collect(ctx, tx, fmt.Sprintf(`
DELETE FROM %[1]s.chat_participant_mapping AS mapping
WHERE mapping.participant_id IN (SELECT participant.id FROM (`+agentParticipantsSQL+`) AS participant)
RETURNING mapping.conversation_id, mapping.participant_id, mapping.entity_settings::text, COALESCE(mapping.persona::text, '')`, schema),
		[]any{app, project}, func(rows pgx.Rows) error {
			var roster snapshotRoster
			var settings, persona string
			if err := rows.Scan(&roster.ConversationID, &roster.ParticipantID, &settings, &persona); err != nil {
				return err
			}
			roster.EntitySettings = json.RawMessage(settings)
			if persona != "" {
				roster.Persona = json.RawMessage(persona)
			}
			snap.Rosters = append(snap.Rosters, roster)
			return nil
		}); err != nil {
		return nil, fmt.Errorf("agent workforce: take the agent out of the rosters: %w", err)
	}
	teams, err := removeFromTeams(ctx, tx, agent)
	if err != nil {
		return nil, err
	}
	snap.Teams = teams

	pipelines, err := relationExists(ctx, tx, schema+".pipeline_schedules")
	if err != nil {
		return nil, err
	}
	if pipelines {
		if err := collect(ctx, tx, fmt.Sprintf(`
	UPDATE %s.pipeline_schedules SET active = false, updated_at = now()
	WHERE application_id = $1 AND active RETURNING id`, schema), []any{agent.ApplicationID}, func(rows pgx.Rows) error {
			var id objectids.ObjectID
			if err := rows.Scan(&id); err != nil {
				return err
			}
			snap.Schedules = append(snap.Schedules, id)
			return nil
		}); err != nil {
			return nil, fmt.Errorf("agent workforce: turn the schedules off: %w", err)
		}
		if err := collect(ctx, tx, fmt.Sprintf(`
	UPDATE %s.pipeline_triggers SET revoked_at = now(), revoked_by = $2
	WHERE application_id = $1 AND revoked_at IS NULL RETURNING id`, schema), []any{agent.ApplicationID, nullableID(actorID)},
			func(rows pgx.Rows) error {
				var id objectids.ObjectID
				if err := rows.Scan(&id); err != nil {
					return err
				}
				snap.Triggers = append(snap.Triggers, id)
				return nil
			}); err != nil {
			return nil, fmt.Errorf("agent workforce: revoke the triggers: %w", err)
		}
	}

	if snap.Heartbeat, err = stopHeartbeat(ctx, tx, schema, agent.ApplicationID); err != nil {
		return nil, err
	}
	// Runs in flight end now, the way an agent suspension ends them (the
	// durable desired-state cancel); admission refuses new ones once the
	// registry says retired, below.
	cancelled := int64(0)
	if statement, args, ok := suspensionCancelSQL(safety.Target{
		Scope: safety.ScopeAgent, ProjectID: agent.ProjectID, ApplicationID: agent.ApplicationID,
	}, cancelUntyped); ok {
		tag, err := tx.Exec(ctx, statement, args...)
		if err != nil {
			return nil, fmt.Errorf("agent workforce: cancel the runs in flight: %w", err)
		}
		cancelled = tag.RowsAffected()
	}

	encoded, err := json.Marshal(snap)
	if err != nil {
		return nil, fmt.Errorf("agent workforce: encode the retire snapshot: %w", err)
	}
	now := s.now().UTC()
	reinstateUntil := now.Add(agentworkforce.ReinstateWindow)
	if _, err := tx.Exec(ctx, `
UPDATE elitea_lifecycle.agent_registry
SET lifecycle_state = 'retired', retired_at = $3, retired_by = $4, reinstate_until = $5, purge_after = $5,
    retire_snapshot = $6::jsonb, updated_at = clock_timestamp()
WHERE tenant_project_id = $1 AND application_id = $2`,
		agent.ProjectID, agent.ApplicationID, now, nullableID(actorID), reinstateUntil, string(encoded)); err != nil {
		return nil, fmt.Errorf("agent workforce: retire the registry row: %w", err)
	}
	return map[string]any{
		"unpublished_versions": len(snap.PublishedVersions), "withdrawn_releases": len(snap.WithdrawnReleases),
		"rosters_left": len(snap.Rosters), "leads_removed": len(snap.Leads), "teams_left": len(snap.Teams),
		"schedules_off": len(snap.Schedules), "triggers_revoked": len(snap.Triggers),
		"heartbeat_stopped": snap.Heartbeat, "cancelled_runs": cancelled, "reinstate_until": reinstateUntil, "retired_at": now,
	}, nil
}

func collect(ctx context.Context, tx pgx.Tx, statement string, args []any, scan func(pgx.Rows) error) error {
	rows, err := tx.Query(ctx, statement, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// removePublicTwins deletes the catalogue twins of the versions in the
// public project's schema (eliteacore's removeCatalogTwins) and answers the
// rows it deleted, so a reinstatement puts the catalogue entry back.
func removePublicTwins(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, versionIDs []objectids.ApplicationVersionID) (snapshotTwins, error) {
	none := snapshotTwins{}
	public := publicproject.ID()
	if projectID == public {
		return none, nil
	}
	schema, err := tenantschema.Quote(public.String())
	if err != nil {
		return none, nil
	}
	schemaName, err := tenantschema.Name(public.String())
	if err != nil {
		return none, nil
	}
	var hasTwins bool
	if err := tx.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM information_schema.columns
               WHERE table_schema = $1 AND table_name = 'application_versions' AND column_name = 'shared_owner_id')`,
		schemaName).Scan(&hasTwins); err != nil {
		return none, fmt.Errorf("agent workforce: probe the catalogue: %w", err)
	}
	if !hasTwins {
		return none, nil
	}
	var twins snapshotTwins
	if err := collect(ctx, tx, fmt.Sprintf(`
DELETE FROM %s.application_versions AS v WHERE v.shared_owner_id = $1 AND v.shared_id = ANY($2)
RETURNING to_jsonb(v)::text`, schema), []any{projectID, versionIDs}, func(rows pgx.Rows) error {
		var row string
		if err := rows.Scan(&row); err != nil {
			return err
		}
		twins.Versions = append(twins.Versions, json.RawMessage(row))
		return nil
	}); err != nil {
		return none, fmt.Errorf("agent workforce: remove the catalogue twins: %w", err)
	}
	if err := collect(ctx, tx, fmt.Sprintf(`
DELETE FROM %[1]s.applications AS a WHERE a.shared_owner_id = $1
  AND NOT EXISTS (SELECT 1 FROM %[1]s.application_versions AS v WHERE v.application_id = a.id)
RETURNING to_jsonb(a)::text`, schema), []any{projectID}, func(rows pgx.Rows) error {
		var row string
		if err := rows.Scan(&row); err != nil {
			return err
		}
		twins.Applications = append(twins.Applications, json.RawMessage(row))
		return nil
	}); err != nil {
		return none, fmt.Errorf("agent workforce: remove the catalogue twins: %w", err)
	}
	return twins, nil
}

// snapshotRowWithGUID is the snapshot row $1 with a new GUID as its id where
// it has none (a null or missing id): the id is the object's GUID now.
const snapshotRowWithGUID = `jsonb_build_object('id', gen_random_uuid()) || jsonb_strip_nulls($1::jsonb)`

// restorePublicTwins puts the catalogue twins a retirement removed back,
// row for row (the twin carries no tool or skill attachments: see
// eliteacore's catalog_mirror.go). A row whose id or (shared_owner_id,
// shared_id) was taken since, by a republish, stays as it is now. The twin
// keeps its GUID; a snapshot taken when the column could be empty (before
// tenant 0266) gets one, because the column admits no NULL.
func restorePublicTwins(ctx context.Context, tx pgx.Tx, twins snapshotTwins) error {
	if len(twins.Applications) == 0 && len(twins.Versions) == 0 {
		return nil
	}
	schema, err := tenantschema.Quote(publicproject.ID().String())
	if err != nil {
		return nil
	}
	for _, row := range twins.Applications {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`
INSERT INTO %[1]s.applications
SELECT * FROM jsonb_populate_record(NULL::%[1]s.applications, `+snapshotRowWithGUID+`) ON CONFLICT DO NOTHING`, schema),
			string(row)); err != nil {
			return fmt.Errorf("agent workforce: restore a catalogue twin: %w", err)
		}
	}
	for _, row := range twins.Versions {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`
INSERT INTO %[1]s.application_versions
SELECT * FROM jsonb_populate_record(NULL::%[1]s.application_versions, `+snapshotRowWithGUID+`) AS v
WHERE EXISTS (SELECT 1 FROM %[1]s.applications AS a WHERE a.id = v.application_id)
ON CONFLICT DO NOTHING`, schema), string(row)); err != nil {
			return fmt.Errorf("agent workforce: restore a catalogue twin: %w", err)
		}
	}
	return nil
}

// removeFromTeams takes the agent out of the project's saved teams (shared
// 0233, issue 1620): a team whose lead it was falls back to addressed.
// A database without saved teams has none to leave.
func removeFromTeams(ctx context.Context, tx pgx.Tx, agent WorkforceAgent) ([]snapshotTeam, error) {
	var present *string
	if err := tx.QueryRow(ctx, `SELECT to_regclass('elitea_chat.agent_team_members')::text`).Scan(&present); err != nil {
		return nil, fmt.Errorf("agent workforce: probe the saved teams: %w", err)
	}
	teams := []snapshotTeam{}
	if present == nil {
		return teams, nil
	}
	if err := collect(ctx, tx, `
SELECT member.team_id, member.position, member.version_id, member.name, COALESCE(team.lead_position = member.position, false)
FROM elitea_chat.agent_team_members AS member
JOIN elitea_chat.agent_teams AS team ON team.id = member.team_id
WHERE member.agent_project_id = $1 AND member.application_id = $2
FOR UPDATE OF team, member`, []any{agent.ProjectID, agent.ApplicationID}, func(rows pgx.Rows) error {
		var team snapshotTeam
		if err := rows.Scan(&team.TeamID, &team.Position, &team.Version, &team.Name, &team.Lead); err != nil {
			return err
		}
		teams = append(teams, team)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("agent workforce: read the saved teams: %w", err)
	}
	for _, team := range teams {
		if team.Lead {
			if _, err := tx.Exec(ctx, `
UPDATE elitea_chat.agent_teams SET floor_policy = 'addressed', lead_position = NULL, updated_at = clock_timestamp()
WHERE id = $1`, team.TeamID); err != nil {
				return nil, fmt.Errorf("agent workforce: drop the team lead: %w", err)
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM elitea_chat.agent_team_members WHERE team_id = $1 AND position = $2`,
			team.TeamID, team.Position); err != nil {
			return nil, fmt.Errorf("agent workforce: leave the saved team: %w", err)
		}
	}
	return teams, nil
}

/* ── reinstate ─────────────────────────────────────────────────────────── */

// Reinstate brings a retired agent back within the reinstate window: what
// retirement changed is restored from the snapshot, a dismissal suspension
// is resumed and the watch flag is cleared.
func (s *AgentWorkforce) Reinstate(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID, actor WorkforceActor, reason string) (WorkforceAgent, error) {
	if !actor.Manager {
		return WorkforceAgent{}, agentworkforce.Refuse(agentworkforce.ForbiddenCode, "Only an agent manager reinstates an agent.")
	}
	if _, err := agentworkforce.CheckNote(reason, agentworkforce.MaxNoteBytes); err != nil {
		return WorkforceAgent{}, err
	}
	var resumed []objectids.ObjectID
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		agent, err := readWorkforceAgent(ctx, tx, projectID, applicationID, true)
		if err != nil {
			return err
		}
		if agent.State != agentworkforce.StateRetired {
			return agentworkforce.Refuse(agentworkforce.StateConflictCode, "The agent is not retired.")
		}
		resumed, err = s.reinstate(ctx, tx, agent, actor.UserID, "manager")
		return err
	})
	if err != nil {
		return WorkforceAgent{}, err
	}
	s.notify(resumed...)
	return s.Agent(ctx, projectID, applicationID)
}

func (s *AgentWorkforce) reinstate(ctx context.Context, tx pgx.Tx, agent WorkforceAgent, actorID objectids.UserID, via string) ([]objectids.ObjectID, error) {
	if agent.ReinstateUntil == nil || s.now().After(*agent.ReinstateUntil) {
		return nil, agentworkforce.Refuse(agentworkforce.ReinstateClosedCode, "The 30-day reinstate window has closed.")
	}
	schema, err := tenantschema.Quote(agent.ProjectID.String())
	if err != nil {
		return nil, agentworkforce.Refuse(agentworkforce.InvalidCode, "The project id is invalid.")
	}
	var raw []byte
	if err := tx.QueryRow(ctx, `
SELECT COALESCE(retire_snapshot, '{}'::jsonb)::text::bytea FROM elitea_lifecycle.agent_registry
WHERE tenant_project_id = $1 AND application_id = $2`, agent.ProjectID, agent.ApplicationID).Scan(&raw); err != nil {
		return nil, fmt.Errorf("agent workforce: read the retire snapshot: %w", err)
	}
	var snap retireSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return nil, fmt.Errorf("agent workforce: decode the retire snapshot: %w", err)
	}

	for _, version := range snap.PublishedVersions {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`
UPDATE %s.application_versions SET status = $2 WHERE id = $1 AND application_id = $3 AND status = 'draft'`, schema),
			version.ID, version.Status, agent.ApplicationID); err != nil {
			return nil, fmt.Errorf("agent workforce: republish: %w", err)
		}
	}
	if err := restorePublicTwins(ctx, tx, snap.PublicTwins); err != nil {
		return nil, err
	}
	// A release is immutable but its state: the withdrawn ones go back to
	// published, and the head points where it pointed.
	if len(snap.WithdrawnReleases) > 0 {
		if _, err := tx.Exec(ctx, `
UPDATE elitea_lifecycle.application_releases SET state = 'published', withdrawn_at = NULL, withdrawn_by = NULL
WHERE tenant_project_id = $1 AND id = ANY($2::uuid[]) AND state = 'withdrawn'`,
			agent.ProjectID, snap.WithdrawnReleases); err != nil {
			return nil, fmt.Errorf("agent workforce: restore the releases: %w", err)
		}
	}
	if snap.HeadReleaseID != nil && snap.HeadReleaseID.Valid() {
		if _, err := tx.Exec(ctx, `
INSERT INTO elitea_lifecycle.application_release_heads (tenant_project_id, application_id, release_id, pointed_by, cause, reason)
VALUES ($1, $2, $3, $4, 'rollback', 'Reinstated by the agent workforce.')
ON CONFLICT (tenant_project_id, application_id)
DO UPDATE SET release_id = EXCLUDED.release_id, pointed_by = EXCLUDED.pointed_by, pointed_at = clock_timestamp(),
              cause = EXCLUDED.cause, reason = EXCLUDED.reason`,
			agent.ProjectID, agent.ApplicationID, *snap.HeadReleaseID, nullableID(actorID)); err != nil {
			return nil, fmt.Errorf("agent workforce: restore the release head: %w", err)
		}
	}
	for _, roster := range snap.Rosters {
		persona := any(nil)
		if len(roster.Persona) > 0 {
			persona = string(roster.Persona)
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`
INSERT INTO %[1]s.chat_participant_mapping (conversation_id, participant_id, entity_settings, persona, created_at)
SELECT $1, $2, $3::jsonb, $4::jsonb, now() AT TIME ZONE 'UTC'
WHERE EXISTS (SELECT 1 FROM %[1]s.chat_conversations WHERE id = $1)
  AND EXISTS (SELECT 1 FROM %[1]s.chat_participants WHERE id = $2)
ON CONFLICT (participant_id, conversation_id) DO NOTHING`, schema),
			roster.ConversationID, roster.ParticipantID, string(roster.EntitySettings), persona); err != nil {
			return nil, fmt.Errorf("agent workforce: restore a roster: %w", err)
		}
	}
	for _, lead := range snap.Leads {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`
UPDATE %s.chat_conversations SET meta = jsonb_set(meta, '{floor}', $2::jsonb)
WHERE id = $1 AND NOT (meta ? 'floor')`, schema), lead.ConversationID, string(lead.Floor)); err != nil {
			return nil, fmt.Errorf("agent workforce: restore a lead: %w", err)
		}
	}
	for _, team := range snap.Teams {
		if _, err := tx.Exec(ctx, `
INSERT INTO elitea_chat.agent_team_members (team_id, position, application_id, agent_project_id, version_id, name)
SELECT $1, $2, $3, $4, $5, $6
WHERE EXISTS (SELECT 1 FROM elitea_chat.agent_teams WHERE id = $1)
ON CONFLICT DO NOTHING`, team.TeamID, team.Position, agent.ApplicationID, agent.ProjectID, team.Version, team.Name); err != nil {
			return nil, fmt.Errorf("agent workforce: restore a team seat: %w", err)
		}
		if team.Lead {
			if _, err := tx.Exec(ctx, `
UPDATE elitea_chat.agent_teams SET floor_policy = 'lead', lead_position = $2, updated_at = clock_timestamp()
WHERE id = $1 AND floor_policy = 'addressed'
  AND EXISTS (SELECT 1 FROM elitea_chat.agent_team_members WHERE team_id = $1 AND position = $2 AND application_id = $3)`,
				team.TeamID, team.Position, agent.ApplicationID); err != nil {
				return nil, fmt.Errorf("agent workforce: restore a team lead: %w", err)
			}
		}
	}
	if len(snap.Schedules) > 0 {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`
UPDATE %s.pipeline_schedules SET active = true, updated_at = now() WHERE id = ANY($1::uuid[]) AND application_id = $2`, schema),
			snap.Schedules, agent.ApplicationID); err != nil {
			return nil, fmt.Errorf("agent workforce: turn the schedules back on: %w", err)
		}
	}
	if len(snap.Triggers) > 0 {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`
UPDATE %s.pipeline_triggers SET revoked_at = NULL, revoked_by = NULL WHERE id = ANY($1::uuid[]) AND application_id = $2`, schema),
			snap.Triggers, agent.ApplicationID); err != nil {
			return nil, fmt.Errorf("agent workforce: restore the triggers: %w", err)
		}
	}
	if snap.Heartbeat {
		// The next wake is now, not the stale next_wake_at of before the
		// retirement; a pause from back then is over.
		if _, err := tx.Exec(ctx, fmt.Sprintf(`
UPDATE %s.agent_heartbeat_settings
SET enabled = true, next_wake_at = clock_timestamp(), paused_until = NULL, updated_at = clock_timestamp()
WHERE application_id = $1 AND NOT enabled`, schema), agent.ApplicationID); err != nil {
			return nil, fmt.Errorf("agent workforce: restart the heartbeat: %w", err)
		}
	}
	resumed, err := resumeDismissalSuspension(ctx, tx, agent, actorID, "Reinstated.")
	if err != nil {
		return nil, err
	}
	// An automatically hired agent restarts its probation (ADR-0050
	// decision 5l): the old clock is not restored.
	probationUntil := s.now().UTC().Add(agentworkforce.ProbationWindow)
	if _, err := tx.Exec(ctx, `
UPDATE elitea_lifecycle.agent_registry
SET lifecycle_state = 'active', retired_at = NULL, retired_by = NULL, reinstate_until = NULL, purge_after = NULL,
    retire_snapshot = NULL, under_review = false, under_review_since = NULL,
    probation_until = CASE WHEN auto_hired_at IS NOT NULL THEN $3::timestamptz END,
    probation_reviewed_at = NULL, probation_reviewed_by = NULL, updated_at = clock_timestamp()
WHERE tenant_project_id = $1 AND application_id = $2`, agent.ProjectID, agent.ApplicationID, probationUntil); err != nil {
		return nil, fmt.Errorf("agent workforce: reinstate the registry row: %w", err)
	}
	if agent.AutoHiredAt != nil {
		// The new probation supersedes the earlier hire's: close its row so
		// only one auto_hire action per agent offers Undo and Keep.
		if _, err := tx.Exec(ctx, `
UPDATE elitea_lifecycle.agent_automatic_actions
SET status = 'cancelled', note = 'Superseded by the probation the reinstatement restarted.', updated_at = clock_timestamp()
WHERE project_id = $1 AND application_id = $2 AND kind = 'auto_hire' AND status = 'applied'`,
			agent.ProjectID, agent.ApplicationID); err != nil {
			return nil, fmt.Errorf("agent workforce: close the earlier hire: %w", err)
		}
		if _, err := s.insertAction(ctx, tx, agent.ProjectID, agent.ApplicationID, agentworkforce.ActionAutoHire,
			agentworkforce.RuleAutoHire, "", objectids.ObjectID{}, agentworkforce.ActionApplied, &probationUntil,
			map[string]any{"reinstated": true, "probation_until": probationUntil}, true); err != nil {
			return nil, err
		}
	}
	if err := s.append(ctx, tx, agent.ProjectID, "agent.workforce.reinstated", personRef(actorID),
		agent.ApplicationID.String(), "", "via:"+via,
		fmt.Sprintf("restored_versions:%d", len(snap.PublishedVersions)), fmt.Sprintf("restored_rosters:%d", len(snap.Rosters)),
		fmt.Sprintf("restored_schedules:%d", len(snap.Schedules))); err != nil {
		return nil, err
	}
	return resumed, nil
}

/* ── delete ────────────────────────────────────────────────────────────── */

// purge deletes a retired agent's definition and memory after the
// reinstate window, never under a legal hold. The registry row (state
// deleted), the proposals, the audit, the traces and the scorecards stay.
func (s *AgentWorkforce) purge(ctx context.Context, tx pgx.Tx, agent WorkforceAgent) (map[string]any, error) {
	if agent.LegalHold {
		return nil, agentworkforce.Refuse(agentworkforce.LegalHoldCode, "A legal hold covers this agent; it cannot be deleted.")
	}
	if agent.PurgeAfter == nil || s.now().Before(*agent.PurgeAfter) {
		return nil, &agentworkforce.Refusal{Code: agentworkforce.RetentionCode,
			Message: "The agent can be deleted once its reinstate window has passed.",
			Detail:  map[string]any{"purge_after": agent.PurgeAfter}}
	}
	schema, err := tenantschema.Quote(agent.ProjectID.String())
	if err != nil {
		return nil, agentworkforce.Refuse(agentworkforce.InvalidCode, "The project id is invalid.")
	}
	var memories int64
	for _, owned := range []string{"agent_memory_entries", "pipeline_schedules", "pipeline_triggers"} {
		exists, err := relationExists(ctx, tx, schema+"."+owned)
		if err != nil {
			return nil, err
		}
		if !exists {
			continue
		}
		tag, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s.%s WHERE application_id = $1`, schema, owned), agent.ApplicationID)
		if err != nil {
			return nil, fmt.Errorf("agent workforce: purge %s: %w", owned, err)
		}
		if owned == "agent_memory_entries" {
			memories = tag.RowsAffected()
		}
	}
	for _, child := range []struct{ table, column string }{
		{"entity_tool_mapping", "entity_version_id"},
		// The skill attachments too, so the frozen skill copies a publish
		// pinned through them are purged below (#3714).
		{"entity_skill_mapping", "entity_version_id"},
		{"application_variables", "application_version_id"},
		{"application_version_tag_association", "version_id"},
	} {
		exists, err := relationExists(ctx, tx, schema+"."+child.table)
		if err != nil {
			return nil, err
		}
		if !exists {
			continue
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s.%s WHERE %s IN (SELECT id FROM %s.application_versions WHERE application_id = $1)`,
			schema, child.table, child.column, schema), agent.ApplicationID); err != nil {
			return nil, fmt.Errorf("agent workforce: purge %s: %w", child.table, err)
		}
	}
	tag, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s.application_versions WHERE application_id = $1`, schema), agent.ApplicationID)
	if err != nil {
		return nil, fmt.Errorf("agent workforce: purge the versions: %w", err)
	}
	versions := tag.RowsAffected()
	if err := PurgeUnreferencedFrozenSkillVersionsTx(ctx, tx, schema, agent.ProjectID.String()); err != nil {
		return nil, fmt.Errorf("agent workforce: purge the frozen skill versions: %w", err)
	}
	// The applications row stays (its name labels the evidence) with no
	// versions left: nothing can run, publish or nest it.
	if _, err := tx.Exec(ctx, `
UPDATE elitea_lifecycle.agent_registry
SET lifecycle_state = 'deleted', retire_snapshot = NULL, updated_at = clock_timestamp()
WHERE tenant_project_id = $1 AND application_id = $2`, agent.ProjectID, agent.ApplicationID); err != nil {
		return nil, fmt.Errorf("agent workforce: mark the registry row deleted: %w", err)
	}
	return map[string]any{"versions_purged": versions, "memories_purged": memories}, nil
}

/* ── impact preview ────────────────────────────────────────────────────── */

// WorkforceImpact is what a stage would touch, shown before it is applied.
type WorkforceImpact struct {
	Conversations     int              `json:"conversations"`
	ConversationsLed  int              `json:"conversations_led"`
	Teams             []ImpactTeam     `json:"teams"`
	NestedBy          []ImpactNesting  `json:"nested_by"`
	Schedules         int              `json:"schedules"`
	Triggers          int              `json:"triggers"`
	PublishedVersions int              `json:"published_versions"`
	Suspension        *ImpactSuspended `json:"suspension"`
	LegalHold         bool             `json:"legal_hold"`
	LifecycleState    string           `json:"lifecycle_state"`
}

// ImpactTeam is one saved team the agent sits in.
type ImpactTeam struct {
	ID   objectids.AgentTeamID `json:"id"`
	Name string                `json:"name"`
	Lead bool                  `json:"lead"`
}

// ImpactNesting is an agent that uses this one as a sub-agent.
type ImpactNesting struct {
	ApplicationID objectids.ApplicationID `json:"application_id"`
	Name          string                  `json:"name"`
}

// ImpactSuspended is the agent's active suspension.
type ImpactSuspended struct {
	ID     objectids.ObjectID `json:"id"`
	Source string             `json:"source"`
}

// Impact answers the impact preview of the agent.
func (s *AgentWorkforce) Impact(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID) (WorkforceImpact, error) {
	agent, err := readWorkforceAgent(ctx, s.pool, projectID, applicationID, false)
	if err != nil {
		return WorkforceImpact{}, err
	}
	impact, err := impactOf(ctx, s.pool, projectID, applicationID)
	if err != nil {
		return WorkforceImpact{}, err
	}
	impact.LegalHold, impact.LifecycleState = agent.LegalHold, agent.State
	if agent.SuspensionID != nil {
		impact.Suspension = &ImpactSuspended{ID: *agent.SuspensionID, Source: agent.SuspensionSource}
	}
	return impact, nil
}

func impactOf(ctx context.Context, q lifecycleQuerier, projectID objectids.ProjectID, applicationID objectids.ApplicationID) (WorkforceImpact, error) {
	schema, err := tenantschema.Quote(projectID.String())
	if err != nil {
		return WorkforceImpact{}, agentworkforce.Refuse(agentworkforce.InvalidCode, "The project id is invalid.")
	}
	app, project := applicationID.String(), projectID.String()
	impact := WorkforceImpact{Teams: []ImpactTeam{}, NestedBy: []ImpactNesting{}}
	if err := q.QueryRow(ctx, fmt.Sprintf(`
WITH me AS (`+agentParticipantsSQL+`)
SELECT
  (SELECT count(DISTINCT mapping.conversation_id) FROM %[1]s.chat_participant_mapping AS mapping WHERE mapping.participant_id IN (SELECT id FROM me)),
  (SELECT count(*) FROM %[1]s.chat_conversations AS c WHERE c.meta -> 'floor' ->> 'lead_participant_id' IN (SELECT id::text FROM me)),
  (SELECT count(*) FROM %[1]s.application_versions WHERE application_id = $3 AND status IN ('published', 'embedded'))`, schema),
		app, project, applicationID).Scan(&impact.Conversations, &impact.ConversationsLed, &impact.PublishedVersions); err != nil {
		return WorkforceImpact{}, fmt.Errorf("agent workforce: read the conversations: %w", err)
	}
	pipelines, err := relationExists(ctx, q, schema+".pipeline_schedules")
	if err != nil {
		return WorkforceImpact{}, err
	}
	if pipelines {
		if err := q.QueryRow(ctx, fmt.Sprintf(`
SELECT (SELECT count(*) FROM %[1]s.pipeline_schedules WHERE application_id = $1 AND active),
       (SELECT count(*) FROM %[1]s.pipeline_triggers WHERE application_id = $1 AND revoked_at IS NULL)`, schema),
			applicationID).Scan(&impact.Schedules, &impact.Triggers); err != nil {
			return WorkforceImpact{}, fmt.Errorf("agent workforce: read the schedules: %w", err)
		}
	}
	rows, err := q.Query(ctx, fmt.Sprintf(`
SELECT DISTINCT parent.id, parent.name
FROM %[1]s.elitea_tools AS tool
JOIN %[1]s.entity_tool_mapping AS mapping ON mapping.tool_id = tool.id AND mapping.entity_type IN ('agent', 'application')
JOIN %[1]s.application_versions AS version ON version.id = mapping.entity_version_id
JOIN %[1]s.applications AS parent ON parent.id = version.application_id
WHERE tool.type = 'application' AND tool.settings ->> 'application_id' = $1 AND parent.id <> $2
ORDER BY parent.name, parent.id`, schema), app, applicationID)
	if err != nil {
		return WorkforceImpact{}, fmt.Errorf("agent workforce: read the nesting agents: %w", err)
	}
	for rows.Next() {
		var nesting ImpactNesting
		if err := rows.Scan(&nesting.ApplicationID, &nesting.Name); err != nil {
			rows.Close()
			return WorkforceImpact{}, err
		}
		impact.NestedBy = append(impact.NestedBy, nesting)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return WorkforceImpact{}, err
	}
	teams, err := relationExists(ctx, q, "elitea_chat.agent_team_members")
	if err != nil || !teams {
		return impact, err
	}
	teamRows, err := q.Query(ctx, `
SELECT team.id, team.name, COALESCE(team.lead_position = member.position, false)
FROM elitea_chat.agent_team_members AS member
JOIN elitea_chat.agent_teams AS team ON team.id = member.team_id
WHERE member.agent_project_id = $1 AND member.application_id = $2
ORDER BY team.name, team.id`, projectID, applicationID)
	if err != nil {
		return WorkforceImpact{}, fmt.Errorf("agent workforce: read the saved teams: %w", err)
	}
	defer teamRows.Close()
	for teamRows.Next() {
		var team ImpactTeam
		if err := teamRows.Scan(&team.ID, &team.Name, &team.Lead); err != nil {
			return WorkforceImpact{}, err
		}
		impact.Teams = append(impact.Teams, team)
	}
	return impact, teamRows.Err()
}
