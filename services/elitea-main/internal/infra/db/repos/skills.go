package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/entityfolders"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/skills"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/foldervisibility"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/skilllimit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/marketplace"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

type SkillsRepo struct {
	pool  *pgxpool.Pool
	store storage.ObjectStore
}

// skillArgs refuses an identifier in an address that is not a GUID the way an
// unknown GUID is refused: not found. The ids come from the path as text, and
// a number, upper case or the nil GUID would otherwise reach the statement as
// "invalid input syntax for type uuid" and answer 500.
func skillArgs(skillID, versionID string) error {
	if _, ok := objectids.Param[objectids.SkillID](skillID); !ok {
		return apierr.NotFound("skill not found")
	}
	if versionID != "" {
		if _, ok := objectids.Param[objectids.SkillVersionID](versionID); !ok {
			return apierr.NotFound("skill version not found")
		}
	}
	return nil
}

func NewSkillsRepo(pool *pgxpool.Pool) *SkillsRepo {
	return &SkillsRepo{pool: pool}
}

// WithObjectStore attaches the object store used to persist skill package
// file blobs under <project>/skill-files/<sha256>.
func (r *SkillsRepo) WithObjectStore(store storage.ObjectStore) *SkillsRepo {
	r.store = store
	return r
}

// skillsListColumns is the SELECT list shared by List/Get: skill fields plus
// the base version and its aggregated tag names. sv is a LEFT JOIN so a
// skill created before this join existed (or with no base version yet)
// still returns a row, just with a NULL version id and empty tags.
const skillsSelectColumns = `
	sk.id::text, sk.name, COALESCE(sk.description, ''), sk.owner_id, sk.created_at,
	sv.id, COALESCE(sv.instructions, ''), sv.meta, sv.frontmatter_json,
	COALESCE(array_agg(t.name ORDER BY t.name) FILTER (WHERE t.name IS NOT NULL), '{}')`

func skillsFromJoin(s string) string {
	return fmt.Sprintf(`FROM %s.skills sk
		LEFT JOIN %s.skill_versions sv ON sv.skill_id = sk.id AND sv.name = 'base'
		LEFT JOIN %s.skill_version_tag_association svta ON svta.version_id = sv.id
		LEFT JOIN %s.tags t ON t.id = svta.tag_id`, s, s, s, s)
}

func scanSkillRow(row pgx.Row, projectID string) (skills.Skill, error) {
	var sk skills.Skill
	var ownerID objectids.ProjectID
	var versionID *objectids.SkillVersionID
	var instructions string
	var meta map[string]any
	var frontmatter []byte
	var tags []string
	if err := row.Scan(&sk.ID, &sk.Name, &sk.Description, &ownerID, &sk.CreatedAt, &versionID, &instructions, &meta, &frontmatter, &tags); err != nil {
		return skills.Skill{}, err
	}
	sk.ProjectID = projectID
	// The base version's frontmatter decides whether the chat menus offer the
	// skill and what hint they show (issue 3895). No base version, or no
	// frontmatter, reads as invocable with no hint.
	sk.ApplyInvocation(skills.InvocationFromFrontmatterJSON(frontmatter))
	sk.Type = "skill"
	sk.Instructions = instructions
	sk.Tags = tags
	if versionID != nil {
		// meta carries icon_meta. An empty map is omitted rather than sent as
		// `{}`, so a skill with no icon reads the same as it did before the
		// column was projected.
		if len(meta) == 0 {
			meta = nil
		}
		v := skills.SkillVersion{ID: (*versionID).String(), Name: "base", Instructions: instructions, Tags: tags, Meta: meta}
		sk.Versions = []skills.SkillVersion{v}
		sk.VersionDetails = &v
	}
	return sk, nil
}

// List returns one row per skill and carries ONLY the base version in it:
// `versions` is `[base]` and `version_details` is the base, whatever other
// versions the skill has. That is the contract of the list (#4830), not a gap.
// The web list, the Pi extension's listSkills and the chat menus read the base
// from the row, and a list of every version would need a query per row or the
// instructions of every version in one page. The skill's other versions come
// from Get (getSkillWithVersions), which returns them all.
func (r *SkillsRepo) List(ctx context.Context, projectID string, params skills.ListParams) (skills.ListResponse, error) {
	s, err := tenantSchema(projectID)
	if err != nil {
		return skills.ListResponse{}, err
	}
	limit, offset, err := params.Window()
	if err != nil {
		return skills.ListResponse{}, err
	}
	var args []any
	var predicates []string
	bind := func(value any) string { args = append(args, value); return fmt.Sprintf("$%d", len(args)) }
	if params.Query != "" {
		p := bind("%" + params.Query + "%")
		predicates = append(predicates, "(sk.name ILIKE "+p+" OR sk.description ILIKE "+p+")")
	}
	if len(params.IDs) > 0 {
		predicates = append(predicates, "sk.id = ANY("+bind(params.IDs)+"::uuid[])")
	}
	if params.AuthorID.Valid() {
		predicates = append(predicates, fmt.Sprintf("EXISTS (SELECT 1 FROM %s.skill_versions filtered WHERE filtered.skill_id=sk.id AND filtered.author_id=%s)", s, bind(params.AuthorID)))
	}
	if len(params.Statuses) > 0 {
		predicates = append(predicates, fmt.Sprintf("EXISTS (SELECT 1 FROM %s.skill_versions filtered WHERE filtered.skill_id=sk.id AND filtered.status::text=ANY(%s::text[]))", s, bind(params.Statuses)))
	}
	if len(params.TagIDs) > 0 {
		unique := make([]objectids.ObjectID, 0, len(params.TagIDs))
		seen := map[objectids.ObjectID]bool{}
		for _, id := range params.TagIDs {
			if !seen[id] {
				seen[id] = true
				unique = append(unique, id)
			}
		}
		predicates = append(predicates, fmt.Sprintf("(SELECT COUNT(DISTINCT linked.tag_id) FROM %s.skill_versions filtered JOIN %s.skill_version_tag_association linked ON linked.version_id=filtered.id WHERE filtered.skill_id=sk.id AND linked.tag_id=ANY(%s::uuid[]))=%s", s, s, bind(unique), bind(len(unique))))
	}
	access, err := foldervisibility.Resolve(ctx, r.pool, s)
	if err != nil {
		return skills.ListResponse{}, fmt.Errorf("skills: list visibility: %w", err)
	}
	if access.FolderRestrictions {
		predicates = append(predicates, foldervisibility.ExclusionSQL(s, "sk.id", bind([]string{"skill"}), bind(access.ActorID)))
	}
	where := ""
	if len(predicates) > 0 {
		where = " WHERE " + strings.Join(predicates, " AND ")
	}

	countQ := fmt.Sprintf(`SELECT COUNT(*) FROM %s.skills sk`, s) + where
	var total int
	if err := r.pool.QueryRow(ctx, countQ, args...).Scan(&total); err != nil {
		return skills.ListResponse{}, fmt.Errorf("skills: list: %w", err)
	}

	sortColumn := "sk.created_at"
	switch params.SortBy {
	case "name":
		sortColumn = "sk.name"
	}
	sortDir := "DESC"
	if strings.EqualFold(params.SortOrder, "asc") {
		sortDir = "ASC"
	}

	// The caller's pinned skills come first, whatever the sort, as the agents
	// and pipelines lists do (#3916, #3793). The two binds follow the filter
	// binds and are not part of the count query, which does not order.
	selectArgs := append([]any{}, args...)
	selectArgs = append(selectArgs, []string{string(entityfolders.KindSkill)}, access.ActorID)
	pinnedFirst := PinnedFirstSQL(s, "sk.id", fmt.Sprintf("$%d", len(selectArgs)-1), fmt.Sprintf("$%d", len(selectArgs)))
	limitIdx := len(selectArgs) + 1
	offsetIdx := len(selectArgs) + 2

	q := fmt.Sprintf(`SELECT %s %s`, skillsSelectColumns, skillsFromJoin(s)) + where +
		fmt.Sprintf(` GROUP BY sk.id, sv.id ORDER BY %s DESC, %s %s, sk.id ASC LIMIT $%d OFFSET $%d`, pinnedFirst, sortColumn, sortDir, limitIdx, offsetIdx)

	selectArgs = append(selectArgs, limit, offset)
	rows, err := r.pool.Query(ctx, q, selectArgs...)
	if err != nil {
		return skills.ListResponse{}, fmt.Errorf("skills: list: %w", err)
	}
	defer rows.Close()

	var items []skills.Skill
	for rows.Next() {
		sk, err := scanSkillRow(rows, projectID)
		if err != nil {
			return skills.ListResponse{}, fmt.Errorf("skills: list row: %w", err)
		}
		items = append(items, sk)
	}
	if err := rows.Err(); err != nil {
		return skills.ListResponse{}, fmt.Errorf("skills: list rows: %w", err)
	}
	if items == nil {
		items = []skills.Skill{}
	}
	ids := make([]objectids.SkillID, 0, len(items))
	for _, item := range items {
		if id, ok := objectids.Param[objectids.SkillID](item.ID); ok {
			ids = append(ids, id)
		}
	}
	states, err := skillTrustStates(ctx, r.pool, s, projectID, ids)
	if err != nil {
		return skills.ListResponse{}, err
	}
	withTrust(items, states)

	totalPages := total / limit
	if total%limit > 0 {
		totalPages++
	}

	return skills.ListResponse{
		Items:      items,
		Total:      total,
		Page:       params.Page,
		PageSize:   params.PageSize,
		TotalPages: totalPages,
	}, nil
}

