package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/foldervisibility"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/skilltrust"
)

// ProjectSkillsRepo reads the project skills a chat turn picked by id, for
// the composer's `~` menu "Project skills" section.
//
// What it reads is the `base` version only — every skills read in Go joins
// skill_versions on name = 'base' — in the tenant schema of the conversation's
// project, so an id that belongs to another project is simply not found. A
// skill that folder access hides from the caller is excluded by the same
// predicate the skills routes use, so the caller sees exactly what the skills
// screen would have shown them.
type ProjectSkillsRepo struct {
	pool *pgxpool.Pool
}

func NewProjectSkillsRepo(pool *pgxpool.Pool) *ProjectSkillsRepo {
	return &ProjectSkillsRepo{pool: pool}
}

var (
	_ agentexecutionapp.CurrentProjectSkillResolver      = (*ProjectSkillsRepo)(nil)
	_ agentexecutionapp.CurrentSkillPackageResolver      = (*ProjectSkillsRepo)(nil)
	_ agentexecutionapp.CurrentVisibleProjectSkillLister = (*ProjectSkillsRepo)(nil)
)

// ResolveCurrentProjectSkills answers the skills in the order of skillIDs.
// Any id that is missing, hidden from the caller or without instructions is
// ErrProjectSkillUnknown: the same answer for all three, so the response does
// not tell a caller which ids exist. The caller is the user in ctx.
func (r *ProjectSkillsRepo) ResolveCurrentProjectSkills(
	ctx context.Context,
	projectID int64,
	skillIDs []int64,
) ([]agentexecutionapp.CurrentProjectSkill, error) {
	if r == nil || r.pool == nil {
		return nil, errors.New("project skills: no pool")
	}
	if projectID <= 0 || len(skillIDs) == 0 {
		return nil, agentexecutionapp.ErrProjectSkillUnknown
	}
	schema, err := tenantSchema(fmt.Sprintf("%d", projectID))
	if err != nil {
		return nil, err
	}
	access, err := foldervisibility.Resolve(ctx, r.pool, schema)
	if err != nil {
		return nil, fmt.Errorf("project skills: folder visibility: %w", err)
	}
	predicate := ""
	args := []any{skillIDs}
	if access.FolderRestrictions {
		predicate = " AND " + foldervisibility.ExclusionSQL(schema, "sk.id", "$2", "$3")
		args = append(args, []string{"skill"}, access.ActorID)
	}
	rows, err := r.pool.Query(ctx, fmt.Sprintf(`
SELECT sk.id, sv.id, sk.name, COALESCE(sk.description, ''), COALESCE(sv.instructions, ''),
       COALESCE(sv.meta -> 'icon_meta', 'null'::jsonb),
       COALESCE(sv.meta ->> 'parent_project_id', ''),
       COALESCE(sv.manifest_sha256, ''),
       COALESCE(sv.frontmatter_json, '{}'::jsonb),
       COALESCE((SELECT array_agg(st.revision) FROM %[1]s.skill_trust st
                 WHERE st.skill_id = sk.id AND st.revoked_at IS NULL), '{}'::text[]),
       COALESCE(sv.author_id, 0)::bigint
FROM %[1]s.skills sk
JOIN %[1]s.skill_versions sv ON sv.skill_id = sk.id AND sv.name = 'base'
WHERE sk.id = ANY($1::int[])%[2]s`, schema, predicate), args...)
	if err != nil {
		return nil, fmt.Errorf("project skills: read: %w", err)
	}
	defer rows.Close()
	found := make(map[int64]agentexecutionapp.CurrentProjectSkill, len(skillIDs))
	versionIDs := make([]int64, 0, len(skillIDs))
	publishers := trustedSkillPublishers(ctx, r.pool)
	for rows.Next() {
		var skill agentexecutionapp.CurrentProjectSkill
		var skillID, versionID int32
		var icon, frontmatterRaw []byte
		var parentProject, manifestSHA string
		var trusted []string
		if err := rows.Scan(&skillID, &versionID, &skill.Name, &skill.Description, &skill.Instructions, &icon,
			&parentProject, &manifestSHA, &frontmatterRaw, &trusted, &skill.AuthorID); err != nil {
			return nil, fmt.Errorf("project skills: scan: %w", err)
		}
		skill.SkillID, skill.BaseVersionID = int64(skillID), int64(versionID)
		skill.IconMeta = json.RawMessage(icon)
		skill.ManifestSHA256 = manifestSHA
		skill.DisableModelInvocation, skill.ArgumentHint = parseSkillFrontmatterFields(frontmatterRaw)
		// Foreign text is untrusted until this project has trusted this exact
		// revision of it (ADR-0051 amendment 1, A1.6).
		if publisher, foreign := skilltrust.Foreign(parentProject, projectID); foreign {
			skill.PublisherProjectID = publisher
			skill.Untrusted = !skilltrust.Trusted(skill.Instructions, trusted) && !skilltrust.PublisherTrusted(publisher, publishers)
		}
		versionIDs = append(versionIDs, skill.BaseVersionID)
		found[skill.SkillID] = skill
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("project skills: read: %w", err)
	}
	filesByVersion, err := r.querySkillVersionFiles(ctx, schema, versionIDs)
	if err != nil {
		return nil, err
	}
	result := make([]agentexecutionapp.CurrentProjectSkill, 0, len(skillIDs))
	for _, id := range skillIDs {
		skill, ok := found[id]
		if !ok || skill.Instructions == "" {
			return nil, agentexecutionapp.ErrProjectSkillUnknown
		}
		skill.FilesManifest = filesByVersion[skill.BaseVersionID]
		result = append(result, skill)
	}
	return result, nil
}

