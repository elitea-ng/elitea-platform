package skillpublish

// attach_public_skill.py and agents_with_skill.py.
//
// Attaching a catalog skill to an agent is a FORK plus a mapping row, not a
// cross-project reference: the agent's project gets its own copy of the skill
// so a later unpublish cannot pull instructions out from under a running agent.
// The copy carries `parent_project_id` / `parent_entity_id` /
// `parent_version_id` in its version meta, and every lookup in this file —
// resolve-or-fork, already-attached, reverse lookup — keys off that lineage
// rather than off names.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/skilllimit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/marketplace"
)

type attachRequest struct {
	PublicSkillID   objectids.SkillID                `json:"public_skill_id"`
	PublicVersionID objectids.SkillVersionID         `json:"public_version_id"`
	AgentVersionIDs []objectids.ApplicationVersionID `json:"agent_version_ids"`
	EntityType      string                           `json:"entity_type"`
	// ForkOnly forks the published version into the project and attaches it to nothing: the
	// "Add to a conversation" action (ADR-0051 amendment 1, A1.4), which then pins the copy.
	ForkOnly bool `json:"fork_only"`
}

type attachResult struct {
	AgentVersionID objectids.ApplicationVersionID `json:"agent_version_id"`
	OK             bool                           `json:"ok"`
	HTTPStatus     int                            `json:"http_status,omitempty"`
	Error          string                         `json:"error,omitempty"`
}

