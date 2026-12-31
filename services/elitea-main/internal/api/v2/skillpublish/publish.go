package skillpublish

// Publish / unpublish — legacy publish_skill.py, unpublish_skill.py and the
// user_/admin_ halves of utils/skill_publish_utils.py.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/marketplace"
)

type publishRequest struct {
	VersionName     string `json:"version_name"`
	ValidationToken string `json:"validation_token"`
	Category        string `json:"category"`
	ReleaseNotes    string `json:"release_notes"`
}

// Publish publishes one skill version to the public catalog.
//
// Two paths, as in the reference:
//
//   - from an ordinary project, the version is snapshotted into a new source
//     version and copied into the public project's schema as a twin skill's
//     version;
//   - from the public project itself ("admin publish"), the version is
//     published in place, because source and catalog are the same schema.
func (h *Handler) Publish(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	skillID := chi.URLParam(r, "skillID")
	versionID := chi.URLParam(r, "versionID")
	// A malformed id is an unknown id: it is looked up and not found, after the
	// same guard and body checks a GUID nobody has goes through.
	schema, projectOK := projectSchema(projectID)
	idsOK := projectOK && isGUID(skillID) && isGUID(versionID)
	ctx := r.Context()
	publicID := publicProjectID()
	isAdminPublish := projectID == publicID

	// The guardrail is checked FIRST, before the body is read and before any
	// row is looked up, for the reason the application publish path documents:
	// a refusal that arrives after validation tells a caller which version ids
	// exist, after the platform has already decided they may not publish.
	if !isAdminPublish && h.publishBlocked(ctx, projectID) {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": "publishing_blocked",
			"msg":   "Skill publishing is blocked for this project by platform policy.",
		})
		return
	}

	var body publishRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid request body"})
		return
	}
	body.VersionName = strings.TrimSpace(body.VersionName)
	if body.VersionName == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": []map[string]any{
				{"loc": []string{"body", "version_name"}, "msg": "field required", "type": "value_error.missing"},
			},
		})
		return
	}
	if !versionNamePattern.MatchString(body.VersionName) {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": []map[string]any{
				{"loc": []string{"body", "version_name"}, "msg": "string does not match regex \"^[a-zA-Z0-9._-]{1,50}$\"", "type": "value_error.str.regex"},
			},
		})
		return
	}

	var row skillVersionRow
	found := false
	if idsOK {
		row, found = h.readSkillVersion(ctx, schema, skillID, versionID)
	}
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": fmt.Sprintf("Skill version %s not found", versionID)})
		return
	}
	if !isAdminPublish && row.Status == "published" {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "already_published",
			"msg":   "This skill version is already published.",
		})
		return
	}
	activeCategories := h.activeCategories(ctx)
	if body.Category != "" && resolveCategory(activeCategories, body.Category) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "invalid_category",
			"msg":   fmt.Sprintf("Category '%s' is not a valid skill category.", body.Category),
		})
		return
	}

	// The content of the version is read once. The gate judges it, the token pins
	// it, and the copies write it, so what is checked is what is written.
	review, err := h.readContentReview(ctx, projectID, row, !isAdminPublish)
	if err != nil {
		contentFailure(ctx, w, "publish: read", err)
		return
	}

	// The validation gate. A caller who has just validated presents the token
	// and skips it; anyone else validates inline and is refused on FAIL.
	if !isAdminPublish {
		if body.ValidationToken != "" {
			if !h.verifyValidationToken(body.ValidationToken, row.VersionID.String(),
				contentHash(row.SkillName, row.SkillDescription, row.Instructions, review.pin)) {
				writeJSON(w, http.StatusBadRequest, map[string]any{
					"error": "validation_token_invalid",
					"msg":   "Validation token is invalid or the skill changed after it was issued. Validate again with /publish_skill_validate.",
				})
				return
			}
			// A token minted before a secret was a critical finding still
			// verifies (it signs the version and the content hash only), so
			// the secret check runs again here (issue 4240).
			if findings := append(secretFindings(row), review.findings...); len(findings) > 0 {
				writeJSON(w, http.StatusBadRequest, map[string]any{
					"error":             "validation_token_invalid",
					"msg":               "Skill failed pre-publish validation. Use /publish_skill_validate first.",
					"validation_result": map[string]any{"status": "FAIL", "critical_issues": findings},
				})
				return
			}
		} else {
			result := h.validate(ctx, schema, row, review, body.VersionName, body.Category, activeCategories)
			if result.Status == "FAIL" {
				writeJSON(w, http.StatusBadRequest, map[string]any{
					"error":             "validation_token_invalid",
					"msg":               "Skill failed pre-publish validation. Use /publish_skill_validate first.",
					"validation_result": result,
				})
				return
			}
		}
	}

	userID := actingUserID(ctx, row.AuthorID)
	if isAdminPublish {
		h.adminPublish(ctx, w, schema, row, review.content, body, activeCategories, userID)
		return
	}
	h.userPublish(ctx, w, projectID, schema, publicID, row, review.content, body, activeCategories, userID)
}