func listProjectSkillsSQL(schema, predicate string) string {
	return fmt.Sprintf(`
SELECT sk.id, sv.id, sk.name, COALESCE(sk.description, ''), COALESCE(sv.instructions, ''),
       COALESCE(sv.meta -> 'icon_meta', 'null'::jsonb),
       COALESCE(sv.meta ->> 'parent_project_id', ''),
       COALESCE(sv.manifest_sha256, ''),
       COALESCE(sv.frontmatter_json, '{}'::jsonb),
       COALESCE((SELECT array_agg(st.revision) FROM %[1]s.skill_trust st
                 WHERE st.skill_id = sk.id AND st.revoked_at IS NULL), '{}'::text[]),
       COALESCE(sv.author_id, 0)::bigint
FROM %[1]s.skills sk
JOIN %[1]s.skill_versions sv ON sv.skill_id = sk.id AND sv.name = 'base'
WHERE COALESCE(sv.instructions, '') <> ''
  AND LOWER(COALESCE(sv.frontmatter_json ->> 'disable-model-invocation', sv.frontmatter_json ->> 'disable_model_invocation', sv.meta ->> 'disable_model_invocation', sv.meta ->> 'disable-model-invocation', 'false')) <> 'true'%[2]s
ORDER BY sk.id ASC
LIMIT $1`, schema, predicate)
}

