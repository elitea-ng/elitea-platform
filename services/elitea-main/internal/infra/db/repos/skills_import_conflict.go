package repos

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/foldervisibility"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

var _ skills.ImportConflictRepository = (*SkillsRepo)(nil)

// skillNamesLockNamespace and the project number key the transaction lock that
// serialises the writers that choose a skill name under an import choice, so
// two duplicates cannot both take "name-2".
const skillNamesLockNamespace int32 = 0x534B4E4D // 'SKNM'

// duplicateNameBatch is how many candidate names one query tries.
const duplicateNameBatch = 50

type rowQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// nameMatchRow is one skill that carries a name the import holds.
type nameMatchRow struct {
	// index is the position of the checked name in the list that was asked.
	index       int
	checked     string
	id          objectids.SkillID
	name        string
	description string
	createdAt   time.Time
	baseID      *objectids.SkillVersionID
	baseStatus  string
	fileCount   int
	state       string
}

func (m nameMatchRow) idString() string { return m.id.String() }

func (m nameMatchRow) baseDraft() bool { return m.baseID != nil && m.baseStatus == "draft" }

// toMatch is the wire shape of the row.
func (m nameMatchRow) toMatch(canUpdate bool) skills.NameMatch {
	match := skills.NameMatch{
		Name:             m.checked,
		ExistingName:     m.name,
		ID:               m.idString(),
		CreatedAt:        m.createdAt,
		Exact:            m.name == m.checked,
		PackageFileCount: m.fileCount,
		BaseState:        m.state,
		CanReplace:       canUpdate && m.baseDraft(),
	}
	if m.baseID != nil {
		match.BaseVersionID = m.baseID.String()
	}
	switch {
	case !canUpdate:
		match.BlockedReason = skills.BlockedNoUpdatePermission
	case !m.baseDraft():
		match.BlockedReason = skills.BlockedBaseNotDraft
	}
	return match
}

// queryNameMatches lists, for each name asked, the skills the caller may see
// whose name equals it under lower(trim(name)): the visibility rule of Get and
// List. The comparison runs in the database on both sides, so the name check
// and the import agree on what "the same name" means.
func queryNameMatches(ctx context.Context, q rowQuerier, s string, access foldervisibility.Access, names []string) ([]nameMatchRow, error) {
	predicate := ""
	args := []any{names}
	if access.FolderRestrictions {
		predicate = " AND " + foldervisibility.ExclusionSQL(s, "sk.id", "$2", "$3")
		args = append(args, []string{"skill"}, access.ActorID)
	}
	rows, err := q.Query(ctx, fmt.Sprintf(`
		SELECT n.ord, n.name, sk.id, sk.name, COALESCE(sk.description, ''), sk.created_at,
			sv.id, COALESCE(sv.status, ''),
			(SELECT count(*) FROM %[1]s.skill_version_files f WHERE f.skill_version_id = sv.id),
			concat_ws(E'\x1e', sk.name, COALESCE(sk.description, ''), COALESCE(sv.instructions, ''),
				COALESCE(sv.manifest_sha256, ''), COALESCE(sv.frontmatter_json::text, ''),
				COALESCE(sv.run_settings::text, ''), COALESCE(sv.meta::text, ''), COALESCE(sv.status, ''),
				(SELECT COALESCE(string_agg(t.name, E'\x1f' ORDER BY t.name), '')
					FROM %[1]s.skill_version_tag_association a JOIN %[1]s.tags t ON t.id = a.tag_id
					WHERE a.version_id = sv.id))
		FROM unnest($1::text[]) WITH ORDINALITY AS n(name, ord)
		JOIN %[1]s.skills sk ON lower(btrim(sk.name)) = lower(btrim(n.name))
		LEFT JOIN %[1]s.skill_versions sv ON sv.skill_id = sk.id AND sv.name = 'base'
		WHERE true`+predicate+`
		ORDER BY n.ord, sk.created_at, sk.id`, s), args...)
	if err != nil {
		return nil, fmt.Errorf("skills: name matches: %w", err)
	}
	defer rows.Close()
	var out []nameMatchRow
	for rows.Next() {
		var m nameMatchRow
		var ord int64
		var stateInput string
		if err := rows.Scan(&ord, &m.checked, &m.id, &m.name, &m.description, &m.createdAt,
			&m.baseID, &m.baseStatus, &m.fileCount, &stateInput); err != nil {
			return nil, fmt.Errorf("skills: scan name match: %w", err)
		}
		m.index = int(ord) - 1
		sum := sha256.Sum256([]byte(stateInput))
		m.state = hex.EncodeToString(sum[:])
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("skills: name matches: %w", err)
	}
	return out, nil
}