// AttachPublicSkill forks a published skill into a project and maps it onto the
// requested agent versions.
//
// Partial success is carried per agent in the body, not in the HTTP status —
// the reference's contract, and the reason a batch of five with one bad id is
// still a 200.
func (h *Handler) AttachPublicSkill(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	schema, ok := projectSchema(projectID)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid project id"})
		return
	}
	ctx := r.Context()

	var body attachRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}
	if body.PublicSkillID <= 0 || body.PublicVersionID <= 0 || (len(body.AgentVersionIDs) == 0 && !body.ForkOnly) {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "public_skill_id, public_version_id and agent_version_ids are required",
		})
		return
	}
	entityType := body.EntityType
	if entityType == "" {
		entityType = entityTypeAgent
	}
	if entityType != entityTypeAgent {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": fmt.Sprintf("invalid entity_type '%s'", entityType)})
		return
	}

	agentVersionIDs := make([]int, 0, len(body.AgentVersionIDs))
	seen := map[int]bool{}
	for _, id := range body.AgentVersionIDs {
		if id > 0 && !seen[int(id.Int64())] {
			seen[int(id.Int64())] = true
			agentVersionIDs = append(agentVersionIDs, int(id.Int64()))
		}
	}
	if len(agentVersionIDs) == 0 && !body.ForkOnly {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "public_skill_id, public_version_id and agent_version_ids are required",
		})
		return
	}

	publicID := publicProjectID()
	publicQuoted := publicSchema()
	userID := actingUserID(ctx, 1)

	// A yanked, withdrawn or delisted version is not added (ADR-0051
	// decision 2). A version the Marketplace has no record of is added as
	// before: the listings of older publishes are built on the first read.
	listingID, listingDigest, listed := h.marketplaceVersion(ctx, body.PublicVersionID)
	if listed {
		if version, err := marketplace.LoadVersion(ctx, h.pool, listingID, objectids.ApplicationVersionIDFromInt64(int64(body.PublicVersionID)).Int64()); err == nil && !version.Hireable() {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error": "version_not_hireable",
				"msg":   "This version was yanked, withdrawn or delisted. Choose another version.",
			})
			return
		}
	}

	localSkillID, localVersionID, ok := h.resolveOrForkLocalSkill(ctx, schema, publicQuoted, publicID, body, userID)
	if !ok && body.ForkOnly {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "public skill or version not found"})
		return
	}
	if !ok {
		results := make([]attachResult, 0, len(agentVersionIDs))
		for _, id := range agentVersionIDs {
			results = append(results, attachResult{AgentVersionID: objectids.ApplicationVersionIDFromInt64(int64(id)), OK: false, HTTPStatus: http.StatusNotFound, Error: "public skill or version not found"})
		}
		writeJSON(w, http.StatusOK, map[string]any{"results": results})
		return
	}

	if listed {
		// The project holds the version: its snapshot stays while it does.
		project, _ := strconv.ParseInt(projectID, 10, 64)
		if err := marketplace.RecordInstall(ctx, h.pool, marketplace.Install{
			ProjectID: objectids.ProjectIDFromInt64(project).Int64(), EntityKind: marketplace.KindSkill, EntityID: int64(localSkillID),
			ListingID: listingID, VersionID: objectids.ApplicationVersionIDFromInt64(int64(body.PublicVersionID)).Int64(), Digest: listingDigest,
			Mode: marketplace.ModeFork, ToolsOn: true, InstalledBy: int64(userID),
		}); err != nil {
			slog.WarnContext(ctx, "attach public skill: the marketplace record failed", "error", err)
		}
	}

	lineageSkillIDs := h.lineageSkillIDs(ctx, schema, publicID, body.PublicSkillID)

	results := make([]attachResult, 0, len(agentVersionIDs))
	for _, agentVersionID := range agentVersionIDs {
		var owned bool
		_ = h.pool.QueryRow(ctx, fmt.Sprintf(`
			SELECT EXISTS(
				SELECT 1 FROM %[1]s.application_versions av
				JOIN %[1]s.applications a ON a.id = av.application_id
				WHERE av.id = $1 AND COALESCE(av.agent_type, '') <> 'pipeline'
				  AND COALESCE(a.meta->>'system', '') = '')`, schema),
			agentVersionID).Scan(&owned) // a failed check leaves owned=false → reported as not found
		if !owned {
			results = append(results, attachResult{AgentVersionID: objectids.ApplicationVersionIDFromInt64(int64(agentVersionID)), OK: false, HTTPStatus: http.StatusNotFound, Error: "agent not found"})
			continue
		}
		if marketplace.IsInstalledVersion(ctx, h.pool, schema, agentVersionID) {
			results = append(results, attachResult{AgentVersionID: objectids.ApplicationVersionIDFromInt64(int64(agentVersionID)), OK: false, HTTPStatus: http.StatusConflict, Error: marketplace.ReadOnlyMessage})
			continue
		}

		// Already attached is judged across the whole lineage, not just the
		// copy resolved above: two published versions of the same public skill
		// fork to two local skills, and attaching both to one agent would give
		// it the same skill twice under different ids.
		if len(lineageSkillIDs) > 0 {
			var attached bool
			_ = h.pool.QueryRow(ctx, fmt.Sprintf(`
				SELECT EXISTS(
					SELECT 1 FROM %s.entity_skill_mapping
					WHERE entity_version_id = $1 AND entity_type = $2 AND skill_id = ANY($3))`, schema),
				agentVersionID, entityType, lineageSkillIDs).Scan(&attached) // failure leaves false; the unique constraint below still guards
			if attached {
				results = append(results, attachResult{AgentVersionID: objectids.ApplicationVersionIDFromInt64(int64(agentVersionID)), OK: false, HTTPStatus: http.StatusConflict, Error: "already attached"})
				continue
			}
		}

		results = append(results, h.insertAttachment(ctx, schema, entityType, objectids.ApplicationVersionIDFromInt64(int64(agentVersionID)), objectids.SkillIDFromInt64(int64(localSkillID)), objectids.SkillVersionIDFromInt64(int64(localVersionID))))
	}

	writeJSON(w, http.StatusOK, map[string]any{"results": results, "skill_id": localSkillID, "skill_version_id": localVersionID})
}