// ListActorVisibleProjectSkills lists the project skills personUserID can
// read that the model may load (excluding disable_model_invocation), with
// frozen package manifests and trust metadata, for a turn's skill catalogue
// (ADR-0050 amendment 3). The folder predicate is the person's, never the
// caller in ctx: an unattended turn's catalogue is its mandate holder's.
func (r *ProjectSkillsRepo) ListActorVisibleProjectSkills(
	ctx context.Context,
	projectID int64,
	personUserID int64,
	limit int,
) ([]agentexecutionapp.CurrentProjectSkill, error) {
	if r == nil || r.pool == nil {
		return nil, errors.New("project skills: no pool")
	}
	if projectID <= 0 || personUserID <= 0 || limit <= 0 {
		return nil, nil
	}
	schema, err := tenantSchema(fmt.Sprintf("%d", projectID))
	if err != nil {
		return nil, err
	}
	access, err := foldervisibility.ResolveFor(ctx, r.pool, schema, personUserID)
	if err != nil {
		return nil, fmt.Errorf("project skills list: folder visibility: %w", err)
	}
	predicate := ""
	args := []any{limit}
	if access.FolderRestrictions {
		predicate = " AND " + foldervisibility.ExclusionSQL(schema, "sk.id", "$2", "$3")
		args = append(args, []string{"skill"}, access.ActorID)
	}
	rows, err := r.pool.Query(ctx, listProjectSkillsSQL(schema, predicate), args...)
	if err != nil {
		return nil, fmt.Errorf("project skills list: read: %w", err)
	}
	defer rows.Close()
	result := make([]agentexecutionapp.CurrentProjectSkill, 0, limit)
	versionIDs := make([]int64, 0, limit)
	publishers := trustedSkillPublishers(ctx, r.pool)
	for rows.Next() {
		var skill agentexecutionapp.CurrentProjectSkill
		var skillID, versionID int32
		var icon, frontmatterRaw []byte
		var parentProject, manifestSHA string
		var trusted []string
		if err := rows.Scan(&skillID, &versionID, &skill.Name, &skill.Description, &skill.Instructions, &icon,
			&parentProject, &manifestSHA, &frontmatterRaw, &trusted, &skill.AuthorID); err != nil {
			return nil, fmt.Errorf("project skills list: scan: %w", err)
		}
		skill.SkillID, skill.BaseVersionID = int64(skillID), int64(versionID)
		skill.IconMeta = json.RawMessage(icon)
		skill.ManifestSHA256 = manifestSHA
		skill.DisableModelInvocation, skill.ArgumentHint = parseSkillFrontmatterFields(frontmatterRaw)
		if skill.DisableModelInvocation {
			continue
		}
		if publisher, foreign := skilltrust.Foreign(parentProject, projectID); foreign {
			skill.PublisherProjectID = publisher
			skill.Untrusted = !skilltrust.Trusted(skill.Instructions, trusted) && !skilltrust.PublisherTrusted(publisher, publishers)
		}
		versionIDs = append(versionIDs, skill.BaseVersionID)
		result = append(result, skill)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("project skills list: read: %w", err)
	}
	if len(versionIDs) > 0 {
		filesByVersion, err := r.querySkillVersionFiles(ctx, schema, versionIDs)
		if err != nil {
			return nil, err
		}
		for i := range result {
			result[i].FilesManifest = filesByVersion[result[i].BaseVersionID]
		}
	}
	return result, nil
}