// freeDuplicateName answers the first free "name-2", "name-3", ... over EVERY
// skill of the project, those the caller cannot see included, without saying
// why a number was skipped. The name is clipped to 128 characters with its
// suffix.
func freeDuplicateName(ctx context.Context, q rowQuerier, s, name string) (string, error) {
	base := strings.TrimSpace(name)
	for start := 2; start < 100000; start += duplicateNameBatch {
		candidates := make([]string, 0, duplicateNameBatch)
		for n := start; n < start+duplicateNameBatch; n++ {
			suffix := "-" + strconv.Itoa(n)
			candidates = append(candidates, clipRunes(base, skills.MaxSkillNameLength-utf8.RuneCountInString(suffix))+suffix)
		}
		rows, err := q.Query(ctx, fmt.Sprintf(`
			SELECT c.ord FROM unnest($1::text[]) WITH ORDINALITY AS c(name, ord)
			WHERE NOT EXISTS (SELECT 1 FROM %s.skills sk WHERE lower(btrim(sk.name)) = lower(btrim(c.name)))
			ORDER BY c.ord LIMIT 1`, s), candidates)
		if err != nil {
			return "", fmt.Errorf("skills: free duplicate name: %w", err)
		}
		var free int64
		found := false
		if rows.Next() {
			found = true
			if err := rows.Scan(&free); err != nil {
				rows.Close()
				return "", fmt.Errorf("skills: free duplicate name: %w", err)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return "", fmt.Errorf("skills: free duplicate name: %w", err)
		}
		if found {
			return candidates[free-1], nil
		}
	}
	return "", apierr.Conflict("no free duplicate name for the skill")
}

// clipRunes cuts s to at most n characters, and trims the space the cut may
// leave at its end.
func clipRunes(s string, n int) string {
	if n < 0 {
		n = 0
	}
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return strings.TrimSpace(string([]rune(s)[:n]))
}

// CheckNames answers checkSkillNames. See skills.ImportConflictRepository.
func (r *SkillsRepo) CheckNames(ctx context.Context, projectID string, names []string, canUpdate bool) (skills.NameCheckResult, error) {
	s, err := tenantSchema(projectID)
	if err != nil {
		return skills.NameCheckResult{}, err
	}
	asked := make([]string, 0, len(names))
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if strings.TrimSpace(name) == "" || seen[name] {
			continue
		}
		seen[name] = true
		asked = append(asked, name)
	}
	result := skills.NameCheckResult{Matches: []skills.NameMatch{}, SuggestedNames: []skills.SuggestedName{}}
	if len(asked) == 0 {
		return result, nil
	}
	access, err := foldervisibility.Resolve(ctx, r.pool, s)
	if err != nil {
		return skills.NameCheckResult{}, fmt.Errorf("skills: name check visibility: %w", err)
	}
	rows, err := queryNameMatches(ctx, r.pool, s, access, asked)
	if err != nil {
		return skills.NameCheckResult{}, err
	}
	matched := map[int]bool{}
	for _, row := range rows {
		matched[row.index] = true
		result.Matches = append(result.Matches, row.toMatch(canUpdate))
	}
	for i, name := range asked {
		if !matched[i] {
			continue
		}
		suggested, err := freeDuplicateName(ctx, r.pool, s, name)
		if err != nil {
			return skills.NameCheckResult{}, err
		}
		result.SuggestedNames = append(result.SuggestedNames, skills.SuggestedName{Name: name, SuggestedName: suggested})
	}
	return result, nil
}

// importPlan is what an import under a choice does with each of its skills.
type importPlan struct {
	// targets[i] is the skill package i replaces, or nil.
	targets []*nameMatchRow
	// colliding[i] says package i met a skill of its name.
	colliding []bool
}

