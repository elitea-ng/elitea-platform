package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/foldervisibility"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/projectskills"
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
	_ agentexecutionapp.CurrentSkillVersionTrustResolver = (*ProjectSkillsRepo)(nil)
)

// ResolveCurrentProjectSkills answers the skills in the order of skillIDs.
// Any id that is missing, hidden from the caller or without instructions is
// ErrProjectSkillUnknown: the same answer for all three, so the response does
// not tell a caller which ids exist. The caller is the user in ctx.
func (r *ProjectSkillsRepo) ResolveCurrentProjectSkills(
	ctx context.Context,
	projectID objectids.ProjectID,
	skillIDs []objectids.SkillID,
) ([]agentexecutionapp.CurrentProjectSkill, error) {
	if r == nil || r.pool == nil {
		return nil, errors.New("project skills: no pool")
	}
	if !projectID.Valid() || len(skillIDs) == 0 {
		return nil, agentexecutionapp.ErrProjectSkillUnknown
	}
	schema, err := tenantSchema(projectID.String())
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
       COALESCE(sv.run_settings, '{}'::jsonb),
       COALESCE((SELECT array_agg(st.revision) FROM %[1]s.skill_trust st
                 WHERE st.skill_id = sk.id AND st.revoked_at IS NULL), '{}'::text[]),
       COALESCE(sv.author_id, '00000000-0000-0000-0000-000000000000'::uuid)
FROM %[1]s.skills sk
JOIN %[1]s.skill_versions sv ON sv.skill_id = sk.id AND sv.name = 'base'
WHERE sk.id = ANY($1::uuid[])%[2]s`, schema, predicate), args...)
	if err != nil {
		return nil, fmt.Errorf("project skills: read: %w", err)
	}
	defer rows.Close()
	found := make(map[objectids.SkillID]agentexecutionapp.CurrentProjectSkill, len(skillIDs))
	versionIDs := make([]objectids.SkillVersionID, 0, len(skillIDs))
	publishers := trustedSkillPublishers(ctx, r.pool)
	for rows.Next() {
		var skill agentexecutionapp.CurrentProjectSkill
		var skillID objectids.SkillID
		var versionID objectids.SkillVersionID
		var icon, frontmatterRaw, runSettingsRaw []byte
		var parentProject, manifestSHA string
		var trusted []string
		if err := rows.Scan(&skillID, &versionID, &skill.Name, &skill.Description, &skill.Instructions, &icon,
			&parentProject, &manifestSHA, &frontmatterRaw, &runSettingsRaw, &trusted, &skill.AuthorID); err != nil {
			return nil, fmt.Errorf("project skills: scan: %w", err)
		}
		skill.SkillID, skill.BaseVersionID = skillID, versionID
		skill.IconMeta = json.RawMessage(icon)
		skill.ManifestSHA256 = manifestSHA
		skill.DisableModelInvocation, skill.ArgumentHint, skill.AllowedTools = parseSkillFrontmatterFields(frontmatterRaw)
		skill.RunSettings = parseSkillRunSettings(runSettingsRaw)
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
       COALESCE(sv.run_settings, '{}'::jsonb),
       COALESCE((SELECT array_agg(st.revision) FROM %[1]s.skill_trust st
                 WHERE st.skill_id = sk.id AND st.revoked_at IS NULL), '{}'::text[]),
       COALESCE(sv.author_id, '00000000-0000-0000-0000-000000000000'::uuid)
FROM %[1]s.skills sk
JOIN %[1]s.skill_versions sv ON sv.skill_id = sk.id AND sv.name = 'base'
WHERE COALESCE(sv.instructions, '') <> ''
  AND LOWER(COALESCE(sv.frontmatter_json ->> 'disable-model-invocation', sv.frontmatter_json ->> 'disable_model_invocation', sv.meta ->> 'disable_model_invocation', sv.meta ->> 'disable-model-invocation', 'false')) <> 'true'%[2]s
ORDER BY sk.created_at ASC, sk.id ASC
LIMIT $1`, schema, predicate)
}

// ListActorVisibleProjectSkills lists the project skills personUserID can
// read that the model may load (excluding disable_model_invocation), with
// frozen package manifests and trust metadata, for a turn's skill catalogue
// (ADR-0050 amendment 3). The folder predicate is the person's, never the
// caller in ctx: an unattended turn's catalogue is its mandate holder's.
func (r *ProjectSkillsRepo) ListActorVisibleProjectSkills(
	ctx context.Context,
	projectID objectids.ProjectID,
	personUserID objectids.UserID,
	limit int,
) ([]agentexecutionapp.CurrentProjectSkill, error) {
	return r.listVisible(ctx, projectID, personUserID, limit, nil, true)
}