// ResolveSkillPackageMetadata loads frozen manifest_sha256, frontmatter, trust,
// and skill_version_files entries for attached skill versions in one batched read.
func (r *ProjectSkillsRepo) ResolveSkillPackageMetadata(
	ctx context.Context,
	projectID int64,
	versionIDs []int64,
) (map[int64]agentexecutionapp.CurrentSkillPackageMetadata, error) {
	if r == nil || r.pool == nil || projectID <= 0 || len(versionIDs) == 0 {
		return nil, nil
	}
	schema, err := tenantSchema(fmt.Sprintf("%d", projectID))
	if err != nil {
		return nil, err
	}
	access, err := foldervisibility.Resolve(ctx, r.pool, schema)
	if err != nil {
		return nil, fmt.Errorf("project skills: folder visibility: %w", err)
	}
	predicate := ""
	args := []any{versionIDs}
	if access.FolderRestrictions {
		predicate = " AND " + foldervisibility.ExclusionSQL(schema, "sk.id", "$2", "$3")
		args = append(args, []string{"skill"}, access.ActorID)
	}
	rows, err := r.pool.Query(ctx, fmt.Sprintf(`
SELECT sv.id, COALESCE(sv.instructions, ''), COALESCE(sv.meta ->> 'parent_project_id', ''),
       COALESCE(sv.manifest_sha256, ''), COALESCE(sv.frontmatter_json, '{}'::jsonb),
       COALESCE((SELECT array_agg(st.revision) FROM %[1]s.skill_trust st
                 WHERE st.skill_id = sk.id AND st.revoked_at IS NULL), '{}'::text[])
FROM %[1]s.skill_versions sv
JOIN %[1]s.skills sk ON sk.id = sv.skill_id
WHERE sv.id = ANY($1::bigint[])%[2]s`, schema, predicate), args...)
	if err != nil {
		return nil, fmt.Errorf("project skills: package metadata: %w", err)
	}
	defer rows.Close()
	publishers := trustedSkillPublishers(ctx, r.pool)
	out := make(map[int64]agentexecutionapp.CurrentSkillPackageMetadata, len(versionIDs))
	foundIDs := make([]int64, 0, len(versionIDs))
	for rows.Next() {
		var versionID int64
		var instructions, parentProject, manifestSHA string
		var frontmatterRaw []byte
		var trusted []string
		if err := rows.Scan(&versionID, &instructions, &parentProject, &manifestSHA, &frontmatterRaw, &trusted); err != nil {
			return nil, fmt.Errorf("project skills: scan package metadata: %w", err)
		}
		disableModel, argHint := parseSkillFrontmatterFields(frontmatterRaw)
		meta := agentexecutionapp.CurrentSkillPackageMetadata{
			SkillVersionID:         versionID,
			ManifestSHA256:         manifestSHA,
			DisableModelInvocation: disableModel,
			ArgumentHint:           argHint,
		}
		if publisher, foreign := skilltrust.Foreign(parentProject, projectID); foreign {
			meta.PublisherProjectID = publisher
			meta.Untrusted = !skilltrust.Trusted(instructions, trusted) && !skilltrust.PublisherTrusted(publisher, publishers)
		}
		foundIDs = append(foundIDs, versionID)
		out[versionID] = meta
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("project skills: package metadata rows: %w", err)
	}
	filesByVersion, err := r.querySkillVersionFiles(ctx, schema, foundIDs)
	if err != nil {
		return nil, err
	}
	for versionID, meta := range out {
		meta.FilesManifest = filesByVersion[versionID]
		out[versionID] = meta
	}
	return out, nil
}

func (r *ProjectSkillsRepo) querySkillVersionFiles(
	ctx context.Context,
	schema string,
	versionIDs []int64,
) (map[int64][]agentexecutionapp.CurrentSkillFileManifestEntry, error) {
	if len(versionIDs) == 0 {
		return nil, nil
	}
	rows, err := r.pool.Query(ctx, fmt.Sprintf(`
SELECT skill_version_id, path, size_bytes, is_text, sha256
FROM %s.skill_version_files
WHERE skill_version_id = ANY($1::bigint[])
ORDER BY skill_version_id ASC, path ASC`, schema), versionIDs)
	if err != nil {
		return nil, fmt.Errorf("project skills: query files: %w", err)
	}
	defer rows.Close()
	byVersion := make(map[int64][]agentexecutionapp.CurrentSkillFileManifestEntry, len(versionIDs))
	for rows.Next() {
		var versionID int64
		var entry agentexecutionapp.CurrentSkillFileManifestEntry
		var size int64
		if err := rows.Scan(&versionID, &entry.Path, &size, &entry.IsText, &entry.SHA256); err != nil {
			return nil, fmt.Errorf("project skills: scan file: %w", err)
		}
		if size > 0 {
			entry.SizeBytes = uint64(size)
		}
		byVersion[versionID] = append(byVersion[versionID], entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("project skills: query files rows: %w", err)
	}
	return byVersion, nil
}

func parseSkillFrontmatterFields(raw []byte) (disableModelInvocation bool, argumentHint string) {
	if len(raw) == 0 {
		return false, ""
	}
	var fm map[string]any
	if err := json.Unmarshal(raw, &fm); err != nil || fm == nil {
		return false, ""
	}
	if val, ok := fm["disable-model-invocation"].(bool); ok && val {
		disableModelInvocation = true
	} else if val, ok := fm["disable_model_invocation"].(bool); ok && val {
		disableModelInvocation = true
	}
	if hint, ok := fm["argument-hint"].(string); ok {
		argumentHint = strings.TrimSpace(hint)
	} else if hint, ok := fm["argument_hint"].(string); ok {
		argumentHint = strings.TrimSpace(hint)
	}
	return disableModelInvocation, argumentHint
}