// ImportWithChoice writes an import under an on_conflict choice. See
// skills.ImportConflictRepository.
func (r *SkillsRepo) ImportWithChoice(ctx context.Context, projectID string, authorID objectids.UserID, in skills.ImportChoice) (skills.ImportChoiceResult, error) {
	if len(in.Packages) == 0 {
		return skills.ImportChoiceResult{}, apierr.BadRequest("no skills to import")
	}
	s, err := tenantSchema(projectID)
	if err != nil {
		return skills.ImportChoiceResult{}, err
	}
	ownerID, err := tenantschema.OwnerID(projectID)
	if err != nil {
		return skills.ImportChoiceResult{}, err
	}
	// The handler reads the author from the authenticated principal, so a missing one is a bug in the caller, not a refusal.
	if !authorID.Valid() {
		return skills.ImportChoiceResult{}, errors.New("skills: import needs the id of the authenticated author")
	}
	var allFiles []skills.SkillPackageFileData
	names := make([]string, 0, len(in.Packages))
	for _, pkg := range in.Packages {
		if err := skills.ValidatePackageEntries(pkg.Files); err != nil {
			return skills.ImportChoiceResult{}, err
		}
		allFiles = append(allFiles, pkg.Files...)
		names = append(names, pkg.Name)
	}
	access, err := foldervisibility.Resolve(ctx, r.pool, s)
	if err != nil {
		return skills.ImportChoiceResult{}, fmt.Errorf("skills: import visibility: %w", err)
	}
	if err := r.stageContent(ctx, projectID, allFiles); err != nil {
		return skills.ImportChoiceResult{}, err
	}

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return skills.ImportChoiceResult{}, fmt.Errorf("skills: import: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	pid, err := acquireSkillFilesWriteLock(ctx, tx, projectID)
	if err != nil {
		return skills.ImportChoiceResult{}, err
	}
	if err := r.stageContent(ctx, projectID, allFiles); err != nil {
		return skills.ImportChoiceResult{}, err
	}
	k1, k2 := skillNamesAdvisoryKeys(pid)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1::int4, $2::int4)`, k1, k2); err != nil {
		return skills.ImportChoiceResult{}, fmt.Errorf("skills: import: lock names: %w", err)
	}

	matches, err := queryNameMatches(ctx, tx, s, access, names)
	if err != nil {
		return skills.ImportChoiceResult{}, err
	}
	plan := importPlan{targets: make([]*nameMatchRow, len(in.Packages)), colliding: make([]bool, len(in.Packages))}
	for _, m := range matches {
		plan.colliding[m.index] = true
	}

	switch in.Mode {
	case skills.OnConflictAsk:
		if anyTrue(plan.colliding) {
			return skills.ImportChoiceResult{}, r.conflict(ctx, tx, s, access, in, names, skills.CodeSkillNameExists, nameExistsMessage(names, plan.colliding))
		}
	case skills.OnConflictReplace:
		// Resolve, lock what will be written, resolve again: the second pass
		// reads rows nobody can change now, so a rename or an edit that raced
		// the first read is seen here.
		for pass := 0; pass < 2; pass++ {
			var planErr error
			plan, planErr = planReplace(in, matches, len(in.Packages))
			var conflict *skills.ImportConflictError
			if errors.As(planErr, &conflict) {
				return skills.ImportChoiceResult{}, r.conflict(ctx, tx, s, access, in, names, conflict.Code, conflict.Message)
			}
			if planErr != nil {
				return skills.ImportChoiceResult{}, planErr
			}
			if pass == 0 {
				if err := lockReplaceTargets(ctx, tx, s, plan); err != nil {
					return skills.ImportChoiceResult{}, err
				}
				if matches, err = queryNameMatches(ctx, tx, s, access, names); err != nil {
					return skills.ImportChoiceResult{}, err
				}
			}
		}
	case skills.OnConflictDuplicate:
		// Names are chosen one skill at a time below, so a later skill sees the
		// rows an earlier one wrote.
	default:
		return skills.ImportChoiceResult{}, apierr.BadRequest(`on_conflict must be "ask", "replace" or "duplicate"`)
	}

	ids := make([]string, len(in.Packages))
	outcomes := make([]skills.ImportOutcome, len(in.Packages))
	for i, pkg := range in.Packages {
		switch {
		case plan.targets[i] != nil:
			saved, err := replaceSkillBaseInTx(ctx, tx, s, projectID, pid, *plan.targets[i], pkg)
			if err != nil {
				return skills.ImportChoiceResult{}, err
			}
			ids[i] = plan.targets[i].idString()
			outcomes[i] = skills.ImportOutcome{SkillID: ids[i], Name: plan.targets[i].name, Outcome: skills.OutcomeReplaced, SavedVersionName: saved}
		default:
			outcome := skills.OutcomeCreated
			if in.Mode == skills.OnConflictDuplicate && plan.colliding[i] {
				name, err := freeDuplicateName(ctx, tx, s, pkg.Name)
				if err != nil {
					return skills.ImportChoiceResult{}, err
				}
				pkg.Name = name
				outcome = skills.OutcomeDuplicated
			}
			id, err := insertImportedSkillInTx(ctx, tx, s, ownerID.ID(), pid, authorID, pkg)
			if err != nil {
				return skills.ImportChoiceResult{}, err
			}
			ids[i] = id
			outcomes[i] = skills.ImportOutcome{SkillID: id, Name: pkg.Name, Outcome: outcome}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return skills.ImportChoiceResult{}, fmt.Errorf("skills: import: commit: %w", err)
	}

	result := skills.ImportChoiceResult{Skills: make([]skills.Skill, 0, len(ids)), Outcomes: outcomes}
	for i, id := range ids {
		sk, err := r.Get(ctx, projectID, id)
		if err != nil {
			return skills.ImportChoiceResult{}, err
		}
		sk.UnusedFrontmatterKeys = in.Packages[i].UnusedKeys
		result.Skills = append(result.Skills, sk)
		outcomes[i].Name = sk.Name
	}
	return result, nil
}

func skillNamesAdvisoryKeys(pid objectids.ProjectID) (int32, int32) {
	return skillNamesLockNamespace ^ int32(binary.BigEndian.Uint32(pid[0:4])), int32(binary.BigEndian.Uint32(pid[4:8]))
}

func anyTrue(flags []bool) bool {
	for _, f := range flags {
		if f {
			return true
		}
	}
	return false
}

func nameExistsMessage(names []string, colliding []bool) string {
	for i, c := range colliding {
		if c {
			return fmt.Sprintf("A skill named %q already exists", strings.TrimSpace(names[i]))
		}
	}
	return "A skill of this name already exists"
}

// conflict builds the 409 of an import that is not written: the fresh matches
// of every name that collides, and the duplicate name each would take. It reads
// inside the transaction, which the caller then rolls back.
func (r *SkillsRepo) conflict(
	ctx context.Context, tx pgx.Tx, s string, access foldervisibility.Access, in skills.ImportChoice, names []string,
	code, message string,
) error {
	fresh, err := queryNameMatches(ctx, tx, s, access, names)
	if err != nil {
		return err
	}
	conflict := &skills.ImportConflictError{Code: code, Message: message, Matches: []skills.NameMatch{}}
	suggested := map[int]bool{}
	for _, m := range fresh {
		conflict.Matches = append(conflict.Matches, m.toMatch(in.CanUpdate))
		if suggested[m.index] {
			continue
		}
		suggested[m.index] = true
		name, err := freeDuplicateName(ctx, tx, s, m.checked)
		if err != nil {
			return err
		}
		conflict.SuggestedNames = append(conflict.SuggestedNames, skills.SuggestedName{Name: m.checked, SuggestedName: name})
	}
	return conflict
}

// planReplace decides which skill each colliding package replaces, or the
// conflict that says it cannot be decided. A package without a collision is
// created. One choice covers every colliding package: the one the target_id
// names, and any other that has exactly one match.
func planReplace(in skills.ImportChoice, matches []nameMatchRow, n int) (importPlan, error) {
	plan := importPlan{targets: make([]*nameMatchRow, n), colliding: make([]bool, n)}
	byPackage := make([][]nameMatchRow, n)
	for _, m := range matches {
		byPackage[m.index] = append(byPackage[m.index], m)
		plan.colliding[m.index] = true
	}
	changed := func(message string) (importPlan, error) {
		return plan, &skills.ImportConflictError{Code: skills.CodeSkillTargetChanged, Message: message}
	}

	// Two skills of the archive that meet the same skill cannot be told apart.
	owner := map[objectids.SkillID]int{}
	for i, ms := range byPackage {
		for _, m := range ms {
			if prev, ok := owner[m.id]; ok && prev != i {
				return plan, &skills.ImportConflictError{
					Code:    skills.CodeSkillReplaceAmbiguous,
					Message: "The archive holds several skills of one name, so Replace cannot tell which one is meant",
				}
			}
			owner[m.id] = i
		}
	}

	found := false
	for i, ms := range byPackage {
		if len(ms) == 0 {
			continue
		}
		var chosen *nameMatchRow
		for k := range ms {
			if ms[k].idString() == in.TargetID {
				chosen = &ms[k]
				found = true
			}
		}
		if chosen == nil {
			if len(ms) != 1 {
				return plan, &skills.ImportConflictError{
					Code:    skills.CodeSkillReplaceAmbiguous,
					Message: fmt.Sprintf("Several skills are named %q, so Replace cannot tell which one is meant", strings.TrimSpace(ms[0].checked)),
				}
			}
			chosen = &ms[0]
		}
		plan.targets[i] = chosen
	}
	if !found {
		return changed("The skill chosen to be replaced is gone, was renamed or is not visible any more")
	}
	for _, target := range plan.targets {
		if target == nil {
			continue
		}
		// Every skill the import overwrites is held to the state the person
		// saw of it: the target to expected_base, the others of a plugin
		// archive to expected_bases. A skill without a state is refused, and
		// nothing is written.
		expected := in.ExpectedBases[target.idString()]
		if target.idString() == in.TargetID {
			expected = in.ExpectedBase
		}
		if expected == "" {
			return plan, apierr.BadRequest(fmt.Sprintf("expected_base is required for every skill replaced: %q (id %s) has none", target.name, target.idString()))
		}
		if target.state != expected {
			return changed("The skill chosen to be replaced has changed since it was checked")
		}
		if !target.baseDraft() {
			return plan, &skills.ImportConflictError{
				Code:    skills.CodeSkillBaseNotDraft,
				Message: fmt.Sprintf("The base version of %q is not a draft, so it cannot be replaced", target.name),
			}
		}
	}
	return plan, nil
}

// lockReplaceTargets locks the skill rows and their base versions the plan
// writes, in id order so two imports cannot wait on each other.
func lockReplaceTargets(ctx context.Context, tx pgx.Tx, s string, plan importPlan) error {
	ids := make([]objectids.SkillID, 0, len(plan.targets))
	for _, t := range plan.targets {
		if t != nil {
			ids = append(ids, t.id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	slices.SortFunc(ids, objectids.SkillID.Compare)
	if _, err := tx.Exec(ctx, fmt.Sprintf(`SELECT 1 FROM %s.skills WHERE id = ANY($1::uuid[]) ORDER BY id FOR UPDATE`, s), ids); err != nil {
		return fmt.Errorf("skills: import: lock skills: %w", err)
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`SELECT 1 FROM %s.skill_versions WHERE skill_id = ANY($1::uuid[]) AND name = 'base' ORDER BY id FOR UPDATE`, s), ids); err != nil {
		return fmt.Errorf("skills: import: lock base versions: %w", err)
	}
	return nil
}

// replaceSkillBaseInTx overwrites the base of the skill with the import, after
// it saved the old base as the named version before-import-YYYYMMDD-HHMMSS
// (UTC) that holds the old text, tags, frontmatter, run settings, files and
// the old name and description. It answers the name of that version. The skill
// keeps its id, its stored name, its icon and its authorship, and the project's
// trust is NOT recorded: trust follows the hash of the text, so text nobody
// reviewed is untrusted until a person trusts it.
func replaceSkillBaseInTx(
	ctx context.Context, tx pgx.Tx, s, projectID string, pid objectids.ProjectID, target nameMatchRow, pkg skills.SkillPackageImport,
) (string, error) {
	skillID := target.idString()
	var (
		baseID      objectids.SkillVersionID
		baseAuthor  objectids.UserID
		instruction string
		manifest    string
		baseMeta    map[string]any
		baseFM      map[string]any
		baseRS      map[string]any
	)
	err := tx.QueryRow(ctx, fmt.Sprintf(`
		SELECT id, author_id, COALESCE(instructions, ''), COALESCE(manifest_sha256, ''), meta, frontmatter_json, run_settings
		FROM %s.skill_versions WHERE skill_id = $1 AND name = 'base' FOR UPDATE`, s), target.id).
		Scan(&baseID, &baseAuthor, &instruction, &manifest, &baseMeta, &baseFM, &baseRS)
	if err != nil {
		return "", fmt.Errorf("skills: replace: read base: %w", err)
	}

	savedName, err := freeSnapshotName(ctx, tx, s, target.id, time.Now().UTC())
	if err != nil {
		return "", err
	}
	snapshotMeta := map[string]any{
		skills.VersionMetaSkillName:        target.name,
		skills.VersionMetaSkillDescription: target.description,
	}
	if icon, ok := baseMeta["icon_meta"]; ok {
		snapshotMeta["icon_meta"] = icon
	}
	metaJSON, err := marshalNullableJSONB(snapshotMeta)
	if err != nil {
		return "", apierr.BadRequest("invalid version metadata")
	}
	fmJSON, err := marshalNullableJSONB(baseFM)
	if err != nil {
		return "", apierr.BadRequest("invalid frontmatter_json")
	}
	rsJSON, err := marshalNullableJSONB(baseRS)
	if err != nil {
		return "", apierr.BadRequest("invalid run_settings")
	}
	var manifestArg any
	if strings.TrimSpace(manifest) != "" {
		manifestArg = strings.TrimSpace(manifest)
	}
	var snapshotID objectids.SkillVersionID
	if err := tx.QueryRow(ctx, fmt.Sprintf(`
		INSERT INTO %s.skill_versions (skill_id, name, instructions, author_id, parent_version_id, meta, manifest_sha256, frontmatter_json, run_settings, created_at)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7, $8::jsonb, $9::jsonb, now() AT TIME ZONE 'UTC')
		RETURNING id`, s), target.id, savedName, instruction, baseAuthor, baseID, metaJSON, manifestArg, fmJSON, rsJSON).Scan(&snapshotID); err != nil {
		return "", fmt.Errorf("skills: replace: save old base: %w", err)
	}
	oldTags, err := sourceVersionTags(ctx, tx, s, baseID)
	if err != nil {
		return "", err
	}
	if _, err := replaceVersionTags(ctx, tx, s, snapshotID, oldTags); err != nil {
		return "", err
	}
	// The copy counts its blobs before the base lets go of them, so a blob the
	// new text keeps is never at zero.
	if err := copyVersionFilesInTx(ctx, tx, s, projectID, skillID, baseID, snapshotID); err != nil {
		return "", err
	}

	// Explicit empty values: the file's own settings replace the old ones, and
	// a file with none leaves none (COALESCE would keep the old).
	newFM, newRS := pkg.Frontmatter, pkg.RunSettings
	if newFM == nil {
		newFM = map[string]any{}
	}
	if newRS == nil {
		newRS = map[string]any{}
	}
	newFMJSON, err := marshalNullableJSONB(newFM)
	if err != nil {
		return "", apierr.BadRequest("invalid frontmatter_json")
	}
	newRSJSON, err := marshalNullableJSONB(newRS)
	if err != nil {
		return "", apierr.BadRequest("invalid run_settings")
	}
	var newManifest any
	if pkg.ManifestSHA256 != "" {
		newManifest = pkg.ManifestSHA256
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		UPDATE %s.skill_versions
		SET instructions = $1, manifest_sha256 = $2, frontmatter_json = $3::jsonb, run_settings = $4::jsonb, parent_version_id = NULL
		WHERE id = $5`, s), pkg.Instructions, newManifest, newFMJSON, newRSJSON, baseID); err != nil {
		return "", fmt.Errorf("skills: replace: write base: %w", err)
	}
	if _, err := replaceVersionTags(ctx, tx, s, baseID, pkg.Tags); err != nil {
		return "", err
	}
	if err := releaseVersionFilesInTx(ctx, tx, s, projectID, baseID.String()); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s.skill_version_files WHERE skill_version_id = $1`, s), baseID); err != nil {
		return "", fmt.Errorf("skills: replace: clear base files: %w", err)
	}
	if err := insertVersionFilesInTx(ctx, tx, s, pid, baseID.String(), pkg.Files); err != nil {
		return "", err
	}
	// Trust follows the hash of the instructions alone, so a replace that keeps
	// the text and swaps the package files (scripts, references) would leave
	// the old trust valid for files nobody reviewed. Changed files end it.
	if strings.TrimSpace(manifest) != pkg.ManifestSHA256 {
		if err := revokeSkillTrustInTx(ctx, tx, s, target.id); err != nil {
			return "", err
		}
	}
	// The description is the file's. The stored name stays: the match was
	// lower(trim(name)), so the names differ only in case or spaces.
	if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s.skills SET description = $1 WHERE id = $2`, s), pkg.Description, target.id); err != nil {
		return "", fmt.Errorf("skills: replace: write skill: %w", err)
	}
	return savedName, nil
}