// NOTE(#395): `func (r *SkillsRepo) ListForApplicationVersion` stood here. It
// read entity_skill_mapping for one agent version and served
// GET /elitea_core/application_skills/{mode}/{projectID}/{appVersionID}, the
// PROTOTYPE fallback that #395 deleted.
//
// internal/api/v2/applicationskills owns that read now. Its repository runs
// the same join through a transaction-local tenant search_path and is covered
// by TestCurrentApplicationSkillsRoutePostgresContractAndTenantIsolation, so
// the version-scoping guarantee #367 asked for is still measured — on the
// route that answers.

// AttachSkill writes one entity_skill_mapping row.
//
// THE TRANSACTION DECISION. Every guard below is a read whose answer the INSERT
// depends on, so the guards and the INSERT run in ONE transaction. Outside one
// they are all time-of-check-to-time-of-use: a publish that lands between the
// status read and the INSERT attaches a skill to a published version, which is
// the state the guard exists to refuse, and `entity_skill_mapping.entity_version_id`
// carries no foreign key, so nothing at the database level catches it after the
// fact. The legacy runtime makes the same choice — `_skill_session` owns one
// session and one commit per attach
// (legacy/plugins/elitea_core/utils/skill_utils.py:169-188).
//
// This is the opposite call from #414, and for a reason that is visible here.
// There the copy sat inside `embedSubAgentsRecursive`, a loop that continues
// past a failed sub-agent on purpose; one aborted statement inside a shared
// transaction would raise 25P02 on every later statement and take the sibling
// sub-agents with it. This function has no loop, no sibling and no
// partial-success channel. It performs one attach. All-or-nothing is the only
// state a caller can act on.
//
// The order of the guards is the legacy order, not a tidier one
// (skill_utils.py:1190-1233). The limit runs before the skill lookup, so a full
// agent version with a bad skill id answers 400 and not 404. Reordering would
// change the answer to a request the old app can send.
func (r *SkillsRepo) AttachSkill(
	ctx context.Context,
	projectID, skillID string,
	relation skills.SkillRelation,
) (skills.SkillAttachment, error) {
	// Ids that are not GUIDs name no row: the answer is the one for a GUID that
	// no row has, never an invalid-uuid error from the statement.
	attachedSkill, okSkill := objectids.Param[objectids.SkillID](skillID)
	if !okSkill {
		return skills.SkillAttachment{}, apierr.NotFound(fmt.Sprintf("Skill with id %s not found", skillID))
	}
	if _, ok := objectids.Param[objectids.ApplicationVersionID](relation.EntityVersionID); !ok {
		return skills.SkillAttachment{}, apierr.NotFound(fmt.Sprintf("Agent version %s not found", relation.EntityVersionID))
	}
	attachedVersion, okVersion := objectids.Param[objectids.SkillVersionID](relation.SkillVersionID)
	if !okVersion {
		return skills.SkillAttachment{}, apierr.NotFound(fmt.Sprintf(
			"Skill version with id %s not found for skill %s", relation.SkillVersionID, skillID))
	}
	s, err := tenantSchema(projectID)
	if err != nil {
		return skills.SkillAttachment{}, err
	}

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return skills.SkillAttachment{}, fmt.Errorf("skills: attach: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := guardEntityVersion(ctx, tx, s, relation, true); err != nil {
		return skills.SkillAttachment{}, err
	}

	attached, err := skilllimit.CheckRoom(ctx, tx, s, relation.EntityVersionID, relation.EntityType)
	if err != nil && !errors.Is(err, skilllimit.ErrLimitReached) {
		return skills.SkillAttachment{}, fmt.Errorf("skills: attach: %w", err)
	}
	if errors.Is(err, skilllimit.ErrLimitReached) {
		return skills.SkillAttachment{}, apierr.BadRequest(fmt.Sprintf(
			"Agent version %s already has %d skills attached. Maximum allowed is %d.",
			relation.EntityVersionID, attached, skills.MaxSkillsPerEntityVersion))
	}

	var skillName string
	err = tx.QueryRow(ctx, fmt.Sprintf(`SELECT name FROM %s.skills WHERE id = $1`, s),
		skillID).Scan(&skillName)
	if errors.Is(err, pgx.ErrNoRows) {
		return skills.SkillAttachment{}, apierr.NotFound(fmt.Sprintf("Skill with id %s not found", skillID))
	}
	if err != nil {
		return skills.SkillAttachment{}, fmt.Errorf("skills: attach: read skill: %w", err)
	}

	// The skill version must belong to THIS skill. The foreign key only says
	// the version exists; it does not say whose it is. Without the skill_id
	// predicate an attach could bind skill A's name to skill B's instructions,
	// because both readers take the instructions from skill_version_id and the
	// name from skill_id.
	var versionName string
	err = tx.QueryRow(ctx, fmt.Sprintf(`
		SELECT name FROM %s.skill_versions WHERE id = $1 AND skill_id = $2 AND status <> 'embedded'`, s),
		relation.SkillVersionID, skillID).Scan(&versionName)
	if errors.Is(err, pgx.ErrNoRows) {
		return skills.SkillAttachment{}, apierr.NotFound(fmt.Sprintf(
			"Skill version with id %s not found for skill %s", relation.SkillVersionID, skillID))
	}
	if err != nil {
		return skills.SkillAttachment{}, fmt.Errorf("skills: attach: read skill version: %w", err)
	}

	// A duplicate attach is a 409, NOT an upsert and NOT a silent no-op.
	//
	// The legacy runtime checks first and raises SkillAlreadyAttachedError
	// (skill_utils.py:1212-1218), and the old app depends on the refusal: its
	// version selector changes a skill's version by detaching and re-attaching,
	// with the comment "Backend errors on duplicate attach"
	// (apps/elitea-ui/src/[fsd]/features/skill/ui/SkillVersionSelector.jsx:54-65).
	// An ON CONFLICT DO UPDATE would make that first detach look pointless and
	// change a documented status code. The unique constraint stays as the
	// backstop for the rare race between this read and the INSERT.
	var existing int
	err = tx.QueryRow(ctx, fmt.Sprintf(`
		SELECT 1 FROM %s.entity_skill_mapping
		WHERE entity_version_id = $1 AND entity_type = $2 AND skill_id = $3`, s),
		relation.EntityVersionID, relation.EntityType, skillID).Scan(&existing)
	if err == nil {
		return skills.SkillAttachment{}, apierr.Conflict(fmt.Sprintf(
			"Skill %s is already attached to agent version %s", skillID, relation.EntityVersionID))
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return skills.SkillAttachment{}, fmt.Errorf("skills: attach: read mapping: %w", err)
	}

	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		INSERT INTO %s.entity_skill_mapping (entity_version_id, entity_type, skill_id, skill_version_id, created_at)
		VALUES ($1, $2, $3, $4, now() AT TIME ZONE 'UTC')`, s),
		relation.EntityVersionID, relation.EntityType, skillID, relation.SkillVersionID); err != nil {
		return skills.SkillAttachment{}, fmt.Errorf("skills: attach: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return skills.SkillAttachment{}, fmt.Errorf("skills: attach: commit: %w", err)
	}

	return skills.SkillAttachment{
		SkillID:        attachedSkill,
		SkillVersionID: attachedVersion,
		SkillName:      skillName,
		VersionName:    versionName,
	}, nil
}

// DetachSkill removes one entity_skill_mapping row.
//
// It runs in a transaction for the same reason AttachSkill does: the
// published-version guard is a read the DELETE depends on.
//
// A detach that matches no row is a 404, not a silent success. The legacy
// runtime raises SkillNotAttachedError (skill_utils.py:1257-1258), and the old
// app reads the outcome: its version selector only re-attaches when the detach
// reports success, so a false success would drop the skill and report a version
// change that did not happen.
func (r *SkillsRepo) DetachSkill(
	ctx context.Context,
	projectID, skillID string,
	relation skills.SkillRelation,
) error {
	if _, ok := objectids.Param[objectids.SkillID](skillID); !ok {
		return apierr.NotFound(fmt.Sprintf("Skill %s is not attached to agent version %s", skillID, relation.EntityVersionID))
	}
	if _, ok := objectids.Param[objectids.ApplicationVersionID](relation.EntityVersionID); !ok {
		return apierr.NotFound(fmt.Sprintf("Skill %s is not attached to agent version %s", skillID, relation.EntityVersionID))
	}
	s, err := tenantSchema(projectID)
	if err != nil {
		return err
	}

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("skills: detach: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := guardEntityVersion(ctx, tx, s, relation, false); err != nil {
		return err
	}

	tag, err := tx.Exec(ctx, fmt.Sprintf(`
		DELETE FROM %s.entity_skill_mapping
		WHERE entity_version_id = $1 AND entity_type = $2 AND skill_id = $3`, s),
		relation.EntityVersionID, relation.EntityType, skillID)
	if err != nil {
		return fmt.Errorf("skills: detach: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return apierr.NotFound(fmt.Sprintf(
			"Skill %s is not attached to agent version %s", skillID, relation.EntityVersionID))
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("skills: detach: commit: %w", err)
	}
	return nil
}

// guardEntityVersion refuses a change to a version that must not change.
//
// A published or an embedded version is frozen: the publish path copies its
// skill rows into the public catalog (#405) and into every embedded sub-agent
// (#414), so a later attach or detach on the source would leave the two copies
// disagreeing with no way to tell which one a consumer holds. The legacy
// runtime raises AgentVersionNotUpdatableError on both directions, at 409
// (legacy/plugins/elitea_core/utils/skill_utils.py:1179-1183 and 1245-1249).
//
// `requireVersion` is true for attach only, and this is a deliberate departure
// from the legacy runtime, which writes `if agent_version and ...`, so an
// unknown version id falls through and the attach answers 201 over a row that
// no read can ever reach: `entity_version_id` has no foreign key, so the row is
// an orphan that nothing cleans up. Attach therefore refuses an unknown
// version. Detach keeps the legacy fall-through, because removing an orphan
// left by an earlier write is the one case where an absent version is still a
// valid request.
func guardEntityVersion(
	ctx context.Context,
	tx pgx.Tx,
	schema string,
	relation skills.SkillRelation,
	requireVersion bool,
) error {
	var status string
	err := tx.QueryRow(ctx, fmt.Sprintf(
		`SELECT COALESCE(status, '') FROM %s.application_versions WHERE id = $1`, schema),
		relation.EntityVersionID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		if requireVersion {
			return apierr.NotFound(fmt.Sprintf(
				"Agent version %s not found", relation.EntityVersionID))
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("skills: read agent version: %w", err)
	}
	if status == "published" || status == "embedded" {
		return apierr.Conflict(fmt.Sprintf(
			"Agent version %s is %s and can not be updated", relation.EntityVersionID, status))
	}
	// An agent installed from the Marketplace keeps the skills its snapshot
	// holds (ADR-0051 decision 3).
	if marketplace.IsInstalledVersion(ctx, tx, schema, relation.EntityVersionID) {
		return apierr.Conflict(marketplace.ReadOnlyMessage)
	}
	return nil
}

// Get returns every version and selects the configured default, then base.
// Folder visibility applies before any instruction content is read.
func (r *SkillsRepo) Get(ctx context.Context, projectID, skillID string) (skills.Skill, error) {
	if err := skillArgs(skillID, ""); err != nil {
		return skills.Skill{}, err
	}
	return r.getSkillWithVersions(ctx, projectID, skillID, "")
}

// GetVersion returns the skill with VersionDetails/Instructions/Tags pointed
// at versionID instead of `base`. NotFound when versionID does not belong to
// skillID — getSkillWithVersions itself falls back to `base` on a miss
// (the shape every OTHER caller of it wants), so this is the one caller that
// has to notice the miss and turn it into an error.
func (r *SkillsRepo) GetVersion(ctx context.Context, projectID, skillID, versionID string) (skills.Skill, error) {
	if err := skillArgs(skillID, versionID); err != nil {
		return skills.Skill{}, err
	}
	sk, err := r.getSkillWithVersions(ctx, projectID, skillID, versionID)
	if err != nil {
		return skills.Skill{}, err
	}
	if sk.VersionDetails == nil || sk.VersionDetails.ID != versionID {
		return skills.Skill{}, apierr.NotFound(fmt.Sprintf("skill version %s not found for skill %s", versionID, skillID))
	}
	return sk, nil
}

// getSkillWithVersions selects an explicit version or the configured default.
// An invalid default falls back to base. GetVersion rejects an explicit miss.
func (r *SkillsRepo) getSkillWithVersions(ctx context.Context, projectID, skillID, selectedVersionID string) (skills.Skill, error) {
	s, err := tenantSchema(projectID)
	if err != nil {
		return skills.Skill{}, err
	}
	access, err := foldervisibility.Resolve(ctx, r.pool, s)
	if err != nil {
		return skills.Skill{}, fmt.Errorf("skills: get visibility: %w", err)
	}
	predicate := ""
	args := []any{skillID}
	if access.FolderRestrictions {
		predicate = " AND " + foldervisibility.ExclusionSQL(s, "sk.id", "$2", "$3")
		args = append(args, []string{"skill"}, access.ActorID)
	}
	var sk skills.Skill
	var meta map[string]any
	err = r.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT sk.id::text, sk.name, COALESCE(sk.description, ''), sk.created_at, sk.meta FROM %s.skills sk WHERE sk.id = $1`, s)+predicate,
		args...).Scan(&sk.ID, &sk.Name, &sk.Description, &sk.CreatedAt, &meta)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return skills.Skill{}, apierr.NotFound("skill not found")
		}
		return skills.Skill{}, fmt.Errorf("skills: get: %w", err)
	}
	sk.ProjectID = projectID
	sk.Type = "skill"
	sk.Meta = meta
	sk.DefaultVersionID = skillDefaultVersionID(meta["default_version_id"])

	rows, err := r.pool.Query(ctx, fmt.Sprintf(`
		SELECT sv.id, sv.name, COALESCE(sv.instructions, ''), sv.meta, sv.status, sv.created_at, sv.parent_version_id,
			COALESCE(array_agg(t.name ORDER BY t.name) FILTER (WHERE t.name IS NOT NULL), '{}'),
			sv.author_id, COALESCE(u.email, ''), COALESCE(u.name, ''),
			COALESCE(sv.manifest_sha256, ''), sv.frontmatter_json, sv.run_settings
		FROM %s.skill_versions sv
		LEFT JOIN %s.skill_version_tag_association svta ON svta.version_id = sv.id
		LEFT JOIN %s.tags t ON t.id = svta.tag_id
		-- #917/ELITEA-3294: the creator, resolved here rather than left as a
		-- bare author_id, the same join applications/handler.go's getVersions
		-- makes for the identical dropdown. auth_core__user is a PUBLIC
		-- table, not a tenant one, so the schema format args stay three.
		LEFT JOIN public.auth_core__user u ON u.id = sv.author_id
		-- #3714: the copies an agent publish froze are not versions of the
		-- skill anyone can open or edit (skill_freeze.go).
		WHERE sv.skill_id = $1 AND sv.status <> 'embedded'
		GROUP BY sv.id, u.email, u.name
		ORDER BY (sv.name = 'base') DESC, sv.created_at ASC, sv.id ASC`, s, s, s), skillID)
	if err != nil {
		return skills.Skill{}, fmt.Errorf("skills: get versions: %w", err)
	}
	defer rows.Close()

	var versions []skills.SkillVersion
	var versionIDs []objectids.SkillVersionID
	for rows.Next() {
		v, err := scanSkillVersionRow(rows)
		if err != nil {
			return skills.Skill{}, fmt.Errorf("skills: scan version: %w", err)
		}
		if id, ok := objectids.Param[objectids.SkillVersionID](v.ID); ok {
			versionIDs = append(versionIDs, id)
		}
		versions = append(versions, v)
	}
	if err := rows.Err(); err != nil {
		return skills.Skill{}, fmt.Errorf("skills: get versions: %w", err)
	}
	if len(versionIDs) > 0 {
		filesByVersion, err := listFilesForVersionIDs(ctx, r.pool, s, versionIDs)
		if err != nil {
			return skills.Skill{}, err
		}
		for i := range versions {
			if id, ok := objectids.Param[objectids.SkillVersionID](versions[i].ID); ok {
				if entries := filesByVersion[id]; len(entries) > 0 {
					versions[i].Files = entries
				}
			}
		}
	}
	sk.Versions = versions

	var defaultVersion *skills.SkillVersion
	for i := range versions {
		if versions[i].ID == sk.DefaultVersionID {
			defaultVersion = &versions[i]
			break
		}
	}
	if defaultVersion == nil {
		for i := range versions {
			if versions[i].Name == "base" {
				defaultVersion = &versions[i]
				break
			}
		}
	}
	sk.DefaultVersionID = ""
	if defaultVersion != nil {
		sk.DefaultVersionID = defaultVersion.ID
		defaultVersion.IsDefault = true
	}
	current := defaultVersion
	if selectedVersionID != "" {
		for i := range versions {
			if versions[i].ID == selectedVersionID {
				current = &versions[i]
				break
			}
		}
	}
	if current != nil {
		sk.Instructions = current.Instructions
		sk.Tags = current.Tags
		picked := *current
		sk.VersionDetails = &picked
	}
	// Issue 3895: the read row says what the projected version's frontmatter
	// says about invoking it from chat, the same as a list row does.
	if current != nil {
		sk.ApplyInvocation(skills.InvocationFromFrontmatter(current.Frontmatter))
	} else {
		sk.ApplyInvocation(skills.InvocationFromFrontmatter(nil))
	}
	if id, ok := objectids.Param[objectids.SkillID](sk.ID); ok {
		states, err := skillTrustStates(ctx, r.pool, s, projectID, []objectids.SkillID{id})
		if err != nil {
			return skills.Skill{}, err
		}
		if state, ok := states[id]; ok {
			sk.Trust = &state
		}
	}
	return sk, nil
}