// publishedVersionCount counts what the catalog already carries for a skill —
// the number the max-versions cap is applied to.
func (h *Handler) publishedVersionCount(ctx context.Context, schema string, skillID objectids.SkillID) int {
	var count int
	_ = h.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT COUNT(*) FROM %s.skill_versions WHERE skill_id = $1 AND status = 'published'`, schema),
		skillID).Scan(&count) // a failed count leaves 0; the INSERT's own constraints still apply
	return count
}

// guardAdditionalPublish is the pair of pre-write refusals a skill that already
// has a public presence must pass: no duplicate version name, no exceeding the
// published-version cap.
func (h *Handler) guardAdditionalPublish(ctx context.Context, w http.ResponseWriter, schema string, skillID objectids.SkillID, versionName string) bool {
	if h.versionNameTaken(ctx, schema, skillID, versionName) {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "version_name_exists",
			"msg":   fmt.Sprintf("Version name '%s' already exists on this skill", versionName),
		})
		return false
	}
	if count := h.publishedVersionCount(ctx, schema, skillID); count >= maxPublishedVersionsPerSkill {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "limit_reached",
			"msg":   fmt.Sprintf("Maximum %d published versions reached (current: %d)", maxPublishedVersionsPerSkill, count),
		})
		return false
	}
	return true
}

// publishedMeta is the lineage every published version carries. Unpublish reads
// it back to find the source version to revert, so these keys are load-bearing
// and not decoration.
func publishedMeta(sourceProjectID objectids.ProjectID, row skillVersionRow, publishedBy objectids.UserID) map[string]any {
	return map[string]any{
		"source_project_id": sourceProjectID,
		"source_skill_id":   row.SkillID,
		"source_version_id": row.VersionID,
		"source_author_id":  row.AuthorID,
		"published_by":      publishedBy,
	}
}

// insertVersion writes one skill_versions row and its tags.
func insertVersion(ctx context.Context, tx queryExecer, schema string, skillID objectids.SkillID, name, instructions string, authorID objectids.UserID, status string, meta map[string]any, tags []string) (objectids.SkillVersionID, error) {
	encodedMeta, err := json.Marshal(meta)
	if err != nil {
		return objectids.SkillVersionID{}, err
	}
	var versionID objectids.SkillVersionID
	if err := tx.QueryRow(ctx, fmt.Sprintf(`
		INSERT INTO %s.skill_versions (skill_id, name, instructions, author_id, status, meta, created_at)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb, now() AT TIME ZONE 'UTC')
		RETURNING id`, schema),
		skillID, name, instructions, authorID, status, string(encodedMeta)).Scan(&versionID); err != nil {
		return objectids.SkillVersionID{}, err
	}
	if err := applyTags(ctx, tx, schema, versionID, tags); err != nil {
		return objectids.SkillVersionID{}, err
	}
	return versionID, nil
}

func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "SQLSTATE 23505")
}

// setDefaultVersionIfUnset points skills.meta.default_version_id at a version
// when the skill has none. Skills have no implicit fallback the way agents do,
// so a catalog skill without this key resolves no version at all for
// fork/export.
func setDefaultVersionIfUnset(ctx context.Context, tx queryExecer, schema string, skillID objectids.SkillID, versionID objectids.SkillVersionID) error {
	_, err := tx.Exec(ctx, fmt.Sprintf(`
		UPDATE %s.skills
		SET meta = COALESCE(meta, '{}'::jsonb) || jsonb_build_object('default_version_id', $2::uuid)
		WHERE id = $1
		  AND COALESCE(meta->>'default_version_id', '') = ''`, schema), skillID, versionID)
	return err
}

// adminPublish publishes in place, inside the public project.
func (h *Handler) adminPublish(ctx context.Context, w http.ResponseWriter, schema string, row skillVersionRow, content repos.SkillVersionContent, body publishRequest, activeCategories []string, userID objectids.UserID) {
	if !h.guardAdditionalPublish(ctx, w, schema, row.SkillID, body.VersionName) {
		return
	}

	// The files and the settings of the version travel with it: the version
	// is published in the project that holds it, so no blob moves.
	err := h.stageRead(ctx, publicProjectID(), content)
	if err != nil {
		contentFailure(ctx, w, "admin publish: stage", err)
		return
	}

	tx, err := h.pool.Begin(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal_error", "msg": err.Error()})
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	publicProject, _ := publicProjectTyped()
	publishedID, err := insertVersion(ctx, tx, schema, row.SkillID, body.VersionName, row.Instructions,
		userID, "published", copyMeta(row.Meta, publishedMeta(publicProject, row, userID)),
		applyCategoryToTags(activeCategories, row.Tags, body.Category))
	if err == nil {
		if err = repos.WriteSkillVersionContentInTx(ctx, tx, publicProjectID(), publishedID, content); err != nil {
			contentFailure(ctx, w, "admin publish: write", err)
			return
		}
	}
	if err != nil {
		if isUniqueViolation(err) {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": "version_name_exists",
				"msg":   fmt.Sprintf("Version name '%s' already exists on this skill", body.VersionName),
			})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal_error", "msg": err.Error()})
		return
	}
	if err := setDefaultVersionIfUnset(ctx, tx, schema, row.SkillID, publishedID); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal_error", "msg": err.Error()})
		return
	}
	if err := recordSkillListing(ctx, tx, listingWrite{
		schema: schema, sourceProject: publicProject, sourceSkill: row.SkillID,
		twinSkill: row.SkillID, publicVersion: publishedID, versionName: body.VersionName,
		releaseNotes: body.ReleaseNotes, publisher: userID, activeCategories: activeCategories, category: body.Category,
	}); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal_error", "msg": "failed to record the marketplace listing"})
		return
	}
	if err := tx.Commit(ctx); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal_error", "msg": err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"msg":               "Successfully published",
		"public_skill_id":   row.SkillID,
		"public_version_id": publishedID,
		"version_name":      body.VersionName,
		"source_version_id": row.VersionID,
	})
}

// userPublish snapshots the source version and copies it into the public
// project's schema.
func (h *Handler) userPublish(ctx context.Context, w http.ResponseWriter, projectID, schema, publicID string, row skillVersionRow, content repos.SkillVersionContent, body publishRequest, activeCategories []string, userID objectids.UserID) {
	publicQuoted := publicSchema()
	sourceProject, _ := objectids.Param[objectids.ProjectID](projectID)
	publicProject, _ := publicProjectTyped()

	twinID, twinExists := h.findPublicTwin(ctx, publicQuoted, sourceProject, row.SkillID)
	if twinExists && !h.guardAdditionalPublish(ctx, w, publicQuoted, twinID, body.VersionName) {
		return
	}

	// The files and the settings of the version go to both copies. The blobs go
	// to the key space of the catalog before the transaction, so no network call
	// runs under a lock.
	err := h.stageRead(ctx, projectID, content, publicID)
	if err != nil {
		contentFailure(ctx, w, "publish: stage", err)
		return
	}

	tx, err := h.pool.Begin(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal_error", "msg": err.Error()})
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// (1) The source snapshot. The version the user is editing is left alone;
	// the published content is a NEW source version carrying the requested
	// name, so a later edit of the draft cannot change what the catalog serves.
	//
	// It keeps the SOURCE tags verbatim. The category is catalog taxonomy —
	// stamping it here too would put "Other" in the author's own project tag
	// list, which is not something they chose. The reference draws the same
	// line: it clones the version first and applies the category to the
	// published snapshot afterwards.
	snapshotTags := applyCategoryToTags(activeCategories, row.Tags, body.Category)
	sourceVersionID, err := insertVersion(ctx, tx, schema, row.SkillID, body.VersionName, row.Instructions,
		userID, "published", copyMeta(row.Meta, map[string]any{metaKeyPublishedBy: userID}), row.Tags)
	if err != nil {
		if isUniqueViolation(err) {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": "version_name_conflict",
				"msg":   fmt.Sprintf("Version name '%s' already exists on this skill", body.VersionName),
			})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal_error", "msg": err.Error()})
		return
	}
	if err := repos.WriteSkillVersionContentInTx(ctx, tx, projectID, sourceVersionID, content); err != nil {
		contentFailure(ctx, w, "publish: write the snapshot", err)
		return
	}

	// (2) The catalog twin, created on first publish and reused after.
	if !twinExists {
		err = tx.QueryRow(ctx, fmt.Sprintf(`
			INSERT INTO %s.skills (name, description, owner_id, author_id, meta, shared_owner_id, shared_id, created_at)
			VALUES ($1, $2, $3, $4, '{}'::jsonb, $5, $6, now() AT TIME ZONE 'UTC')
			ON CONFLICT (shared_owner_id, shared_id) WHERE shared_owner_id IS NOT NULL DO NOTHING
			RETURNING id`, publicQuoted),
			row.SkillName, row.SkillDescription, publicProject, userID,
			sourceProject, row.SkillID).Scan(&twinID)
		if errors.Is(err, pgx.ErrNoRows) {
			// Lost a concurrent first publish: the twin now exists, so append
			// to it instead of failing the request.
			var found bool
			twinID, found = h.findTwinTx(ctx, tx, publicQuoted, sourceProject, row.SkillID)
			if !found {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal_error", "msg": "public skill twin could not be resolved"})
				return
			}
			err = nil
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal_error", "msg": err.Error()})
			return
		}
	}

	// (3) The catalog version.
	publishedRow := row
	publishedRow.VersionID = sourceVersionID
	publicVersionID, err := insertVersion(ctx, tx, publicQuoted, twinID, body.VersionName, row.Instructions,
		userID, "published", copyMeta(row.Meta, publishedMeta(sourceProject, publishedRow, userID)), snapshotTags)
	if err != nil {
		if isUniqueViolation(err) {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": "version_name_exists",
				"msg":   fmt.Sprintf("Version name '%s' already exists on this skill", body.VersionName),
			})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal_error", "msg": err.Error()})
		return
	}
	if err := repos.WriteSkillVersionContentInTx(ctx, tx, publicID, publicVersionID, content); err != nil {
		contentFailure(ctx, w, "publish: write the catalog version", err)
		return
	}
	if err := setDefaultVersionIfUnset(ctx, tx, publicQuoted, twinID, publicVersionID); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal_error", "msg": err.Error()})
		return
	}
	if err := recordSkillListing(ctx, tx, listingWrite{
		schema: publicQuoted, sourceProject: sourceProject, sourceSkill: row.SkillID,
		twinSkill: twinID, publicVersion: publicVersionID, versionName: body.VersionName,
		releaseNotes: body.ReleaseNotes, publisher: userID, activeCategories: activeCategories, category: body.Category,
	}); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal_error", "msg": "failed to record the marketplace listing"})
		return
	}

	if err := tx.Commit(ctx); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal_error", "msg": err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"msg":               "Successfully published",
		"public_skill_id":   twinID,
		"public_version_id": publicVersionID,
		"version_name":      body.VersionName,
		"source_version_id": sourceVersionID,
	})
}

func (h *Handler) findPublicTwin(ctx context.Context, publicQuoted string, sourceProject objectids.ProjectID, sourceSkillID objectids.SkillID) (objectids.SkillID, bool) {
	return h.findTwinTx(ctx, h.pool, publicQuoted, sourceProject, sourceSkillID)
}

func (h *Handler) findTwinTx(ctx context.Context, q queryExecer, publicQuoted string, sourceProject objectids.ProjectID, sourceSkillID objectids.SkillID) (objectids.SkillID, bool) {
	var id objectids.SkillID
	err := q.QueryRow(ctx, fmt.Sprintf(
		`SELECT id FROM %s.skills WHERE shared_owner_id = $1 AND shared_id = $2`, publicQuoted),
		sourceProject, sourceSkillID).Scan(&id)
	if err != nil {
		return objectids.SkillID{}, false
	}
	return id, true
}

/* ── unpublish ────────────────────────────────────────────────────────────── */

// Unpublish removes a published skill version from the catalog.
//
// Legacy: unpublish_skill.py. The public copy is DELETED (the catalog carries no
// tombstones) and the source version reverts to draft, so republishing later is
// an ordinary publish rather than a special case.
func (h *Handler) Unpublish(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectID")
	skillID := chi.URLParam(r, "skillID")
	versionID := chi.URLParam(r, "versionID")
	// A malformed id is an unknown id: the answer is the one the branch gives
	// for a skill version that is not published.
	schema, projectOK := projectSchema(projectID)
	idsOK := projectOK && isGUID(skillID) && isGUID(versionID)
	ctx := r.Context()

	var body struct {
		Reason string `json:"reason"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body) // optional body

	if projectID == publicProjectID() {
		if !idsOK {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "not_published", "msg": "Skill version is not currently published"})
			return
		}
		h.adminUnpublish(ctx, w, schema, skillID, versionID)
		return
	}
	if !idsOK {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not_published", "msg": "Skill version is not published"})
		return
	}
	h.userUnpublish(ctx, w, projectID, schema, skillID, versionID)
}