// freeSnapshotName picks the name of the version that holds the old base:
// before-import-YYYYMMDD-HHMMSS, with -2, -3, ... when the skill already holds
// one of that second. It SELECTs under the skill lock; a unique violation
// would abort the whole transaction, so retrying on 23505 cannot work.
func freeSnapshotName(ctx context.Context, tx pgx.Tx, s string, skillID objectids.SkillID, at time.Time) (string, error) {
	stem := "before-import-" + at.Format("20060102-150405")
	for n := 1; n < 1000; n++ {
		name := stem
		if n > 1 {
			name = stem + "-" + strconv.Itoa(n)
		}
		var taken bool
		if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT EXISTS (SELECT 1 FROM %s.skill_versions WHERE skill_id = $1 AND name = $2)`, s), skillID, name).Scan(&taken); err != nil {
			return "", fmt.Errorf("skills: replace: version name: %w", err)
		}
		if !taken {
			return name, nil
		}
	}
	return "", apierr.Conflict("no free name for the version that saves the old skill")
}

// restoreSkillNameInTx puts back the name and description a version carries in
// its meta (a version saved by a replace). A version without those keys leaves
// the skill as it is.
func restoreSkillNameInTx(ctx context.Context, tx pgx.Tx, s, skillID string, versionMeta map[string]any) error {
	name, hasName := versionMeta[skills.VersionMetaSkillName].(string)
	description, hasDescription := versionMeta[skills.VersionMetaSkillDescription].(string)
	if hasName && strings.TrimSpace(name) == "" {
		hasName = false
	}
	if !hasName && !hasDescription {
		return nil
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		UPDATE %s.skills
		SET name = CASE WHEN $2::boolean THEN $1::text ELSE name END,
			description = CASE WHEN $4::boolean THEN $3::text ELSE description END
		WHERE id = $5::uuid`, s), name, hasName, description, hasDescription, skillID); err != nil {
		return fmt.Errorf("skills: restore name: %w", err)
	}
	return nil
}

// revokeSkillTrustInTx ends the project's active trust in a skill, so the next
// reader of its text sees it as untrusted until a person trusts it again. A
// schema without the table (a fixture that builds its own tenant schema) is
// left alone.
func revokeSkillTrustInTx(ctx context.Context, tx pgx.Tx, s string, skillID objectids.SkillID) error {
	var present bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, s+".skill_trust").Scan(&present); err != nil {
		return fmt.Errorf("skills: replace: probe trust: %w", err)
	}
	if !present {
		return nil
	}
	var revokedBy any
	if user, ok := auth.UserFromContext(ctx); ok {
		if id, ok := user.OwningUserID(); ok {
			revokedBy = id
		}
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(
		`UPDATE %s.skill_trust SET revoked_at = now(), revoked_by = $2 WHERE skill_id = $1 AND revoked_at IS NULL`, s), skillID, revokedBy); err != nil {
		return fmt.Errorf("skills: replace: revoke trust: %w", err)
	}
	return nil
}