func scanSkillVersionRow(row pgx.Row) (skills.SkillVersion, error) {
	var v skills.SkillVersion
	var id objectids.SkillVersionID
	var meta map[string]any
	var parentID *objectids.SkillVersionID
	var tags []string
	var authorID *objectids.UserID
	var authorEmail, authorName string
	var manifestSHA256 string
	var frontmatter map[string]any
	var runSettings map[string]any
	if err := row.Scan(&id, &v.Name, &v.Instructions, &meta, &v.Status, &v.CreatedAt, &parentID, &tags,
		&authorID, &authorEmail, &authorName, &manifestSHA256, &frontmatter, &runSettings); err != nil {
		return skills.SkillVersion{}, err
	}
	// Absent, not present-with-nulls, when the row genuinely names no author —
	// the same convention applications/handler.go uses, which keeps "no
	// author" and "an author the join could not resolve" (id present, name and
	// email empty) distinguishable.
	if authorID != nil {
		v.Author = &skills.SkillVersionAuthor{ID: authorID.String(), Email: authorEmail, Name: authorName}
	}
	v.ID = id.String()
	if len(meta) > 0 {
		v.Meta = meta
	}
	if parentID != nil {
		v.ParentVersionID = parentID.String()
	}
	v.Tags = tags
	v.ManifestSHA256 = strings.TrimSpace(manifestSHA256)
	if len(frontmatter) > 0 {
		v.Frontmatter = frontmatter
	}
	if len(runSettings) > 0 {
		v.RunSettings = runSettings
	}
	return v, nil
}