// deletePublicVersionResult is what a catalog deletion tells its caller.
type deletePublicVersionResult struct {
	NotPublished bool
	ShellDeleted bool
	Meta         map[string]any
}

// deletePublicVersion removes one published catalog version and repairs the
// skill around it: a twin with nothing published left is removed entirely, and a
// default_version_id pointing at the deleted row is repointed.
func deletePublicVersion(ctx context.Context, tx pgx.Tx, schema string, publicVersionID objectids.SkillVersionID) (deletePublicVersionResult, error) {
	var skillID objectids.SkillID
	var status, metaText string
	err := tx.QueryRow(ctx, fmt.Sprintf(
		`SELECT skill_id, status, COALESCE(meta::text, '{}') FROM %s.skill_versions WHERE id = $1`, schema),
		publicVersionID).Scan(&skillID, &status, &metaText)
	// A missing row and a failed query are different answers. Reporting a
	// database fault as "not published" tells the caller their published skill
	// is not published — a wrong, actionable-looking answer they would act on
	// instead of retrying.
	if errors.Is(err, pgx.ErrNoRows) {
		return deletePublicVersionResult{NotPublished: true}, nil
	}
	if err != nil {
		return deletePublicVersionResult{}, err
	}
	if status != "published" {
		return deletePublicVersionResult{NotPublished: true}, nil
	}
	var meta map[string]any
	_ = json.Unmarshal([]byte(metaText), &meta) // DB jsonb column; malformed means nil meta

	// The row delete cascades to the file rows and not to the blob counts: lower
	// them first, or the blobs of the catalog copy stay for ever.
	if err := repos.ReleaseSkillVersionFilesInTx(ctx, tx, publicProjectID(), publicVersionID); err != nil {
		return deletePublicVersionResult{}, err
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(
		`DELETE FROM %s.skill_versions WHERE id = $1`, schema), publicVersionID); err != nil {
		return deletePublicVersionResult{}, err
	}

	var remainingPublished int
	if err := tx.QueryRow(ctx, fmt.Sprintf(
		`SELECT COUNT(*) FROM %s.skill_versions WHERE skill_id = $1 AND status = 'published'`, schema),
		skillID).Scan(&remainingPublished); err != nil {
		return deletePublicVersionResult{}, err
	}

	var sharedOwner *objectids.ProjectID
	var skillMetaText string
	if err := tx.QueryRow(ctx, fmt.Sprintf(
		`SELECT shared_owner_id, COALESCE(meta::text, '{}') FROM %s.skills WHERE id = $1`, schema),
		skillID).Scan(&sharedOwner, &skillMetaText); err != nil {
		return deletePublicVersionResult{}, err
	}
	var skillMeta map[string]any
	_ = json.Unmarshal([]byte(skillMetaText), &skillMeta) // DB jsonb column

	result := deletePublicVersionResult{Meta: meta}
	if remainingPublished == 0 && sharedOwner != nil {
		// A twin exists only to carry published versions; with none left it is
		// an empty catalog entry. An in-place original (no shared link) is NOT
		// deleted — that would take the author's own drafts with it.
		if _, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s.skills WHERE id = $1`, schema), skillID); err != nil {
			return deletePublicVersionResult{}, err
		}
		result.ShellDeleted = true
		return result, nil
	}

	if defaultID, ok := metaID[objectids.SkillVersionID](skillMeta, "default_version_id"); ok && defaultID == publicVersionID {
		// Repoint at the newest surviving version, of any status; skills have
		// no implicit 'base' fallback, so leaving the key dangling would make
		// the skill resolve no version at all.
		var replacement *objectids.SkillVersionID
		_ = tx.QueryRow(ctx, fmt.Sprintf(
			`SELECT id FROM %s.skill_versions WHERE skill_id = $1 AND status <> 'embedded' ORDER BY created_at DESC, id DESC LIMIT 1`, schema),
			skillID).Scan(&replacement) // no surviving version leaves nil, handled below
		if replacement != nil {
			if _, err := tx.Exec(ctx, fmt.Sprintf(`
				UPDATE %s.skills SET meta = COALESCE(meta, '{}'::jsonb) || jsonb_build_object('default_version_id', $2::uuid)
				WHERE id = $1`, schema), skillID, *replacement); err != nil {
				return deletePublicVersionResult{}, err
			}
		} else if _, err := tx.Exec(ctx, fmt.Sprintf(
			`UPDATE %s.skills SET meta = COALESCE(meta, '{}'::jsonb) - 'default_version_id' WHERE id = $1`, schema),
			skillID); err != nil {
			return deletePublicVersionResult{}, err
		}
	}
	return result, nil
}

func (h *Handler) userUnpublish(ctx context.Context, w http.ResponseWriter, projectID, schema, skillID, versionID string) {
	publicQuoted := publicSchema()
	sourceProject, _ := objectids.Param[objectids.ProjectID](projectID)
	sourceSkillID, _ := objectids.Param[objectids.SkillID](skillID)
	sourceVersionID, _ := objectids.Param[objectids.SkillVersionID](versionID)

	twinID, ok := h.findPublicTwin(ctx, publicQuoted, sourceProject, sourceSkillID)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not_published", "msg": "Skill version is not published"})
		return
	}

	// The catalog row is found by lineage, not by name: the same version name
	// can exist on several skills, and only the source_version_id stamped at
	// publish identifies the copy that belongs to THIS source version.
	var publicVersionID objectids.SkillVersionID
	if err := h.pool.QueryRow(ctx, fmt.Sprintf(`
		SELECT id FROM %s.skill_versions
		WHERE skill_id = $1 AND status = 'published' AND meta->>'source_version_id' = $2`, publicQuoted),
		twinID, sourceVersionID.String()).Scan(&publicVersionID); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not_published", "msg": "Skill version is not published"})
		return
	}

	tx, err := h.pool.Begin(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal_error", "msg": err.Error()})
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	result, err := deletePublicVersion(ctx, tx, publicQuoted, publicVersionID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal_error", "msg": err.Error()})
		return
	}
	if result.NotPublished {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not_published", "msg": "Skill version is not published"})
		return
	}

	if _, err := tx.Exec(ctx, fmt.Sprintf(
		`UPDATE %s.skill_versions SET status = 'draft' WHERE id = $1 AND skill_id = $2`, schema),
		sourceVersionID, sourceSkillID); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal_error", "msg": err.Error()})
		return
	}
	// The snapshot stays while a project holds it; the version is withdrawn.
	if err := marketplace.Withdraw(ctx, tx, marketplace.KindSkill, sourceProject, []objectids.ObjectID{objectids.ObjectID(publicVersionID)}); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal_error", "msg": "failed to withdraw the marketplace listing"})
		return
	}

	if err := tx.Commit(ctx); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal_error", "msg": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"msg": "Successfully unpublished", "status": "deleted"})
}

func (h *Handler) adminUnpublish(ctx context.Context, w http.ResponseWriter, schema, skillID, versionID string) {
	publicVersionID, _ := objectids.Param[objectids.SkillVersionID](versionID)

	// The version must belong to the skill in the path; otherwise an
	// unpublish addressed to skill A could delete skill B's version.
	var ownerSkillID objectids.SkillID
	if err := h.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT skill_id FROM %s.skill_versions WHERE id = $1`, schema), publicVersionID).Scan(&ownerSkillID); err != nil ||
		ownerSkillID.String() != skillID {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "not_published", "msg": "Skill version is not currently published"})
		return
	}

	tx, err := h.pool.Begin(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal_error", "msg": err.Error()})
		return
	}
	defer func() { _ = tx.Rollback(ctx) }()

	result, err := deletePublicVersion(ctx, tx, schema, publicVersionID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal_error", "msg": err.Error()})
		return
	}
	if result.NotPublished {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "not_published", "msg": "Skill version is not currently published"})
		return
	}

	// A version published FROM another project reverts that project's source
	// row to draft, so the author's studio stops showing it as published.
	// An in-place admin publish has source == public and needs no such hop.
	sourceProjectID, hasSourceProject := metaID[objectids.ProjectID](result.Meta, "source_project_id")
	sourceVersionID, hasSourceVersion := metaID[objectids.SkillVersionID](result.Meta, "source_version_id")
	withdrawProject := sourceProjectID
	if !hasSourceProject {
		withdrawProject, _ = publicProjectTyped()
	}
	if err := marketplace.Withdraw(ctx, tx, marketplace.KindSkill, withdrawProject, []objectids.ObjectID{objectids.ObjectID(publicVersionID)}); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal_error", "msg": "failed to withdraw the marketplace listing"})
		return
	}
	// adminUnpublish only runs when the caller IS the public project, so the
	// public project id comes from publicProjectID. It is NOT recovered from
	// schema: schema is a quoted identifier, and trimming "p_" off it would
	// leave the quotes behind.
	publicProject, _ := publicProjectTyped()
	sourceProjectSchema, sourceSchemaOK := tenantschema.Quote(sourceProjectID.String())
	if hasSourceProject && hasSourceVersion && sourceProjectID != publicProject && sourceSchemaOK == nil {
		if _, err := tx.Exec(ctx, fmt.Sprintf(
			`UPDATE %s.skill_versions SET status = 'draft' WHERE id = $1`, sourceProjectSchema),
			sourceVersionID); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal_error", "msg": err.Error()})
			return
		}
	}

	if err := tx.Commit(ctx); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal_error", "msg": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"msg": "Successfully unpublished", "status": "deleted"})
}

// metaID reads a lineage key that holds the canonical text of a GUID. A key
// that is missing, or holds anything else (a number stamped before the switch,
// the nil GUID), is not there.
func metaID[T ~[16]byte](meta map[string]any, key string) (T, bool) {
	text, _ := meta[key].(string)
	return objectids.Param[T](text)
}