// searchMatch adds a skill match to a list: the predicate to append, whose
// placeholders start at first, and its arguments.
type searchMatch func(first int) (string, []any)

// listVisible is ListActorVisibleProjectSkills with an optional match and
// the choice to read the package manifests.
func (r *ProjectSkillsRepo) listVisible(
	ctx context.Context,
	projectID objectids.ProjectID,
	personUserID objectids.UserID,
	limit int,
	match searchMatch,
	withFiles bool,
) ([]agentexecutionapp.CurrentProjectSkill, error) {
	if r == nil || r.pool == nil {
		return nil, errors.New("project skills: no pool")
	}
	if !projectID.Valid() || !personUserID.Valid() || limit <= 0 {
		return nil, nil
	}
	schema, err := tenantSchema(projectID.String())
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
	if match != nil {
		matchPredicate, matchArgs := match(len(args) + 1)
		predicate += " AND " + matchPredicate
		args = append(args, matchArgs...)
	}
	rows, err := r.pool.Query(ctx, listProjectSkillsSQL(schema, predicate), args...)
	if err != nil {
		return nil, fmt.Errorf("project skills list: read: %w", err)
	}
	defer rows.Close()
	result := make([]agentexecutionapp.CurrentProjectSkill, 0, min(limit, 64))
	versionIDs := make([]objectids.SkillVersionID, 0, min(limit, 64))
	publishers := trustedSkillPublishers(ctx, r.pool)
	for rows.Next() {
		var skill agentexecutionapp.CurrentProjectSkill
		var skillID objectids.SkillID
		var versionID objectids.SkillVersionID
		var icon, frontmatterRaw, runSettingsRaw []byte
		var parentProject, manifestSHA string
		var trusted []string
		if err := rows.Scan(&skillID, &versionID, &skill.Name, &skill.Description, &skill.Instructions, &icon,
			&parentProject, &manifestSHA, &frontmatterRaw, &runSettingsRaw, &trusted, &skill.AuthorID); err != nil {
			return nil, fmt.Errorf("project skills list: scan: %w", err)
		}
		skill.SkillID, skill.BaseVersionID = skillID, versionID
		skill.IconMeta = json.RawMessage(icon)
		skill.ManifestSHA256 = manifestSHA
		skill.DisableModelInvocation, skill.ArgumentHint, skill.AllowedTools = parseSkillFrontmatterFields(frontmatterRaw)
		skill.RunSettings = parseSkillRunSettings(runSettingsRaw)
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
	if withFiles && len(versionIDs) > 0 {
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

// SearchActorVisibleProjectSkills searches, by name and description, every
// project skill personUserID can read that the model may load (#3656): the
// catalogue's reach without its read window. The exclusions are the
// catalogue's: disable_model_invocation, folder access, and a skill the
// project has not trusted (never answered, so a search cannot show text the
// project has not accepted). The query is matched word by word; a skill with
// none of the query's words, and whose whole name is not inside the query, is
// not answered. An empty query answers every readable skill. The answer holds
// at most projectskills.SearchMaxHits skills, oldest first, and counts the
// matches in all; the worker ranks them.
func (r *ProjectSkillsRepo) SearchActorVisibleProjectSkills(
	ctx context.Context,
	projectID objectids.ProjectID,
	personUserID objectids.UserID,
	query string,
) (projectskills.SearchResult, error) {
	var match searchMatch
	if terms := projectskills.SearchTerms(query); len(terms) > 0 || strings.TrimSpace(query) != "" {
		lowered := strings.ToLower(query)
		patterns := make([]string, 0, len(terms))
		for _, term := range terms {
			patterns = append(patterns, "%"+term+"%")
		}
		match = func(first int) (string, []any) {
			return fmt.Sprintf(
				"((sk.name <> '' AND position(lower(sk.name) in $%[1]d::text) > 0) OR sk.name ILIKE ANY($%[2]d::text[]) OR COALESCE(sk.description, '') ILIKE ANY($%[2]d::text[]))",
				first, first+1), []any{lowered, patterns}
		}
	}
	skills, err := r.listVisible(ctx, projectID, personUserID, projectskills.SearchScanCap, match, false)
	if err != nil {
		return projectskills.SearchResult{}, err
	}
	result := projectskills.SearchResult{Hits: make([]projectskills.SearchHit, 0, min(len(skills), projectskills.SearchMaxHits))}
	seenNames := make(map[string]bool, len(skills))
	for _, skill := range skills {
		name := strings.ToLower(strings.TrimSpace(skill.Name))
		if skill.Untrusted || seenNames[name] {
			continue
		}
		seenNames[name] = true
		result.Total++
		if len(result.Hits) < projectskills.SearchMaxHits {
			result.Hits = append(result.Hits, projectskills.SearchHit{
				SkillID: skill.SkillID, VersionID: skill.BaseVersionID, Name: skill.Name,
				Description: skill.Description, ArgumentHint: skill.ArgumentHint,
			})
		}
	}
	result.Capped = len(skills) >= projectskills.SearchScanCap
	return result, nil
}

// ResolveSkillPackageMetadata loads frozen manifest_sha256, frontmatter, trust,
// and skill_version_files entries for attached skill versions in one batched read.
func (r *ProjectSkillsRepo) ResolveSkillPackageMetadata(
	ctx context.Context,
	projectID objectids.ProjectID,
	versionIDs []objectids.SkillVersionID,
) (map[objectids.SkillVersionID]agentexecutionapp.CurrentSkillPackageMetadata, error) {
	if r == nil || r.pool == nil || !projectID.Valid() || len(versionIDs) == 0 {
		return nil, nil
	}
	schema, err := tenantSchema(projectID.String())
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
       COALESCE(sv.run_settings, '{}'::jsonb),
       COALESCE((SELECT array_agg(st.revision) FROM %[1]s.skill_trust st
                 WHERE st.skill_id = sk.id AND st.revoked_at IS NULL), '{}'::text[])
FROM %[1]s.skill_versions sv
JOIN %[1]s.skills sk ON sk.id = sv.skill_id
WHERE sv.id = ANY($1::uuid[])%[2]s`, schema, predicate), args...)
	if err != nil {
		return nil, fmt.Errorf("project skills: package metadata: %w", err)
	}
	defer rows.Close()
	publishers := trustedSkillPublishers(ctx, r.pool)
	out := make(map[objectids.SkillVersionID]agentexecutionapp.CurrentSkillPackageMetadata, len(versionIDs))
	foundIDs := make([]objectids.SkillVersionID, 0, len(versionIDs))
	for rows.Next() {
		var versionID objectids.SkillVersionID
		var instructions, parentProject, manifestSHA string
		var frontmatterRaw, runSettingsRaw []byte
		var trusted []string
		if err := rows.Scan(&versionID, &instructions, &parentProject, &manifestSHA, &frontmatterRaw, &runSettingsRaw, &trusted); err != nil {
			return nil, fmt.Errorf("project skills: scan package metadata: %w", err)
		}
		disableModel, argHint, allowedTools := parseSkillFrontmatterFields(frontmatterRaw)
		meta := agentexecutionapp.CurrentSkillPackageMetadata{
			SkillVersionID:         versionID,
			ManifestSHA256:         manifestSHA,
			DisableModelInvocation: disableModel,
			ArgumentHint:           argHint,
			AllowedTools:           allowedTools,
			RunSettings:            parseSkillRunSettings(runSettingsRaw),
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

// ResolveSkillVersionTrust reads the trust facts of each skill version in
// projectID (ADR-0051 amendment 1, A1.6): whether it was forked from another
// project, whether that publisher is trusted, and the revisions the project
// trusts for the skill. The caller judges the text it froze against them, so a
// trust record for a later edit never covers older text. A version made in the
// project, under any version name, is not foreign (#3966). It reads lineage
// and trust rows only, so no folder rule applies and no caller is needed in
// ctx. A version id that is not in the project is left out of the answer.
func (r *ProjectSkillsRepo) ResolveSkillVersionTrust(
	ctx context.Context,
	projectID objectids.ProjectID,
	versionIDs []objectids.SkillVersionID,
) (map[objectids.SkillVersionID]agentexecutionapp.CurrentSkillVersionTrust, error) {
	if r == nil || r.pool == nil {
		return nil, errors.New("project skills: no pool")
	}
	if !projectID.Valid() || len(versionIDs) == 0 {
		return nil, nil
	}
	schema, err := tenantSchema(projectID.String())
	if err != nil {
		return nil, err
	}
	rows, err := r.pool.Query(ctx, fmt.Sprintf(`
SELECT sv.id, COALESCE(sv.meta ->> 'parent_project_id', ''),
       COALESCE((SELECT array_agg(st.revision) FROM %[1]s.skill_trust st
                 WHERE st.skill_id = sv.skill_id AND st.revoked_at IS NULL), '{}'::text[])
FROM %[1]s.skill_versions sv
WHERE sv.id = ANY($1::uuid[])`, schema), versionIDs)
	if err != nil {
		return nil, fmt.Errorf("project skills: version trust: %w", err)
	}
	defer rows.Close()
	publishers := trustedSkillPublishers(ctx, r.pool)
	out := make(map[objectids.SkillVersionID]agentexecutionapp.CurrentSkillVersionTrust, len(versionIDs))
	for rows.Next() {
		var versionID objectids.SkillVersionID
		var parentProject string
		var trusted []string
		if err := rows.Scan(&versionID, &parentProject, &trusted); err != nil {
			return nil, fmt.Errorf("project skills: scan version trust: %w", err)
		}
		var fact agentexecutionapp.CurrentSkillVersionTrust
		if publisher, foreign := skilltrust.Foreign(parentProject, projectID); foreign {
			fact.Foreign = true
			fact.PublisherProjectID = publisher
			fact.PublisherTrusted = skilltrust.PublisherTrusted(publisher, publishers)
			fact.TrustedRevisions = trusted
		}
		out[versionID] = fact
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("project skills: version trust rows: %w", err)
	}
	return out, nil
}

func (r *ProjectSkillsRepo) querySkillVersionFiles(
	ctx context.Context,
	schema string,
	versionIDs []objectids.SkillVersionID,
) (map[objectids.SkillVersionID][]agentexecutionapp.CurrentSkillFileManifestEntry, error) {
	if len(versionIDs) == 0 {
		return nil, nil
	}
	rows, err := r.pool.Query(ctx, fmt.Sprintf(`
SELECT skill_version_id, path, size_bytes, is_text, sha256
FROM %s.skill_version_files
WHERE skill_version_id = ANY($1::uuid[])
ORDER BY skill_version_id ASC, path ASC`, schema), versionIDs)
	if err != nil {
		return nil, fmt.Errorf("project skills: query files: %w", err)
	}
	defer rows.Close()
	byVersion := make(map[objectids.SkillVersionID][]agentexecutionapp.CurrentSkillFileManifestEntry, len(versionIDs))
	for rows.Next() {
		var versionID objectids.SkillVersionID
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

func parseSkillFrontmatterFields(raw []byte) (disableModelInvocation bool, argumentHint string, allowedTools []string) {
	if len(raw) == 0 {
		return false, "", nil
	}
	var fm map[string]any
	if err := json.Unmarshal(raw, &fm); err != nil || fm == nil {
		return false, "", nil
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
	rawAllowed, hasAllowed := fm["allowed-tools"]
	if !hasAllowed {
		rawAllowed = fm["allowed_tools"]
	}
	allowedTools = parseSkillAllowedTools(rawAllowed)
	return disableModelInvocation, argumentHint, allowedTools
}

func parseSkillAllowedTools(raw any) []string {
	const maxAllowed = 128
	var items []string
	switch v := raw.(type) {
	case string:
		for _, tok := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r' }) {
			if tok != "" {
				items = append(items, tok)
			}
		}
	case []any:
		for _, entry := range v {
			if s, ok := entry.(string); ok {
				s = strings.TrimSpace(s)
				if s != "" {
					items = append(items, s)
				}
			}
		}
	}
	if len(items) == 0 {
		return nil
	}
	if len(items) > maxAllowed {
		items = items[:maxAllowed]
	}
	out := make([]string, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		if len(item) > 256 || strings.ContainsAny(item, "\x00\r\n") {
			continue
		}
		key := strings.ToLower(item)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, item)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func parseSkillRunSettings(raw []byte) *agentexecutionapp.CurrentSkillRunSettings {
	if len(raw) == 0 {
		return nil
	}
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil || len(root) == 0 {
		return nil
	}
	out := &agentexecutionapp.CurrentSkillRunSettings{}
	hasAny := false
	if ignore, ok := root["ignore_project_context"].(bool); ok {
		out.IgnoreProjectContext = &ignore
		hasAny = true
	}
	if llm, ok := root["llm_settings"].(map[string]any); ok {
		if modelName, ok := llm["model_name"].(string); ok {
			trimmed := strings.TrimSpace(modelName)
			if trimmed != "" && len(trimmed) <= 256 && !strings.ContainsAny(trimmed, "\x00\r\n") {
				out.ModelName = &trimmed
				hasAny = true
			}
		}
		if temp, ok := llm["temperature"].(float64); ok && !math.IsNaN(temp) && !math.IsInf(temp, 0) && temp >= 0 && temp <= 2.0 {
			out.Temperature = &temp
			hasAny = true
		}
		if maxTokRaw, ok := llm["max_tokens"].(float64); ok && !math.IsNaN(maxTokRaw) && !math.IsInf(maxTokRaw, 0) && maxTokRaw >= 1 && maxTokRaw <= 1_000_000 {
			tok := uint32(maxTokRaw)
			out.MaxTokens = &tok
			hasAny = true
		}
		if effort, ok := llm["reasoning_effort"].(string); ok {
			trimmed := strings.ToLower(strings.TrimSpace(effort))
			if trimmed == "none" || trimmed == "low" || trimmed == "medium" || trimmed == "high" || trimmed == "auto" {
				out.ReasoningEffort = &trimmed
				hasAny = true
			}
		}
	}
	if !hasAny {
		return nil
	}
	return out
}