func (r *SkillsRepo) GetByName(ctx context.Context, projectID, name string) (skills.Skill, bool, error) {
	s := schema(projectID)
	var id string
	err := r.pool.QueryRow(ctx, fmt.Sprintf(`SELECT id::text FROM %s.skills WHERE name = $1 ORDER BY created_at, id LIMIT 1`, s), name).Scan(&id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return skills.Skill{}, false, nil
		}
		return skills.Skill{}, false, fmt.Errorf("skills: get by name: %w", err)
	}
	sk, err := r.Get(ctx, projectID, id)
	if err != nil {
		return skills.Skill{}, false, err
	}
	return sk, true, nil
}

func (r *SkillsRepo) Create(ctx context.Context, projectID string, skill skills.Skill) (skills.Skill, error) {
	s := schema(projectID)
	// owner_id is the OWNING PROJECT, not the creating user — see
	// createSkillSQL. A project id that names no schema stops here with a 400
	// rather than reaching a statement built from a fail-closed sentinel.
	ownerID, err := tenantschema.OwnerID(projectID)
	if err != nil {
		return skills.Skill{}, err
	}
	if !skill.AuthorID.Valid() {
		return skills.Skill{}, apierr.Unauthorized("authenticated skill author is required")
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return skills.Skill{}, fmt.Errorf("skills: create: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var sk skills.Skill
	err = tx.QueryRow(ctx, createSkillSQL(s),
		skill.Name, skill.Description, ownerID.ID(), skill.AuthorID).Scan(&sk.ID, &sk.Name, &sk.Description, &sk.CreatedAt)
	if err != nil {
		return skills.Skill{}, fmt.Errorf("skills: create: %w", err)
	}

	var frontmatter, runSettings map[string]any
	if skill.VersionDetails != nil {
		frontmatter = skill.VersionDetails.Frontmatter
		runSettings = skill.VersionDetails.RunSettings
	}
	version, err := upsertBaseSkillVersionWithSpec(ctx, tx, s, sk.ID, skill.Instructions, skill.Tags, skill.AuthorID, "", frontmatter, runSettings)
	if err != nil {
		return skills.Skill{}, err
	}

	if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s.skills SET meta = jsonb_build_object('default_version_id', $1::text) WHERE id = $2`, s), version.ID, sk.ID); err != nil {
		return skills.Skill{}, fmt.Errorf("skills: create default: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return skills.Skill{}, fmt.Errorf("skills: create: commit: %w", err)
	}

	sk.DefaultVersionID = version.ID
	sk.ProjectID = projectID
	sk.Type = "skill"
	sk.Instructions = version.Instructions
	sk.Tags = version.Tags
	sk.Versions = []skills.SkillVersion{version}
	sk.VersionDetails = &version
	// Issue 3895: the create response says what the read would, so a client
	// that keeps it as the row does not read a hidden skill as invocable.
	sk.ApplyInvocation(skills.InvocationFromFrontmatter(version.Frontmatter))
	return sk, nil
}

func (r *SkillsRepo) Update(ctx context.Context, projectID, skillID string, skill skills.Skill) (skills.Skill, error) {
	if err := skillArgs(skillID, ""); err != nil {
		return skills.Skill{}, err
	}
	versionID := ""
	if skill.VersionDetails != nil {
		versionID = skill.VersionDetails.ID
	}
	return r.updateSkill(ctx, projectID, skillID, versionID, skill)
}

// upsertBaseSkillVersion upserts the skill's single "base" skill_versions row
// (unique on (skill_id, name), see 001_initial.sql) and replaces its tag
// associations by delete-then-reinsert — mirrors applications.go's own
// delete-cascade pattern for the equivalent application_version_tag_association
// table. Tags are upserted by name (tags.name is UNIQUE) so repeated tag
// names across skills share one tags row.
func upsertBaseSkillVersion(ctx context.Context, tx pgx.Tx, schema, skillID, instructions string, tags []string, authorID objectids.UserID) (skills.SkillVersion, error) {
	return upsertBaseSkillVersionWithSpec(ctx, tx, schema, skillID, instructions, tags, authorID, "", nil, nil)
}

func upsertBaseSkillVersionWithSpec(
	ctx context.Context,
	tx pgx.Tx,
	schema, skillID, instructions string,
	tags []string,
	authorID objectids.UserID,
	manifestSHA256 string,
	frontmatter, runSettings map[string]any,
) (skills.SkillVersion, error) {
	v := skills.SkillVersion{
		Name:           "base",
		Instructions:   instructions,
		ManifestSHA256: manifestSHA256,
		Frontmatter:    frontmatter,
		RunSettings:    runSettings,
	}

	fmJSON, err := marshalNullableJSONB(frontmatter)
	if err != nil {
		return skills.SkillVersion{}, apierr.BadRequest("invalid frontmatter_json")
	}
	rsJSON, err := marshalNullableJSONB(runSettings)
	if err != nil {
		return skills.SkillVersion{}, apierr.BadRequest("invalid run_settings")
	}
	var manifestArg any
	if manifestSHA256 != "" {
		manifestArg = manifestSHA256
	}

	var versionID objectids.SkillVersionID
	err = tx.QueryRow(ctx, fmt.Sprintf(`
		INSERT INTO %s.skill_versions (skill_id, name, instructions, author_id, meta, manifest_sha256, frontmatter_json, run_settings, created_at)
		VALUES ($1, 'base', $2, $3, '{}'::jsonb, $4, $5::jsonb, $6::jsonb, now() AT TIME ZONE 'UTC')
		ON CONFLICT (skill_id, name) DO UPDATE SET
			instructions = EXCLUDED.instructions,
			manifest_sha256 = COALESCE(EXCLUDED.manifest_sha256, skill_versions.manifest_sha256),
			frontmatter_json = COALESCE(EXCLUDED.frontmatter_json, skill_versions.frontmatter_json),
			run_settings = COALESCE(EXCLUDED.run_settings, skill_versions.run_settings)
		RETURNING id`, schema), skillID, instructions, authorID, manifestArg, fmJSON, rsJSON).Scan(&versionID)
	if err != nil {
		return skills.SkillVersion{}, fmt.Errorf("skills: upsert version: %w", err)
	}
	v.ID = versionID.String()

	replaced, err := replaceVersionTags(ctx, tx, schema, versionID, tags)
	if err != nil {
		return skills.SkillVersion{}, err
	}
	v.Tags = replaced

	return v, nil
}

// replaceVersionTags replaces versionID's tag associations by
// delete-then-reinsert (#874's shared version of the loop
// upsertBaseSkillVersion used to run inline) and returns the tag names
// actually attached — deduplicated, in call order, and always non-nil so a
// version with no tags serializes as `[]`, never `null`.
func replaceVersionTags(ctx context.Context, tx pgx.Tx, schema string, versionID objectids.SkillVersionID, tags []string) ([]string, error) {
	if _, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s.skill_version_tag_association WHERE version_id = $1`, schema), versionID); err != nil {
		return nil, fmt.Errorf("skills: clear tags: %w", err)
	}

	result := make([]string, 0, len(tags))
	seen := make(map[string]bool, len(tags))
	for _, tagName := range tags {
		tagName = strings.TrimSpace(tagName)
		if tagName == "" || seen[tagName] {
			continue
		}
		seen[tagName] = true

		var tagID objectids.ObjectID
		err := tx.QueryRow(ctx, fmt.Sprintf(`
			INSERT INTO %s.tags (name) VALUES ($1)
			ON CONFLICT (name) DO UPDATE SET name = EXCLUDED.name
			RETURNING id`, schema), tagName).Scan(&tagID)
		if err != nil {
			return nil, fmt.Errorf("skills: upsert tag %q: %w", tagName, err)
		}

		if _, err := tx.Exec(ctx, fmt.Sprintf(`
			INSERT INTO %s.skill_version_tag_association (version_id, tag_id) VALUES ($1, $2)
			ON CONFLICT DO NOTHING`, schema), versionID, tagID); err != nil {
			return nil, fmt.Errorf("skills: link tag %q: %w", tagName, err)
		}
		result = append(result, tagName)
	}

	return result, nil
}