// insertAttachment maps the local skill copy onto one agent version, inside the
// cap every live attach path shares (#3710). The count and the insert run in
// one transaction that holds the agent version's row lock, so a full agent is
// refused with a per-agent result the dialog shows, and two concurrent attaches
// cannot both take the 50th place.
func (h *Handler) insertAttachment(ctx context.Context, schema, entityType string, agentVersionID objectids.ApplicationVersionID, localSkillID objectids.SkillID, localVersionID objectids.SkillVersionID) attachResult {
	failed := func(step string, err error) attachResult {
		slog.WarnContext(ctx, "attach public skill: "+step+" failed",
			"schema", schema, "agent_version_id", agentVersionID, "error", err)
		return attachResult{AgentVersionID: agentVersionID, OK: false, HTTPStatus: http.StatusBadRequest, Error: "attach failed"}
	}
	alreadyAttached := attachResult{AgentVersionID: agentVersionID, OK: false, HTTPStatus: http.StatusConflict, Error: "already attached"}
	tx, err := h.pool.Begin(ctx)
	if err != nil {
		return failed("begin", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := skilllimit.CheckRoom(ctx, tx, schema, agentVersionID, entityType); err != nil {
		if !errors.Is(err, skilllimit.ErrLimitReached) {
			return failed("the skill limit check", err)
		}
		// A full agent that already carries this copy answers as a repeat
		// attach does, so a retry is not reported as the limit.
		var present bool
		if err := tx.QueryRow(ctx, fmt.Sprintf(`
			SELECT EXISTS(SELECT 1 FROM %s.entity_skill_mapping
			WHERE entity_version_id = $1 AND entity_type = $2 AND skill_id = $3)`, schema),
			agentVersionID, entityType, localSkillID).Scan(&present); err == nil && present {
			return alreadyAttached
		}
		return attachResult{AgentVersionID: agentVersionID, OK: false, HTTPStatus: http.StatusBadRequest, Error: skilllimit.Message()}
	}
	tag, err := tx.Exec(ctx, fmt.Sprintf(`
		INSERT INTO %s.entity_skill_mapping (entity_version_id, entity_type, skill_id, skill_version_id, created_at)
		VALUES ($1, $2, $3, $4, now() AT TIME ZONE 'UTC')
		ON CONFLICT ON CONSTRAINT _entity_skill_unique DO NOTHING`, schema),
		agentVersionID, entityType, localSkillID, localVersionID)
	if err != nil {
		return failed("insert", err)
	}
	if tag.RowsAffected() == 0 {
		return alreadyAttached
	}
	if err := tx.Commit(ctx); err != nil {
		return failed("commit", err)
	}
	return attachResult{AgentVersionID: agentVersionID, OK: true}
}

// resolveOrForkLocalSkill returns the project's own copy of a published
// (skill, version), forking it in on first use.
//
// The fork is committed independently of the per-agent loop that follows, as in
// the reference. A loop that then fails leaves an unmapped local copy, which the
// next attach of the same pair reuses — self-healing, so no cleanup path is
// needed.
func (h *Handler) resolveOrForkLocalSkill(ctx context.Context, schema, publicQuoted, publicID string, body attachRequest, userID int) (int, int, bool) {
	var (
		skillID   objectids.SkillID
		versionID objectids.SkillVersionID
	)
	err := h.pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT skill_id, id FROM %s.skill_versions
		WHERE meta->>'parent_project_id' = $1
		  AND meta->>'parent_entity_id' = $2
		  AND meta->>'parent_version_id' = $3
		  AND status <> 'embedded'
		ORDER BY id LIMIT 1`, schema),
		publicID, strconv.Itoa(int(body.PublicSkillID.Int64())), strconv.Itoa(int(body.PublicVersionID.Int64()))).Scan(&skillID, &versionID)
	if err == nil {
		return int(skillID.Int64()), int(versionID.Int64()), true
	}

	// PUBLISHED only. The public project also holds drafts — an admin's
	// in-place work in progress — and forking copies the instructions verbatim
	// into a project the caller can read. Without this filter, guessing a
	// (skill, version) pair is enough to pull unpublished content out of the
	// public project, which is exactly what every other read in this package
	// filters against.
	source, found := h.readSkillVersion(ctx, publicQuoted, strconv.Itoa(int(body.PublicSkillID.Int64())), strconv.Itoa(int(body.PublicVersionID.Int64())))
	if !found || source.Status != "published" {
		return 0, 0, false
	}

	tx, err := h.pool.Begin(ctx)
	if err != nil {
		return 0, 0, false
	}
	defer func() { _ = tx.Rollback(ctx) }()

	projectID, ok := tenantschema.ProjectID(schema)
	if !ok {
		return 0, 0, false
	}
	var forkedSkillID objectids.SkillID
	if err := tx.QueryRow(ctx, fmt.Sprintf(`
		INSERT INTO %s.skills (name, description, owner_id, author_id, meta, created_at)
		VALUES ($1, $2, $3, $4, '{}'::jsonb, now() AT TIME ZONE 'UTC')
		RETURNING id`, schema),
		source.SkillName, source.SkillDescription, projectID, userID).Scan(&forkedSkillID); err != nil {
		return 0, 0, false
	}

	publicNumeric, _ := strconv.Atoi(publicID)
	forkedVersionID, err := insertVersion(ctx, tx, schema, forkedSkillID, defaultVersionName, source.Instructions,
		userID, "draft", map[string]any{
			"parent_project_id": publicNumeric,
			"parent_entity_id":  body.PublicSkillID,
			"parent_version_id": body.PublicVersionID,
			"parent_author_id":  source.AuthorID,
		}, source.Tags)
	if err != nil {
		return 0, 0, false
	}
	if err := setDefaultVersionIfUnset(ctx, tx, schema, forkedSkillID, objectids.SkillVersionIDFromInt64(int64(forkedVersionID))); err != nil {
		return 0, 0, false
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, 0, false
	}
	return int(forkedSkillID.Int64()), forkedVersionID, true
}

// lineageSkillIDs lists every local skill forked from one public skill, any
// version.
func (h *Handler) lineageSkillIDs(ctx context.Context, schema, publicID string, publicSkillID objectids.SkillID) []int {
	rows, err := h.pool.Query(ctx, fmt.Sprintf(`
		SELECT DISTINCT skill_id FROM %s.skill_versions
		WHERE meta->>'parent_project_id' = $1 AND meta->>'parent_entity_id' = $2`, schema),
		publicID, strconv.Itoa(int(publicSkillID.Int64())))
	if err != nil {
		return nil
	}
	defer rows.Close()
	var ids []int
	for rows.Next() {
		var id int
		if rows.Scan(&id) != nil {
			continue
		}
		ids = append(ids, id)
	}
	return ids
}

// AgentsWithSkill is the reverse lookup: which agent versions in this project
// use any local copy of a given public skill.
//
// Legacy: agents_with_skill.py.
func (h *Handler) AgentsWithSkill(w http.ResponseWriter, r *http.Request) {
	schema, ok := projectSchema(chi.URLParam(r, "projectID"))
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid project id"})
		return
	}
	skillID := chi.URLParam(r, "skillID")
	if !isPositiveInt(skillID) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid skill id"})
		return
	}
	ctx := r.Context()
	publicSkillID, _ := strconv.Atoi(skillID)

	// Scoping by parent_project_id is required, not decorative: per-schema
	// sequences overlap, so a bare parent_entity_id match would also count
	// skills forked from a DIFFERENT project's skill that happens to share the
	// id.
	lineage := h.lineageSkillIDs(ctx, schema, publicProjectID(), objectids.SkillIDFromInt64(int64(publicSkillID)))
	if len(lineage) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"total": 0, "rows": []any{}})
		return
	}

	rows, err := h.pool.Query(ctx, fmt.Sprintf(`
		SELECT DISTINCT a.id, a.name, av.id, COALESCE(a.meta::text, '{}')
		FROM %[1]s.entity_skill_mapping m
		JOIN %[1]s.application_versions av ON av.id = m.entity_version_id
		JOIN %[1]s.applications a ON a.id = av.application_id
		WHERE m.skill_id = ANY($1) AND m.entity_type = $2
		ORDER BY a.id, av.id`, schema), lineage, entityTypeAgent)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"total": 0, "rows": []any{}})
		return
	}
	defer rows.Close()

	items := make([]map[string]any, 0)
	for rows.Next() {
		var (
			applicationID   objectids.ApplicationID
			entityVersionID objectids.ApplicationVersionID
		)
		var name, metaText string
		if rows.Scan(&applicationID, &name, &entityVersionID, &metaText) != nil {
			continue
		}
		var meta map[string]any
		_ = json.Unmarshal([]byte(metaText), &meta) // DB jsonb column
		items = append(items, map[string]any{
			"application_id":    applicationID,
			"name":              name,
			"entity_version_id": entityVersionID,
			"icon_meta":         meta["icon_meta"],
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"total": len(items), "rows": items})
}

// marketplaceVersion finds the listing version of a catalogue skill version.
func (h *Handler) marketplaceVersion(ctx context.Context, publicVersionID objectids.SkillVersionID) (int64, [32]byte, bool) {
	match, found, err := marketplace.LookupByCatalogueVersion(ctx, h.pool, marketplace.KindSkill, publicVersionID.Int64())
	if err != nil || !found {
		return 0, [32]byte{}, false
	}
	return match.ListingID, match.Digest, true
}