// sourceVersionTags reads the tag names attached to one skill_versions row,
// for CreateVersion's/RestoreVersion's clone path.
func sourceVersionTags(ctx context.Context, tx pgx.Tx, schema string, versionID any) ([]string, error) {
	rows, err := tx.Query(ctx, fmt.Sprintf(`
		SELECT t.name FROM %s.skill_version_tag_association svta
		JOIN %s.tags t ON t.id = svta.tag_id
		WHERE svta.version_id = $1 ORDER BY t.name`, schema, schema), versionID)
	if err != nil {
		return nil, fmt.Errorf("skills: read source tags: %w", err)
	}
	defer rows.Close()

	var tags []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("skills: scan source tag: %w", err)
		}
		tags = append(tags, name)
	}
	return tags, rows.Err()
}

// CreateVersion adds one NAMED skill_versions row ("Save As Version", #874).
// When input.Instructions is empty it clones input.SourceVersionID's content
// (default `base`) instead of creating an empty version — the fallback
// entity-versioning.mdx documents for agents/pipelines' own "Save As
// Version", even though the frontend's current createSkillVersion() call
// always sends full content and never exercises this branch.
func (r *SkillsRepo) CreateVersion(ctx context.Context, projectID, skillID string, input skills.VersionCreateInput) (skills.Skill, error) {
	if err := skillArgs(skillID, ""); err != nil {
		return skills.Skill{}, err
	}
	if !input.AuthorID.Valid() {
		return skills.Skill{}, apierr.Unauthorized("authenticated skill author is required")
	}
	s := schema(projectID)
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return skills.Skill{}, fmt.Errorf("skills: create version: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := acquireSkillFilesWriteLock(ctx, tx, projectID); err != nil {
		return skills.Skill{}, err
	}

	// Confirmed up front: lock the owning skill row so concurrent version
	// creates/restores/deletes serialize cleanly in parent -> child order.
	var exists int
	if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT 1 FROM %s.skills WHERE id = $1 FOR UPDATE`, s), skillID).Scan(&exists); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return skills.Skill{}, apierr.NotFound("skill not found")
		}
		return skills.Skill{}, fmt.Errorf("skills: create version: read skill: %w", err)
	}

	instructions := input.Instructions
	tags := input.Tags
	frontmatter := input.Frontmatter
	runSettings := input.RunSettings
	var parentID, filesFromID *objectids.SkillVersionID
	var sourceManifestSHA string
	if input.SourceVersionID != "" {
		srcParsed, srcOK := objectids.Param[objectids.SkillVersionID](input.SourceVersionID)
		if !srcOK {
			return skills.Skill{}, apierr.NotFound(fmt.Sprintf("source skill version %s not found for skill %s", input.SourceVersionID, skillID))
		}
		var srcID objectids.SkillVersionID
		var srcInstructions, srcManifest string
		var srcFM, srcRS map[string]any
		if err := tx.QueryRow(ctx, fmt.Sprintf(`
			SELECT id, COALESCE(instructions, ''), COALESCE(manifest_sha256, ''), frontmatter_json, run_settings
			FROM %s.skill_versions
			WHERE id = $1 AND skill_id = $2 AND status <> 'embedded'
			FOR UPDATE`, s), srcParsed, skillID).Scan(&srcID, &srcInstructions, &srcManifest, &srcFM, &srcRS); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return skills.Skill{}, apierr.NotFound(fmt.Sprintf("source skill version %s not found for skill %s", input.SourceVersionID, skillID))
			}
			return skills.Skill{}, fmt.Errorf("skills: create version: read source: %w", err)
		}
		if instructions == "" {
			instructions = srcInstructions
			if len(tags) == 0 {
				cloned, err := sourceVersionTags(ctx, tx, s, srcID)
				if err != nil {
					return skills.Skill{}, err
				}
				tags = cloned
			}
		}
		if frontmatter == nil {
			frontmatter = srcFM
		}
		if runSettings == nil {
			runSettings = srcRS
		}
		sourceManifestSHA = strings.TrimSpace(srcManifest)
		parentID = &srcID
	} else {
		// No source named: the version starts from `base`. With no instructions
		// it clones them too; with instructions (the web form sends the ones on
		// screen) it still keeps base's package files, frontmatter and run
		// settings, because a version holds the whole package (#4389).
		var srcID objectids.SkillVersionID
		var srcInstructions, srcManifest string
		var srcFM, srcRS map[string]any
		err := tx.QueryRow(ctx, fmt.Sprintf(`
			SELECT id, COALESCE(instructions, ''), COALESCE(manifest_sha256, ''), frontmatter_json, run_settings
			FROM %s.skill_versions
			WHERE skill_id = $1 AND name = 'base'
			FOR UPDATE`, s), skillID).Scan(&srcID, &srcInstructions, &srcManifest, &srcFM, &srcRS)
		baseMissing := errors.Is(err, pgx.ErrNoRows)
		if err != nil && !baseMissing {
			return skills.Skill{}, fmt.Errorf("skills: create version: read source: %w", err)
		}
		if baseMissing && instructions == "" {
			return skills.Skill{}, apierr.NotFound("source skill version not found")
		}
		if !baseMissing {
			cloneContent := instructions == ""
			if cloneContent {
				instructions = srcInstructions
			}
			if cloneContent && len(tags) == 0 {
				cloned, err := sourceVersionTags(ctx, tx, s, srcID)
				if err != nil {
					return skills.Skill{}, err
				}
				tags = cloned
			}
			if frontmatter == nil {
				frontmatter = srcFM
			}
			if runSettings == nil {
				runSettings = srcRS
			}
			sourceManifestSHA = strings.TrimSpace(srcManifest)
			filesFromID = &srcID
			if cloneContent {
				parentID = &srcID // lineage only when the content itself was cloned
			}
		}
	}
	if filesFromID == nil {
		filesFromID = parentID
	}

	fmJSON, err := marshalNullableJSONB(frontmatter)
	if err != nil {
		return skills.Skill{}, apierr.BadRequest("invalid frontmatter_json")
	}
	rsJSON, err := marshalNullableJSONB(runSettings)
	if err != nil {
		return skills.Skill{}, apierr.BadRequest("invalid run_settings")
	}
	var manifestArg any
	if sourceManifestSHA != "" {
		manifestArg = sourceManifestSHA
	}

	var newID objectids.SkillVersionID
	insertErr := tx.QueryRow(ctx, fmt.Sprintf(`
		INSERT INTO %[1]s.skill_versions (skill_id, name, instructions, author_id, parent_version_id, meta, manifest_sha256, frontmatter_json, run_settings, created_at)
		VALUES ($1, $2, $3, $4, $5,
			-- the icon belongs to the version, so a new one starts with its source's (#4392: a skill without one cannot publish)
			COALESCE((SELECT jsonb_build_object('icon_meta', src.meta->'icon_meta') FROM %[1]s.skill_versions src
				WHERE src.id = $9::uuid AND src.skill_id = $1 AND jsonb_typeof(src.meta->'icon_meta') = 'object' AND COALESCE(src.meta->'icon_meta'->>'url', '') <> ''), '{}'::jsonb),
			$6, $7::jsonb, $8::jsonb, now() AT TIME ZONE 'UTC')
		RETURNING id`, s), skillID, input.Name, instructions, input.AuthorID, parentID, manifestArg, fmJSON, rsJSON, filesFromID).Scan(&newID)
	if insertErr != nil {
		var pgErr *pgconn.PgError
		if errors.As(insertErr, &pgErr) && pgErr.Code == "23505" {
			return skills.Skill{}, apierr.Conflict(fmt.Sprintf("a version named %q already exists", input.Name))
		}
		return skills.Skill{}, fmt.Errorf("skills: create version: insert: %w", insertErr)
	}

	if _, err := replaceVersionTags(ctx, tx, s, newID, tags); err != nil {
		return skills.Skill{}, err
	}
	if filesFromID != nil {
		if err := copyVersionFilesInTx(ctx, tx, s, projectID, skillID, *filesFromID, newID); err != nil {
			return skills.Skill{}, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return skills.Skill{}, fmt.Errorf("skills: create version: commit: %w", err)
	}
	return r.getSkillWithVersions(ctx, projectID, skillID, newID.String())
}

// UpdateVersion writes selected version content and supplied skill metadata atomically.
// Published and embedded versions reject content changes.
func (r *SkillsRepo) UpdateVersion(ctx context.Context, projectID, skillID, versionID string, skill skills.Skill) (skills.Skill, error) {
	if err := skillArgs(skillID, versionID); err != nil {
		return skills.Skill{}, err
	}
	return r.updateSkill(ctx, projectID, skillID, versionID, skill)
}

// updateSkill commits metadata and the selected version together.
func (r *SkillsRepo) updateSkill(ctx context.Context, projectID, skillID, versionID string, skill skills.Skill) (skills.Skill, error) {
	s, err := tenantSchema(projectID)
	if err != nil {
		return skills.Skill{}, err
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return skills.Skill{}, fmt.Errorf("skills: update: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var storedMeta map[string]any
	err = tx.QueryRow(ctx, fmt.Sprintf(`SELECT meta FROM %s.skills WHERE id = $1 FOR UPDATE`, s), skillID).Scan(&storedMeta)
	if errors.Is(err, pgx.ErrNoRows) {
		return skills.Skill{}, apierr.NotFound("skill not found")
	}
	if err != nil {
		return skills.Skill{}, fmt.Errorf("skills: update: read skill: %w", err)
	}
	if !skill.MetadataOnly {
		if versionID == "" {
			versionID = skillDefaultVersionID(storedMeta["default_version_id"])
			var selected string
			// A stored default that is no GUID names no version (the nil GUID matches
			// none), and the base version is chosen.
			defaultID, _ := objectids.Param[objectids.SkillVersionID](versionID)
			err = tx.QueryRow(ctx, fmt.Sprintf(`SELECT id::text FROM %s.skill_versions WHERE skill_id = $1 AND (id = $2 OR name = 'base') ORDER BY (id = $2) DESC LIMIT 1`, s), skillID, defaultID).Scan(&selected)
			if errors.Is(err, pgx.ErrNoRows) {
				return skills.Skill{}, apierr.NotFound("skill version not found")
			}
			if err != nil {
				return skills.Skill{}, fmt.Errorf("skills: update: select version: %w", err)
			}
			versionID = selected
		}
		var status, name, storedInstructions string
		err = tx.QueryRow(ctx, fmt.Sprintf(`SELECT status, name, COALESCE(instructions, '') FROM %s.skill_versions WHERE id = $1 AND skill_id = $2 FOR UPDATE`, s), versionID, skillID).Scan(&status, &name, &storedInstructions)
		if errors.Is(err, pgx.ErrNoRows) {
			return skills.Skill{}, apierr.NotFound("skill version not found")
		}
		if err != nil {
			return skills.Skill{}, fmt.Errorf("skills: update: read version: %w", err)
		}
		if status == "published" {
			return skills.Skill{}, apierr.Conflict("Unpublish first. Cannot update a published version.")
		}
		if status == "embedded" {
			return skills.Skill{}, apierr.Conflict("Cannot update an embedded version.")
		}
		versionMeta := map[string]any{}
		var fmArg, rsArg any
		if skill.VersionDetails != nil {
			if requested := skill.VersionDetails.Name; requested != "" && requested != name {
				if name == "base" {
					return skills.Skill{}, apierr.BadRequest("Cannot rename the base version")
				}
				name = requested
			}
			if skill.VersionDetails.Meta != nil {
				versionMeta = skill.VersionDetails.Meta
			}
			if skill.VersionDetails.Frontmatter != nil {
				encodedFM, fmErr := json.Marshal(skill.VersionDetails.Frontmatter)
				if fmErr != nil {
					return skills.Skill{}, apierr.BadRequest("invalid frontmatter_json")
				}
				fmArg = string(encodedFM)
			}
			if skill.VersionDetails.RunSettings != nil {
				encodedRS, rsErr := json.Marshal(skill.VersionDetails.RunSettings)
				if rsErr != nil {
					return skills.Skill{}, apierr.BadRequest("invalid run_settings")
				}
				rsArg = string(encodedRS)
			}
		}
		encodedMeta, err := json.Marshal(versionMeta)
		if err != nil {
			return skills.Skill{}, apierr.BadRequest("invalid version metadata")
		}
		_, err = tx.Exec(ctx, fmt.Sprintf(`
			UPDATE %s.skill_versions
			SET name = $1,
				instructions = $2,
				meta = COALESCE(meta, '{}') || $3::jsonb,
				frontmatter_json = COALESCE($6::jsonb, frontmatter_json),
				run_settings = COALESCE($7::jsonb, run_settings)
			WHERE id = $4 AND skill_id = $5`, s), name, skill.Instructions, encodedMeta, versionID, skillID, fmArg, rsArg)
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				return skills.Skill{}, apierr.Conflict("skill version name already exists")
			}
			return skills.Skill{}, fmt.Errorf("skills: update: write version: %w", err)
		}
		versionGUID, ok := objectids.Param[objectids.SkillVersionID](versionID)
		if !ok {
			return skills.Skill{}, apierr.NotFound("skill version not found")
		}
		if _, err := replaceVersionTags(ctx, tx, s, versionGUID, skill.Tags); err != nil {
			return skills.Skill{}, err
		}
		// A person in this project who saves new text on a forked skill has
		// written and read it: that revision is trusted (ADR-0051 amendment 1,
		// A1.6). Unchanged text is not: a metadata-only save must not trust
		// text nobody reviewed.
		if name == "base" && skill.Instructions != storedInstructions {
			if err := trustEditedForeignBase(ctx, tx, s, projectID, skillID); err != nil {
				return skills.Skill{}, err
			}
		}
	}
	meta := skill.Meta
	if meta == nil {
		meta = map[string]any{}
	}
	encodedMeta, err := json.Marshal(meta)
	if err != nil {
		return skills.Skill{}, apierr.BadRequest("invalid skill metadata")
	}
	_, err = tx.Exec(ctx, fmt.Sprintf(`UPDATE %s.skills SET name = $1, description = $2, meta = COALESCE(meta, '{}') || $3::jsonb WHERE id = $4`, s), skill.Name, skill.Description, encodedMeta, skillID)
	if err != nil {
		return skills.Skill{}, fmt.Errorf("skills: update: write skill: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return skills.Skill{}, fmt.Errorf("skills: update: commit: %w", err)
	}
	return r.getSkillWithVersions(ctx, projectID, skillID, versionID)
}

func skillDefaultVersionID(value any) string {
	switch id := value.(type) {
	case string:
		return id
	case float64:
		if id > 0 && id == float64(int64(id)) {
			return strconv.FormatInt(int64(id), 10)
		}
	case json.Number:
		return id.String()
	}
	return ""
}

// DeleteVersion removes one named skill_versions row. Refuses `base` and the
// current default version with BadRequest — deleting either would leave the
// unversioned GET/PUT/DELETE contract or a fresh attachment's proposed
// version pointing at nothing — and a published version with Conflict.
func (r *SkillsRepo) DeleteVersion(ctx context.Context, projectID, skillID, versionID string) error {
	if err := skillArgs(skillID, versionID); err != nil {
		return err
	}
	s := schema(projectID)
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("skills: delete version: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := acquireSkillFilesWriteLock(ctx, tx, projectID); err != nil {
		return err
	}

	var meta map[string]any
	if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT meta FROM %s.skills WHERE id = $1 FOR UPDATE`, s), skillID).Scan(&meta); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return apierr.NotFound("skill not found")
		}
		return fmt.Errorf("skills: delete version: read skill: %w", err)
	}

	var name, status string
	err = tx.QueryRow(ctx, fmt.Sprintf(`SELECT name, status FROM %s.skill_versions WHERE id = $1 AND skill_id = $2 FOR UPDATE`, s),
		versionID, skillID).Scan(&name, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return apierr.NotFound(fmt.Sprintf("skill version %s not found for skill %s", versionID, skillID))
	}
	if err != nil {
		return fmt.Errorf("skills: delete version: read version: %w", err)
	}
	if name == "base" {
		return apierr.BadRequest(`cannot delete the "base" version`)
	}
	if status == "published" {
		return apierr.Conflict("Unpublish first. Cannot delete a published version.")
	}
	if status == FrozenSkillVersionStatus {
		return apierr.Conflict("Cannot delete an embedded version.")
	}

	if defaultID, ok := meta["default_version_id"].(string); ok && defaultID == versionID {
		return apierr.BadRequest("cannot delete the default version; set a different default first")
	}

	if err := releaseVersionFilesInTx(ctx, tx, s, projectID, versionID); err != nil {
		return err
	}

	ct, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s.skill_versions WHERE id = $1 AND skill_id = $2`, s), versionID, skillID)
	if err != nil {
		return fmt.Errorf("skills: delete version: %w", err)
	}
	if ct.RowsAffected() == 0 {
		return apierr.NotFound(fmt.Sprintf("skill version %s not found for skill %s", versionID, skillID))
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("skills: delete version: commit: %w", err)
	}
	return nil
}

// RestoreVersion is the rollback (#874's headline gap): it copies
// versionID's instructions/tags back onto `base` and records the lineage
// (parent_version_id), then returns the skill with `base` as VersionDetails.
//
// Unlike agents' "Set as default" — which repoints a pointer and leaves
// every version's content untouched — skills have no distinguished
// "currently active" row to repoint: entity_skill_mapping pins a
// skill_version_id at ATTACH time (skills.go's AttachSkill), and the
// unversioned GET/PUT/DELETE always read/write `base`. Restoring a version
// therefore means overwriting the one row those two things actually use,
// not moving a flag.
func (r *SkillsRepo) RestoreVersion(ctx context.Context, projectID, skillID, versionID string) (skills.Skill, error) {
	if err := skillArgs(skillID, versionID); err != nil {
		return skills.Skill{}, err
	}
	s := schema(projectID)
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return skills.Skill{}, fmt.Errorf("skills: restore version: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := acquireSkillFilesWriteLock(ctx, tx, projectID); err != nil {
		return skills.Skill{}, err
	}
	var skillExists int
	if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT 1 FROM %s.skills WHERE id = $1 FOR UPDATE`, s), skillID).Scan(&skillExists); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return skills.Skill{}, apierr.NotFound("skill not found")
		}
		return skills.Skill{}, fmt.Errorf("skills: restore version: read skill: %w", err)
	}

	sourceID, sourceOK := objectids.Param[objectids.SkillVersionID](versionID)
	if !sourceOK {
		return skills.Skill{}, apierr.NotFound(fmt.Sprintf("skill version %s not found for skill %s", versionID, skillID))
	}

	// Lock source and base rows in deterministic ascending ID order to avoid AB-BA deadlocks.
	lockRows, err := tx.Query(ctx, fmt.Sprintf(`
		SELECT id, name, status, COALESCE(instructions, ''), COALESCE(manifest_sha256, ''), frontmatter_json, run_settings, meta
		FROM %s.skill_versions
		WHERE skill_id = $1 AND (id = $2 OR name = 'base') AND status <> 'embedded'
		ORDER BY id ASC
		FOR UPDATE`, s), skillID, sourceID)
	if err != nil {
		return skills.Skill{}, fmt.Errorf("skills: restore version: lock versions: %w", err)
	}
	var (
		foundSource, foundBase bool
		instructions           string
		srcManifest            string
		srcFM, srcRS           map[string]any
		srcMeta                map[string]any
		baseID                 objectids.SkillVersionID
		baseStatus             string
	)
	for lockRows.Next() {
		var rowID objectids.SkillVersionID
		var rowName, rowStatus, rowInstr, rowManifest string
		var rowFM, rowRS, rowMeta map[string]any
		if err := lockRows.Scan(&rowID, &rowName, &rowStatus, &rowInstr, &rowManifest, &rowFM, &rowRS, &rowMeta); err != nil {
			lockRows.Close()
			return skills.Skill{}, fmt.Errorf("skills: restore version: scan version: %w", err)
		}
		if rowID == sourceID {
			foundSource = true
			instructions = rowInstr
			srcManifest = rowManifest
			srcFM = rowFM
			srcRS = rowRS
			srcMeta = rowMeta
		}
		if rowName == "base" {
			foundBase = true
			baseID = rowID
			baseStatus = rowStatus
		}
	}
	if err := lockRows.Err(); err != nil {
		lockRows.Close()
		return skills.Skill{}, fmt.Errorf("skills: restore version: iterate versions: %w", err)
	}
	lockRows.Close()

	if !foundSource {
		return skills.Skill{}, apierr.NotFound(fmt.Sprintf("skill version %s not found for skill %s", versionID, skillID))
	}
	if !foundBase {
		return skills.Skill{}, apierr.NotFound("skill not found")
	}
	if baseStatus == "published" {
		return skills.Skill{}, apierr.Conflict("Unpublish first. Cannot restore over a published base version.")
	}
	tags, err := sourceVersionTags(ctx, tx, s, versionID)
	if err != nil {
		return skills.Skill{}, err
	}

	fmJSON, err := marshalNullableJSONB(srcFM)
	if err != nil {
		return skills.Skill{}, err
	}
	rsJSON, err := marshalNullableJSONB(srcRS)
	if err != nil {
		return skills.Skill{}, err
	}
	var manifestArg any
	if strings.TrimSpace(srcManifest) != "" {
		manifestArg = strings.TrimSpace(srcManifest)
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
		UPDATE %s.skill_versions
		SET instructions = $1, parent_version_id = $2, manifest_sha256 = $3, frontmatter_json = $4::jsonb, run_settings = $5::jsonb
		WHERE id = $6`, s),
		instructions, sourceID, manifestArg, fmJSON, rsJSON, baseID); err != nil {
		return skills.Skill{}, fmt.Errorf("skills: restore version: update base: %w", err)
	}
	if _, err := replaceVersionTags(ctx, tx, s, baseID, tags); err != nil {
		return skills.Skill{}, err
	}
	// A version a replace saved carries the old name and description (meta);
	// restoring it brings them back too. Other versions carry neither.
	if err := restoreSkillNameInTx(ctx, tx, s, skillID, srcMeta); err != nil {
		return skills.Skill{}, err
	}
	if sourceID != baseID {
		if err := releaseVersionFilesInTx(ctx, tx, s, projectID, baseID.String()); err != nil {
			return skills.Skill{}, err
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s.skill_version_files WHERE skill_version_id = $1`, s), baseID); err != nil {
			return skills.Skill{}, fmt.Errorf("skills: restore version: clear base files: %w", err)
		}
		if err := copyVersionFilesInTx(ctx, tx, s, projectID, skillID, sourceID, baseID); err != nil {
			return skills.Skill{}, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return skills.Skill{}, fmt.Errorf("skills: restore version: commit: %w", err)
	}
	return r.getSkillWithVersions(ctx, projectID, skillID, baseID.String())
}

// SetDefaultVersion writes skills.meta.default_version_id, mirroring
// applications.meta.default_version_id (repos/applications.go). It does not
// change which version any EXISTING agent attachment resolves at chat time —
// entity_skill_mapping.skill_version_id is fixed at attach time and this
// column plays no part in agent_chat.sql's turn-resolution join — only what
// a NEW attachment's picker proposes.
func (r *SkillsRepo) SetDefaultVersion(ctx context.Context, projectID, skillID, versionID string) (skills.Skill, error) {
	if err := skillArgs(skillID, versionID); err != nil {
		return skills.Skill{}, err
	}
	s := schema(projectID)
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return skills.Skill{}, fmt.Errorf("skills: set default version: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var exists int
	err = tx.QueryRow(ctx, fmt.Sprintf(`SELECT 1 FROM %s.skill_versions WHERE id = $1 AND skill_id = $2 AND status <> 'embedded'`, s),
		versionID, skillID).Scan(&exists)
	if errors.Is(err, pgx.ErrNoRows) {
		return skills.Skill{}, apierr.NotFound(fmt.Sprintf("skill version %s not found for skill %s", versionID, skillID))
	}
	if err != nil {
		return skills.Skill{}, fmt.Errorf("skills: set default version: read version: %w", err)
	}

	ct, err := tx.Exec(ctx, fmt.Sprintf(`
		UPDATE %s.skills SET meta = COALESCE(meta, '{}'::jsonb) || jsonb_build_object('default_version_id', $1::text)
		WHERE id = $2`, s), versionID, skillID)
	if err != nil {
		return skills.Skill{}, fmt.Errorf("skills: set default version: %w", err)
	}
	if ct.RowsAffected() == 0 {
		return skills.Skill{}, apierr.NotFound("skill not found")
	}

	if err := tx.Commit(ctx); err != nil {
		return skills.Skill{}, fmt.Errorf("skills: set default version: commit: %w", err)
	}
	return r.getSkillWithVersions(ctx, projectID, skillID, "")
}

func (r *SkillsRepo) Delete(ctx context.Context, projectID, skillID string) error {
	if err := skillArgs(skillID, ""); err != nil {
		return err
	}
	s := schema(projectID)

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("skills: delete: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := acquireSkillFilesWriteLock(ctx, tx, projectID); err != nil {
		return err
	}
	var skillExists int
	if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT 1 FROM %s.skills WHERE id = $1 FOR UPDATE`, s), skillID).Scan(&skillExists); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return apierr.NotFound("skill not found")
		}
		return fmt.Errorf("skills: delete: lock skill: %w", err)
	}

	// Guard: a skill with a published version cannot be deleted (#249).
	// Checked inside the serialized transaction while holding FOR UPDATE on
	// ordered version rows so a concurrent publish cannot race past delete.
	verRows, err := tx.Query(ctx, fmt.Sprintf(
		`SELECT status FROM %s.skill_versions WHERE skill_id = $1 ORDER BY id ASC FOR UPDATE`, s), skillID)
	if err != nil {
		return fmt.Errorf("skills: delete: lock versions: %w", err)
	}
	publishedCount := 0
	for verRows.Next() {
		var status string
		if scanErr := verRows.Scan(&status); scanErr != nil {
			verRows.Close()
			return fmt.Errorf("skills: delete: scan version status: %w", scanErr)
		}
		if status == "published" {
			publishedCount++
		}
	}
	if err := verRows.Err(); err != nil {
		verRows.Close()
		return fmt.Errorf("skills: delete: iterate versions: %w", err)
	}
	verRows.Close()
	if publishedCount > 0 {
		return apierr.BadRequest("Unpublish first. Cannot delete skill with published versions.")
	}

	if err := releaseSkillFilesInTx(ctx, tx, s, projectID, skillID); err != nil {
		return err
	}

	// skill_versions and skill_version_tag_association both cascade on
	// delete (001_initial.sql), so no manual child cleanup is needed here
	// (unlike applications.go, whose equivalent tables lack ON DELETE CASCADE).
	q := fmt.Sprintf(`DELETE FROM %s.skills WHERE id = $1`, s)
	ct, err := tx.Exec(ctx, q, skillID)
	if err != nil {
		return fmt.Errorf("skills: delete: %w", err)
	}
	if ct.RowsAffected() == 0 {
		return apierr.NotFound("skill not found")
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("skills: delete: commit: %w", err)
	}
	return nil
}
