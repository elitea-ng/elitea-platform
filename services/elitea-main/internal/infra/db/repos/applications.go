package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/foldervisibility"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applicationcomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/internaltools"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/pipelinelimits"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenant"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/marketplace"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

type ApplicationsRepo struct {
	pool                     *pgxpool.Pool
	marketplaceListingsReady atomic.Bool
	lifecycleRegistryReady   atomic.Bool
	entityToolIDReady        sync.Map
	memoryOrphansReady       sync.Map
}

func NewApplicationsRepo(pool *pgxpool.Pool) *ApplicationsRepo {
	return &ApplicationsRepo{pool: pool}
}

func (r *ApplicationsRepo) hasMarketplaceListings(ctx context.Context, q sqlExecutor) (bool, error) {
	if r.marketplaceListingsReady.Load() {
		return true, nil
	}
	var ready bool
	if err := q.QueryRow(ctx, `SELECT to_regclass('elitea_marketplace.listing_versions') IS NOT NULL`).Scan(&ready); err != nil {
		return false, fmt.Errorf("applications: list marketplace probe: %w", err)
	}
	if ready {
		r.marketplaceListingsReady.Store(true)
	}
	return ready, nil
}

func (r *ApplicationsRepo) hasLifecycleRegistry(ctx context.Context, q sqlExecutor) (bool, error) {
	if r.lifecycleRegistryReady.Load() {
		return true, nil
	}
	var ready bool
	if err := q.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM information_schema.columns
		WHERE table_schema = 'elitea_lifecycle' AND table_name = 'agent_registry' AND column_name = 'probation_reviewed_at')`).Scan(&ready); err != nil {
		return false, fmt.Errorf("applications: list registry probe: %w", err)
	}
	if ready {
		r.lifecycleRegistryReady.Store(true)
	}
	return ready, nil
}

// hasEntityToolID reports whether the tenant's entity_tool_mapping has the
// entity_id column (tenant migration 0125). schema is the QUOTED identifier
// every caller here interpolates (`"p_1"`, from tenantSchema);
// information_schema stores the bare name, so the probe compares the name with
// its quotes removed. Comparing the quoted form never matched, the copy then
// left out the NOT NULL entity_id, and Save As Version with tools failed with
// 23502 (#2927).
func (r *ApplicationsRepo) hasEntityToolID(ctx context.Context, q sqlExecutor, schema string) (bool, error) {
	if _, ok := r.entityToolIDReady.Load(schema); ok {
		return true, nil
	}
	var ready bool
	if err := q.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_schema = $1 AND table_name = 'entity_tool_mapping' AND column_name = 'entity_id'
		)`, strings.Trim(schema, `"`)).Scan(&ready); err != nil {
		return false, err
	}
	if ready {
		r.entityToolIDReady.Store(schema, struct{}{})
	}
	return ready, nil
}

func (r *ApplicationsRepo) hasMemoryOrphans(ctx context.Context, q sqlExecutor, schema string) (bool, error) {
	if _, ok := r.memoryOrphansReady.Load(schema); ok {
		return true, nil
	}
	var orphans *string
	if err := q.QueryRow(ctx, `SELECT to_regclass($1)::text`, schema+".agent_memory_orphans").Scan(&orphans); err != nil {
		return false, fmt.Errorf("applications: delete: probe agent_memory_orphans: %w", err)
	}
	if orphans != nil {
		r.memoryOrphansReady.Store(schema, struct{}{})
		return true, nil
	}
	return false, nil
}

const (
	defaultListPageSize = 20
	defaultVersionName  = "base"
	defaultAgentType    = "openai"
	// pipelineAgentType is the agent_type of a pipeline version, the only kind
	// whose instructions are bounded at save time (pipelinelimits).
	pipelineAgentType = "pipeline"
	// defaultVersionMetaKey is the applications.meta key that records which
	// version is the application's default. application_versions has no
	// is_default column; see SetDefaultVersion.
	defaultVersionMetaKey = "default_version_id"
)

// versionColumns is the read projection of application_versions. `v` is the
// version alias, `a` the owning applications row (needed for is_default).
const versionColumns = `v.id, v.application_id, v.name, v.status, v.created_at,
	v.author_id, COALESCE(v.agent_type, ''), COALESCE(v.instructions, ''),
	COALESCE(v.welcome_message, ''), COALESCE(v.llm_settings::text, '{}'),
	COALESCE(v.conversation_starters::text, '[]'), COALESCE(v.meta::text, '{}'),
	COALESCE(a.meta->>'` + defaultVersionMetaKey + `', ''), v.soul::text,
	v.avatar_pack::text`

// rowScanner is satisfied by both pgx.Row and pgx.Rows, so the single-row and
// multi-row read paths share one scan projection.
type rowScanner interface {
	Scan(dest ...any) error
}

func scanVersion(row rowScanner) (applications.Version, error) {
	var (
		ver              applications.Version
		llmJSON          string
		startersJSON     string
		metaJSON         string
		defaultVersionID string
		soulJSON         *string
		avatarPackJSON   *string
	)
	if err := row.Scan(
		&ver.ID, &ver.ApplicationID, &ver.Name, &ver.Status, &ver.CreatedAt,
		&ver.AuthorID, &ver.AgentType, &ver.Instructions, &ver.WelcomeMessage,
		&llmJSON, &startersJSON, &metaJSON, &defaultVersionID, &soulJSON, &avatarPackJSON,
	); err != nil {
		return applications.Version{}, err
	}
	if soulJSON != nil && *soulJSON != "null" {
		ver.Soul = json.RawMessage(*soulJSON)
	}
	if avatarPackJSON != nil && *avatarPackJSON != "null" {
		ver.AvatarPack = json.RawMessage(*avatarPackJSON)
	}
	ver.LLMSettings = decodeJSONObject(llmJSON)
	ver.ConversationStarters = decodeJSONArray(startersJSON)
	ver.Meta = decodeJSONObject(metaJSON)
	ver.IsDefault = defaultVersionID != "" && defaultVersionID == ver.ID
	ver.Config = configFromColumns(ver.LLMSettings, ver.Instructions)
	return ver, nil
}

func decodeJSONObject(raw string) map[string]any {
	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil || out == nil {
		return map[string]any{}
	}
	return out
}

func decodeJSONArray(raw string) []any {
	var out []any
	if err := json.Unmarshal([]byte(raw), &out); err != nil || out == nil {
		return []any{}
	}
	return out
}

// configFromColumns builds the derived VersionConfig projection documented on
// applications.VersionConfig. Fields with no column stay zero.
func configFromColumns(llm map[string]any, instructions string) applications.VersionConfig {
	cfg := applications.VersionConfig{SystemPrompt: instructions}
	if model, ok := llm["model_name"].(string); ok {
		cfg.Model = model
	}
	if temperature, ok := llm["temperature"].(float64); ok {
		cfg.Temperature = temperature
	}
	if maxTokens, ok := llm["max_tokens"].(float64); ok {
		cfg.MaxTokens = int(maxTokens)
	}
	return cfg
}

// rejectDerivedConfig refuses a write that carries VersionConfig. Model,
// Temperature, MaxTokens and SystemPrompt are projections of llm_settings and
// instructions — set those fields instead; Tools, Skills, Datasources and
// Guardrails have no storage at all and would be silently dropped.
func rejectDerivedConfig(cfg applications.VersionConfig) error {
	if cfg.Model == "" && cfg.Temperature == 0 && cfg.MaxTokens == 0 &&
		cfg.SystemPrompt == "" && len(cfg.Tools) == 0 && len(cfg.Skills) == 0 &&
		len(cfg.Datasources) == 0 && cfg.Guardrails == nil {
		return nil
	}
	return apierr.BadRequest(
		"version config is a derived read-only projection: set llm_settings/instructions instead; " +
			"tools, skills, datasources and guardrails have no storage in application_versions")
}

func encodeJSONObject(v map[string]any) (string, error) {
	if v == nil {
		return "{}", nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "", apierr.BadRequest("version payload is not encodable as JSON")
	}
	return string(b), nil
}

func encodeJSONArray(v []any) (string, error) {
	if v == nil {
		return "[]", nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "", apierr.BadRequest("version payload is not encodable as JSON")
	}
	return string(b), nil
}

// splitTagFilter reads the `tags` query parameter, which is a comma-separated
// list. It removes the empty and blank entries, so `tags=` and `tags=,,` mean
// "no tag filter" and do not produce a condition that matches nothing.
// applicationHasPipelineVersionSQL is `(SELECT 1 ...)` for use after EXISTS or
// NOT EXISTS: the application `alias` has a pipeline version. The agents,
// pipelines and project-folder lists all classify by it, so they cannot drift.
func applicationHasPipelineVersionSQL(s, alias string) string {
	return fmt.Sprintf("(SELECT 1 FROM %s.application_versions pv WHERE pv.application_id=%s.id AND pv.agent_type='pipeline')", s, alias)
}

func applicationIsPipelineSQL(s, alias string) string {
	return "EXISTS " + applicationHasPipelineVersionSQL(s, alias)
}

func splitTagFilter(raw string) []string {
	out := []string{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func (r *ApplicationsRepo) List(ctx context.Context, req applications.ListRequest) (applications.ListResponse, error) {
	s, err := tenantSchema(req.ProjectID)
	if err != nil {
		return applications.ListResponse{}, err
	}
	if err := req.ValidateList(); err != nil {
		return applications.ListResponse{}, err
	}
	page, pageSize := req.Page, req.PageSize
	empty := applications.ListResponse{Rows: []applications.Application{}, Page: page, PageSize: pageSize}
	access, err := foldervisibility.Resolve(ctx, r.pool, s)
	if err != nil {
		return empty, fmt.Errorf("applications: folder access: %w", err)
	}
	// Select one stable version for list metadata. Filters match the whole application.
	join := fmt.Sprintf(` JOIN LATERAL (SELECT v.meta, v.agent_type, v.author_id FROM %s.application_versions v
 WHERE v.application_id=a.id ORDER BY v.created_at ASC, v.id ASC LIMIT 1) av ON TRUE`, s)
	args := []any{}
	// A system application (the evaluation code scorer) is nobody's to list.
	conditions := []string{"NOT " + systemApplicationSQL("a")}
	bind := func(value any) string { args = append(args, value); return fmt.Sprintf("$%d", len(args)) }
	if req.AgentsType == "pipeline" || req.AgentsType == "classic" {
		operator := "EXISTS"
		if req.AgentsType == "classic" {
			operator = "NOT EXISTS"
		}
		conditions = append(conditions, operator+" "+applicationHasPipelineVersionSQL(s, "a"))
	}
	if len(req.IDs) > 0 {
		conditions = append(conditions, "a.id=ANY("+bind(req.IDs)+"::uuid[])")
	}
	if req.AuthorID.Valid() {
		conditions = append(conditions, fmt.Sprintf("EXISTS (SELECT 1 FROM %s.application_versions fv WHERE fv.application_id=a.id AND fv.author_id=%s)", s, bind(req.AuthorID)))
	}
	if len(req.Statuses) > 0 {
		conditions = append(conditions, fmt.Sprintf("EXISTS (SELECT 1 FROM %s.application_versions fv WHERE fv.application_id=a.id AND fv.status=ANY(%s::text[]))", s, bind(req.Statuses)))
	}
	if req.WithoutTags {
		conditions = append(conditions, fmt.Sprintf("NOT EXISTS (SELECT 1 FROM %s.application_versions fv JOIN %s.application_version_tag_association ft ON ft.version_id=fv.id WHERE fv.application_id=a.id)", s, s))
	}
	kinds := []string{"agent", "pipeline"}
	switch req.AgentsType {
	case "classic":
		kinds = []string{"agent"}
	case "pipeline":
		kinds = []string{"pipeline"}
	}
	// `folder_id` narrows the list to ONE project folder (migration 0247). The
	// item rows carry the kind, so a folder id of the other list matches nothing.
	if req.FolderID != "" {
		// A text that is not a GUID stays the nil GUID, which no folder has.
		folder, _ := folderRowID(req.FolderID)
		conditions = append(conditions, fmt.Sprintf("EXISTS (SELECT 1 FROM %s.project_folder_items pfi WHERE pfi.entity_id=a.id AND pfi.entity_kind=ANY(%s::text[]) AND pfi.folder_id=%s::uuid)", s, bind(kinds), bind(folder)))
	}
	if req.Pinned {
		conditions = append(conditions, fmt.Sprintf("EXISTS (SELECT 1 FROM %s.project_entity_pins pp WHERE pp.entity_id=a.id AND pp.entity_kind=ANY(%s::text[]) AND pp.user_id=%s)", s, bind(kinds), bind(access.ActorID)))
	}
	if access.FolderRestrictions {
		conditions = append(conditions, foldervisibility.ExclusionSQL(s, "a.id", bind(kinds), bind(access.ActorID)))
	}
	if req.MyLiked {
		conditions = append(conditions, fmt.Sprintf("EXISTS (SELECT 1 FROM %s.social_likes l WHERE l.entity_name='application' AND l.entity_id=a.id AND l.user_id=%s)", s, bind(access.ActorID)))
	}
	if req.TrendStart != nil {
		end := time.Now().UTC()
		if req.TrendEnd != nil {
			end = *req.TrendEnd
		}
		conditions = append(conditions, fmt.Sprintf("EXISTS (SELECT 1 FROM %s.social_likes l WHERE l.entity_name='application' AND l.entity_id=a.id AND l.created_at BETWEEN %s AND %s)", s, bind(*req.TrendStart), bind(end)))
	}
	if req.Search != "" {
		args = append(args, "%"+req.Search+"%")
		conditions = append(conditions, fmt.Sprintf(`(a.name ILIKE $%d OR a.description ILIKE $%d)`, len(args), len(args)))
	}
	// One condition per requested tag, so the filter is AND and not OR: an
	// application must carry EVERY tag the caller named. That is the rule
	// legacy applies (`get_application_by_tags` counts the distinct matched
	// tags and compares the count to the request, and the list filter appends
	// one `versions.any(tags.any(...))` per tag).
	//
	// A token matches the tag NAME or the tag ID. Legacy accepts ids only
	// (`[int(tag) for tag in tags.split(',')]`), but the web app's tag rail
	// writes NAMES into its `tags[]` search param, and a name is what the row
	// carries back. Both are accepted so neither caller needs a lookup.
	for _, tag := range splitTagFilter(req.Tags) {
		// A token that is not a GUID names no tag by id; the nil GUID matches none.
		tagID, _ := objectids.Param[objectids.ObjectID](tag)
		args = append(args, tag, tagID)
		conditions = append(conditions, fmt.Sprintf(`EXISTS (
			SELECT 1 FROM %[1]s.application_versions ftv
			JOIN %[1]s.application_version_tag_association fta ON fta.version_id = ftv.id
			JOIN %[1]s.tags ft ON ft.id = fta.tag_id
			WHERE ftv.application_id = a.id AND (ft.name = $%[2]d OR ft.id = $%[3]d))`, s, len(args)-1, len(args)))
	}
	// The agent's PUBLISH state, computed per application.
	//
	// `Application.Status` was never selected, so every listed agent carried
	// the empty string and `omitempty` dropped the key entirely. The web app's
	// Drafts/Published/Moderation/Approval/Rejected tabs filter this exact
	// field client-side (`pages/agents/PrivateAgentsList.tsx`), so all five
	// were permanently empty and no publish could ever fill one.
	//
	// The stable list version does not determine publication status.
	// An agent is published when ANY of its versions is, which is
	// the same rule the editor's own publish/unpublish pair enforces.
	//
	// `embedded` is deliberately not published: those clones exist only to
	// carry a PARENT agent's sub-agents through a publish, and listing them
	// as published would put an agent in the Published tab because something
	// else was published.
	statusExpr := fmt.Sprintf(`CASE WHEN EXISTS (
			SELECT 1 FROM %s.application_versions pv
			WHERE pv.application_id = a.id AND pv.status = 'published'
		) THEN 'published' ELSE 'draft' END`, s)
	// An agent is forked when its stable version records where it came from
	// (`applications.IsForkedFromMeta`).
	forkedSQL := "(COALESCE(av.meta, '{}'::jsonb) ?& ARRAY['parent_entity_id','parent_project_id'])"
	// An agent hired from the Marketplace as an install records its origin on
	// the stable version (ADR-0051 decision 3). It is not a fork.
	installedSQL := "(COALESCE(av.meta->>'origin_kind', '') = 'installed')"
	originExpr := "CASE WHEN " + installedSQL + " THEN 'installed' WHEN " + forkedSQL + " THEN 'forked' ELSE 'own' END"
	// A newer hireable version of the listing the agent came from. The CASE
	// keeps the casts away from rows whose origin ids are not GUIDs.
	updateSQL := `(CASE WHEN COALESCE(av.meta->>'origin_listing_id', '') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
		AND COALESCE(av.meta->>'origin_version_id', '') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN EXISTS (
			SELECT 1 FROM elitea_marketplace.listing_versions cv
			WHERE cv.listing_id = (av.meta->>'origin_listing_id')::uuid
			  AND cv.withdrawn_at IS NULL AND cv.state <> 'yanked'
			  AND (cv.published_at, cv.version_id) > (
				SELECT pv.published_at, pv.version_id FROM elitea_marketplace.listing_versions pv
				WHERE pv.listing_id = cv.listing_id AND pv.version_id = (av.meta->>'origin_version_id')::uuid))
		ELSE false END)`
	// A database that has not run shared 0250 has no listings to compare with,
	// and a statement that names a missing table fails at parse time even when
	// its branch is never taken, so the comparison is left out there.
	hasListings, err := r.hasMarketplaceListings(ctx, pgxExecutor{queryer: r.pool})
	if err != nil {
		return empty, err
	}
	if !hasListings {
		updateSQL = "false"
	}
	// An agent the workforce policy hired is on probation until a person keeps
	// it (ADR-0051 decision 6). The registry is central and keyed by project,
	// so the list reads it here and the row can say so without a second
	// request per agent (issue 2091). A database without the registry has no
	// probation to show.
	probationOnSQL, probationUntilSQL := "false", "''"
	// The columns arrive with shared 0237, after the table (0204), so the probe
	// names the column the query reads.
	hasRegistry, err := r.hasLifecycleRegistry(ctx, pgxExecutor{queryer: r.pool})
	if err != nil {
		return empty, err
	}
	if registryProject, convErr := objectids.ParseProjectID(req.ProjectID); hasRegistry && convErr == nil && registryProject.Valid() {
		// The text is a parsed GUID, so it carries nothing but hex digits and dashes.
		probation := fmt.Sprintf(`FROM elitea_lifecycle.agent_registry reg
			WHERE reg.tenant_project_id = '%s'::uuid AND reg.application_id = a.id
			  AND reg.auto_hired_at IS NOT NULL AND reg.probation_reviewed_at IS NULL`, registryProject.String())
		probationOnSQL = "EXISTS (SELECT 1 " + probation + ")"
		probationUntilSQL = `COALESCE((SELECT to_char(reg.probation_until AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"') ` + probation + `), '')`
	}
	// Status and origin are facets: the page of rows is narrowed by them, the
	// facet counts are not (each count honours every OTHER filter).
	facetConditions := []string{}
	switch req.Status {
	case "draft":
		facetConditions = append(facetConditions, "("+statusExpr+") <> 'published'")
	case "published":
		facetConditions = append(facetConditions, "("+statusExpr+") = 'published'")
	}
	switch req.Origin {
	case "forked":
		facetConditions = append(facetConditions, "NOT "+installedSQL+" AND "+forkedSQL)
	case "installed":
		facetConditions = append(facetConditions, installedSQL)
	case "own":
		facetConditions = append(facetConditions, "NOT "+installedSQL+" AND NOT "+forkedSQL)
	}
	if req.UpdateAvailable {
		facetConditions = append(facetConditions, updateSQL)
	}
	where := ""
	if len(conditions) > 0 {
		where = " WHERE " + strings.Join(conditions, " AND ")
	}
	facetBase := where
	if len(facetConditions) > 0 {
		if where == "" {
			where = " WHERE " + strings.Join(facetConditions, " AND ")
		} else {
			where += " AND " + strings.Join(facetConditions, " AND ")
		}
	}

	// Count and page share one snapshot and the same predicates.
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return empty, fmt.Errorf("applications: list snapshot: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var total int
	countQuery := fmt.Sprintf(`SELECT COUNT(DISTINCT a.id) FROM %s.applications a`, s) + join + where
	if err := tx.QueryRow(ctx, countQuery, args...).Scan(&total); err != nil {
		return empty, fmt.Errorf("applications: list count: %w", err)
	}

	facets := applications.ListFacets{Statuses: map[string]int{}, Origins: map[string]int{}}
	facetRows, err := tx.Query(ctx, `SELECT `+statusExpr+`, `+originExpr+`, `+updateSQL+`, COUNT(*) FROM `+s+`.applications a`+join+facetBase+` GROUP BY 1, 2, 3`, args...)
	if err != nil {
		return empty, fmt.Errorf("applications: list facets: %w", err)
	}
	for facetRows.Next() {
		var (
			status, origin string
			update         bool
			n              int
		)
		if err := facetRows.Scan(&status, &origin, &update, &n); err != nil {
			facetRows.Close()
			return empty, fmt.Errorf("applications: list facets scan: %w", err)
		}
		facets.Statuses[status] += n
		facets.Origins[origin] += n
		if update {
			facets.UpdateAvailable += n
		}
	}
	facetRows.Close()
	if err := facetRows.Err(); err != nil {
		return empty, fmt.Errorf("applications: list facets rows: %w", err)
	}

	selectArgs := append([]any{}, args...)
	selectArgs = append(selectArgs, kinds, access.ActorID)
	pinnedFirst := PinnedFirstSQL(s, "a.id", fmt.Sprintf("$%d", len(selectArgs)-1), fmt.Sprintf("$%d", len(selectArgs)))
	limitIdx := len(selectArgs) + 1
	// Every tag of every version of the application, by name, deduplicated
	// and sorted.
	//
	// The lateral join selects one version per application. A joined
	// aggregate would only describe that version, but legacy takes
	// the UNION of the tags of all versions, keyed by name
	// (`ApplicationListModel.parse_versions_data`).
	//
	// It answers `{}` and never NULL, so a row with no tags carries an empty
	// array rather than a null (#841).
	tagsExpr := fmt.Sprintf(`COALESCE((
			SELECT array_agg(DISTINCT t.name ORDER BY t.name)
			FROM %[1]s.application_versions tv
			JOIN %[1]s.application_version_tag_association ta ON ta.version_id = tv.id
			JOIN %[1]s.tags t ON t.id = ta.tag_id
			WHERE tv.application_id = a.id), '{}')`, s)
	query := fmt.Sprintf(`
		SELECT a.id, a.name, COALESCE(a.description, ''), COALESCE(a.icon, ''),
			a.owner_id, a.created_at, a.updated_at, `+applicationKeySQL("a")+`,
			COALESCE(a.meta, '{}'::jsonb)::text,
			COALESCE(av.meta, '{}'::jsonb)::text,
			COALESCE(av.agent_type, '`+defaultAgentType+`'),
			COALESCE(dv.soul->>'role', ''), COALESCE(dv.avatar_pack::text, ''),
			`+SwarmModeSQL("dv.meta")+`, COALESCE(dv.id, '00000000-0000-0000-0000-000000000000'::uuid),
			COALESCE(av.author_id, '00000000-0000-0000-0000-000000000000'::uuid), COALESCE(u.email, ''), COALESCE(u.name, ''),
			`+statusExpr+`,
			`+tagsExpr+`,
			`+probationOnSQL+`, `+probationUntilSQL+`
		FROM %s.applications a`, s) + join + cardVersionJoin(s) +
		// The author join reads `av.author_id`, the USER that wrote the
		// version, and not `a.owner_id`, which is the owning PROJECT (#533).
		// The old join gave the list the account whose user id happened to
		// equal the project id — user 1 in nearly every deployment.
		` LEFT JOIN public.auth_core__user u ON u.id = av.author_id` + where +
		// The caller's pinned entities come first, whatever the sort: "Pin to top"
		// is a promise about the list order, not only about the Pinned group
		// (#3793). The pin is the caller's own, so two users see different heads.
		fmt.Sprintf(` ORDER BY %s DESC, %s %s, a.id ASC LIMIT $%d OFFSET $%d`, pinnedFirst, applicationListSort(s, req.SortBy), strings.ToUpper(req.SortOrder), limitIdx, limitIdx+1)
	offset := (page - 1) * pageSize
	if req.Offset != nil {
		offset = *req.Offset
	}
	selectArgs = append(selectArgs, pageSize, offset)

	rows, err := tx.Query(ctx, query, selectArgs...)
	if err != nil {
		return empty, fmt.Errorf("applications: list: %w", err)
	}
	defer rows.Close()

	items := []applications.Application{}
	for rows.Next() {
		var (
			app            applications.Application
			metaStr        string
			versionMetaStr string
			authorID       objectids.UserID
			authorEmail    string
			authorName     string
			onProbation    bool
			probationUntil string
			personaRole    string
			avatarPackStr  string
		)
		if err := rows.Scan(
			&app.ID, &app.Name, &app.Description, &app.Icon,
			&app.OwnerID, &app.CreatedAt, &app.UpdatedAt, &app.Key,
			&metaStr, &versionMetaStr, &app.AgentType,
			&personaRole, &avatarPackStr, &app.HasSwarm, &app.DefaultVersionID,
			&authorID, &authorEmail, &authorName,
			&app.Status, &app.Tags,
			&onProbation, &probationUntil,
		); err != nil {
			return empty, fmt.Errorf("applications: list scan: %w", err)
		}
		if app.Tags == nil {
			app.Tags = []string{}
		}
		app.ProjectID = req.ProjectID
		app.Meta = decodeJSONObject(metaStr)
		// #915 — `IsForked` used to read `a.shared_id`, a DIFFERENT (catalog
		// publish/"shared copy") column `Fork` never writes; a forked agent's
		// list row therefore always answered `is_forked: false`. The real
		// signal — same one `fetchVersionDetails`'s `isForkedFromMeta` already
		// uses — lives in the FIRST version's `meta` (`av.meta` above, the
		// same version row the author join already keys on). When it is set,
		// also surface the fork's origin ids on the already-permissive `meta`
		// bag (`x-elitea-passthrough`, no OpenAPI shape change) so the list
		// row itself — not just the entity's own editor — can link back to
		// the source agent without a second round-trip.
		versionMeta := decodeJSONObject(versionMetaStr)
		app.IsForked = applications.IsForkedFromMeta(versionMeta)
		// The Marketplace origin (ADR-0051): the keys the Workshop badge and the
		// second-hire marker read.
		for _, key := range []string{"origin_kind", "origin_listing_id", "origin_version_id", "origin_version_name", "origin_listing_name"} {
			if value, ok := versionMeta[key]; ok {
				app.Meta[key] = value
			}
		}
		if onProbation {
			app.Meta["on_probation"] = true
			if probationUntil != "" {
				app.Meta["probation_until"] = probationUntil
			}
		}
		if entityID, projectID, ok := applications.ForkOrigin(versionMeta); ok {
			app.Meta["parent_entity_id"] = entityID
			app.Meta["parent_project_id"] = projectID
		}
		// #1995 — the icon an author uploads is bound to a VERSION
		// (`application_versions.meta.icon_meta`), and the list read only the
		// application row, so a card could never show it. The first version's
		// icon rides on the list row's `meta` (passthrough, no schema change),
		// the same version the fork signal above comes from.
		if iconMeta, ok := versionMeta["icon_meta"].(map[string]any); ok {
			if iconURL, _ := iconMeta["url"].(string); iconURL != "" {
				app.Meta["icon_meta"] = iconMeta
			}
		}
		surfaceCardPersona(app.Meta, personaRole, avatarPackStr)
		app.Authors = []applications.Author{}
		// The id comes from the VERSION, not from the user join, so an author
		// whose account was deleted stays on the row with an empty name and
		// email, the same shape the detail read answers. The list card then
		// reads "Deleted user" instead of showing no author at all (#6702).
		if authorID.Valid() {
			app.Authors = append(app.Authors, applications.Author{
				ID: authorID.String(), Email: authorEmail, Name: authorName,
			})
		}
		items = append(items, app)
	}
	if err := rows.Err(); err != nil {
		return empty, fmt.Errorf("applications: list rows: %w", err)
	}

	rows.Close()
	if err := tx.Commit(ctx); err != nil {
		return empty, fmt.Errorf("applications: list snapshot commit: %w", err)
	}

	if req.IncludeNestingTiers {
		r.fillNestingTiers(ctx, s, items)
	}

	totalPages := total / pageSize
	if total%pageSize > 0 {
		totalPages++
	}
	return applications.ListResponse{
		Rows: items, Total: total, Page: page, PageSize: pageSize, TotalPages: totalPages, Facets: &facets,
	}, nil
}

const applicationColumns = `id, name, COALESCE(description, ''), COALESCE(icon, ''),
	owner_id, created_at, updated_at, to_jsonb(applications) ->> 'key'`

// applicationKeySQL reads the agent key (tenant 0283) through the row's JSON
// form, so it also holds on a tenant fixture whose applications table has no
// such column: the key is then absent.
func applicationKeySQL(alias string) string {
	return "to_jsonb(" + alias + ") ->> 'key'"
}

func scanApplication(row rowScanner, projectID string) (applications.Application, error) {
	var app applications.Application
	if err := row.Scan(
		&app.ID, &app.Name, &app.Description, &app.Icon,
		&app.OwnerID, &app.CreatedAt, &app.UpdatedAt, &app.Key,
	); err != nil {
		return applications.Application{}, err
	}
	// CreatedBy stays empty. It used to mirror OwnerID, which was true only
	// while every writer in this service put the caller user id into
	// `owner_id`. That column holds the owning PROJECT (#533), so the mirror
	// now says that a project created the agent. The author of a version is
	// application_versions.author_id, which the version reads carry.
	app.ProjectID = projectID
	return app, nil
}

func (r *ApplicationsRepo) Get(ctx context.Context, projectID, applicationID string) (applications.Application, error) {
	return getApplication(ctx, r.pool, projectID, applicationID)
}

func getApplication(ctx context.Context, q querier, projectID, applicationID string) (applications.Application, error) {
	s, err := tenantSchema(projectID)
	if err != nil {
		return applications.Application{}, err
	}
	if !isNumericRowID(applicationID) {
		return applications.Application{}, apierr.NotFound("application not found")
	}
	if err := refuseSystemApplication(ctx, q, s, applicationID); err != nil {
		return applications.Application{}, err
	}
	query := fmt.Sprintf(`SELECT `+applicationColumns+` FROM %s.applications WHERE id = $1`, s)
	app, err := scanApplication(q.QueryRow(ctx, query, applicationID), projectID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return applications.Application{}, apierr.NotFound("application not found")
		}
		return applications.Application{}, fmt.Errorf("applications: get: %w", err)
	}
	return app, nil
}

func (r *ApplicationsRepo) Create(ctx context.Context, req applications.CreateRequest) (applications.Application, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return applications.Application{}, fmt.Errorf("applications: create: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	app, err := createApplicationTx(ctx, tx, req)
	if err != nil {
		return applications.Application{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return applications.Application{}, fmt.Errorf("applications: create: commit: %w", err)
	}
	return app, nil
}

// createApplicationTx is the ONE create path of an agent: the applications
// row, its first version and its registry record, inside the caller's
// transaction. The create route (Create) and the workforce policy's
// automatic hire (agent_workforce_policy.go createHiredAgent, issue 1877)
// both write through it, so a change to how an agent is created reaches
// both.
func createApplicationTx(ctx context.Context, tx pgx.Tx, req applications.CreateRequest) (applications.Application, error) {
	s, err := tenantSchema(req.ProjectID)
	if err != nil {
		return applications.Application{}, err
	}
	if !req.AuthorID.ID().Valid() {
		return applications.Application{}, apierr.Unauthorized("an authenticated owner is required to create an application")
	}
	// `applications.owner_id` is the owning PROJECT and not the caller (#533).
	// This statement wrote the principal, which made the agent invisible to
	// every legacy read: the legacy runtime filters
	// `Application.owner_id == project_id`. The principal is the author of the
	// first version, below.
	ownerID, err := tenantschema.OwnerID(req.ProjectID)
	if err != nil {
		return applications.Application{}, err
	}
	if req.Config != nil {
		if err := rejectDerivedConfig(*req.Config); err != nil {
			return applications.Application{}, err
		}
	}
	if req.InitialVersion != nil {
		if err := rejectDerivedConfig(req.InitialVersion.Config); err != nil {
			return applications.Application{}, err
		}
	}

	query := fmt.Sprintf(`
		INSERT INTO %s.applications (name, description, icon, owner_id, meta, created_at, updated_at)
		VALUES ($1, $2, $3, $4, '{}'::jsonb, now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC')
		RETURNING `+applicationColumns, s)
	app, err := scanApplication(
		tx.QueryRow(ctx, query, req.Name, req.Description, req.Icon, ownerID.ID()),
		req.ProjectID,
	)
	if err != nil {
		return applications.Application{}, fmt.Errorf("applications: create: %w", err)
	}

	if req.InitialVersion != nil {
		version := *req.InitialVersion
		if !version.AuthorID.Valid() {
			version.AuthorID = req.AuthorID.ID()
		}
		created, err := insertVersion(ctx, tx, s, app.ID, version)
		if err != nil {
			return applications.Application{}, err
		}
		app.Versions = []applications.Version{created}
	}

	// ADR-0040 decision 1: a new agent has a registry record from its
	// creation, tier low, its author as the owner.
	if projectID, ok := guidText[objectids.ProjectID](req.ProjectID); ok {
		if applicationID, ok := guidText[objectids.ApplicationID](app.ID); ok {
			if err := EnsureRegistryTx(ctx, tx, projectID, applicationID, req.AuthorID.ID()); err != nil {
				return applications.Application{}, err
			}
		}
	}
	return app, nil
}

func (r *ApplicationsRepo) Update(ctx context.Context, req applications.UpdateRequest) (applications.Application, error) {
	return r.updateApplication(ctx, r.pool, req)
}

func (r *ApplicationsRepo) updateApplication(ctx context.Context, q querier, req applications.UpdateRequest) (applications.Application, error) {
	s, err := tenantSchema(req.ProjectID)
	if err != nil {
		return applications.Application{}, err
	}
	if !isNumericRowID(req.ApplicationID) {
		return applications.Application{}, apierr.NotFound("application not found")
	}

	if err := refuseSystemApplication(ctx, q, s, req.ApplicationID); err != nil {
		return applications.Application{}, err
	}
	setClauses := []string{}
	args := []any{}
	appendSet := func(column string, value any) {
		args = append(args, value)
		setClauses = append(setClauses, fmt.Sprintf("%s = $%d", column, len(args)))
	}
	if req.Name != nil {
		appendSet("name", *req.Name)
	}
	if req.Description != nil {
		appendSet("description", *req.Description)
	}
	if req.Icon != nil {
		appendSet("icon", *req.Icon)
	}
	if len(setClauses) == 0 {
		return getApplication(ctx, q, req.ProjectID, req.ApplicationID)
	}
	// Stamped in the SAME statement as the edit, never as a second write: a
	// timestamp that can fail on its own is a timestamp that is sometimes
	// wrong, and this one is the only answer the API has to "when did this
	// agent last change". It is appended AFTER the early return above, so a
	// request that changes nothing does not report a change.
	setClauses = append(setClauses, "updated_at = (now() AT TIME ZONE 'UTC')")

	args = append(args, req.ApplicationID)
	query := fmt.Sprintf(`UPDATE %s.applications SET %s WHERE id = $%d RETURNING `+applicationColumns,
		s, strings.Join(setClauses, ", "), len(args))
	app, err := scanApplication(q.QueryRow(ctx, query, args...), req.ProjectID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return applications.Application{}, apierr.NotFound("application not found")
		}
		return applications.Application{}, fmt.Errorf("applications: update: %w", err)
	}
	return app, nil
}

func (r *ApplicationsRepo) Delete(ctx context.Context, projectID, applicationID string) error {
	s, err := tenantSchema(projectID)
	if err != nil {
		return err
	}
	if !isNumericRowID(applicationID) {
		return apierr.NotFound("application not found")
	}
	if err := refuseSystemApplication(ctx, r.pool, s, applicationID); err != nil {
		return err
	}

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("applications: delete: begin: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	var lockedID string
	if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT id::text FROM %s.applications WHERE id = $1 FOR UPDATE`, s), applicationID).Scan(&lockedID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return apierr.NotFound("application not found")
		}
		return fmt.Errorf("applications: delete: lock: %w", err)
	}
	// The embedded sub-agent copies the agent's versions link go with it, in
	// this transaction. A hire (and a publish) writes one application with an
	// `embedded` version per nested agent, and nothing else deleted them: the
	// delete route refuses a copy that a parent still holds. So once a hired
	// agent was deleted, its copies stayed in the Workshop list for good, and
	// no Delete could remove them.
	copies, err := embeddedCopiesOf(ctx, tx, s, applicationID)
	if err != nil {
		return err
	}
	for _, copyID := range copies {
		if err := r.deleteApplicationRows(ctx, tx, s, projectID, copyID); err != nil {
			return err
		}
	}
	if err := r.deleteApplicationRows(ctx, tx, s, projectID, applicationID); err != nil {
		return err
	}
	// The skill versions the agent's publishes froze go with it (#3714).
	if err := PurgeUnreferencedFrozenSkillVersionsTx(ctx, tx, s, projectID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// deleteApplicationRows deletes one application and every row it owns, inside
// the caller's transaction.
func (r *ApplicationsRepo) deleteApplicationRows(ctx context.Context, tx pgx.Tx, s, projectID, applicationID string) error {
	// Imported tenants preserve non-cascading foreign keys. Delete owned rows
	// explicitly and atomically for both imported and native schemas.
	var applicationTools *string
	if err := tx.QueryRow(ctx, `SELECT to_regclass($1)::text`,
		s+".application_tools").Scan(&applicationTools); err != nil {
		return fmt.Errorf("applications: delete: probe application_tools: %w", err)
	}
	if applicationTools != nil {
		if _, err := tx.Exec(ctx, fmt.Sprintf(
			`DELETE FROM %s.application_tools WHERE application_version_id IN
				(SELECT id FROM %s.application_versions WHERE application_id = $1)`, s, s),
			applicationID); err != nil {
			return fmt.Errorf("applications: delete tools: %w", err)
		}
	}

	for _, child := range []struct{ table, column string }{
		{"application_variables", "application_version_id"},
		{"application_version_tag_association", "version_id"},
	} {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s.%s WHERE %s IN (SELECT id FROM %s.application_versions WHERE application_id = $1)`, s, child.table, child.column, s), applicationID); err != nil {
			return fmt.Errorf("applications: delete %s: %w", child.table, err)
		}
	}
	if err := deleteSubAgentReferencesOf(ctx, tx, s, applicationID); err != nil {
		return err
	}
	// The skill attachments of the versions. The table has no version foreign
	// key, so they outlived the agent, and the frozen skill versions a publish
	// pinned through them could never be purged (#3714).
	var skillMapping *string
	if err := tx.QueryRow(ctx, `SELECT to_regclass($1)::text`,
		s+".entity_skill_mapping").Scan(&skillMapping); err != nil {
		return fmt.Errorf("applications: delete: probe entity_skill_mapping: %w", err)
	}
	if skillMapping != nil {
		if _, err := tx.Exec(ctx, fmt.Sprintf(
			`DELETE FROM %[1]s.entity_skill_mapping WHERE entity_version_id IN (SELECT id FROM %[1]s.application_versions WHERE application_id = $1)`, s),
			applicationID); err != nil {
			return fmt.Errorf("applications: delete skill attachments: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s.application_versions WHERE application_id = $1`, s), applicationID); err != nil {
		return fmt.Errorf("applications: delete versions: %w", err)
	}

	ct, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s.applications WHERE id = $1`, s), applicationID)
	if err != nil {
		return fmt.Errorf("applications: delete: %w", err)
	}
	if ct.RowsAffected() == 0 {
		return apierr.NotFound("application not found")
	}
	// ADR-0042, issue 1658: the agent's memory outlives the agent for the
	// retention period. Record when it lost its agent, in this transaction.
	// The probe stays: tenant migrations are applied by elitea-migrate, not
	// at Main's boot, so a tenant may not carry tenant/0171 yet (a 42P01
	// inside this transaction would abort the delete). It names the
	// validated schema, not a hand-built one.
	hasOrphans, err := r.hasMemoryOrphans(ctx, pgxExecutor{queryer: tx}, s)
	if err != nil {
		return err
	}
	if hasOrphans {
		if _, err := tx.Exec(ctx, fmt.Sprintf(`
INSERT INTO %[1]s.agent_memory_orphans (application_id)
SELECT $1::uuid
WHERE EXISTS (SELECT 1 FROM %[1]s.agent_memory_entries WHERE application_id = $1::uuid)
   OR EXISTS (SELECT 1 FROM %[1]s.agent_memory_subject_optouts WHERE application_id = $1::uuid)
ON CONFLICT (application_id) DO NOTHING`, s), applicationID); err != nil {
			return fmt.Errorf("applications: delete: record the agent's memory orphan: %w", err)
		}
	}
	return nil
}

// embeddedCopyDepth bounds the walk the way embedSubAgentsRecursive bounds the
// copy it makes.
const embeddedCopyDepth = 6

// embeddedCopiesOf returns the applications that hold the embedded sub-agent
// copies applicationID's versions link, at every depth, deepest first. A copy
// is an application whose referenced version has `status = 'embedded'`. A
// copy that a version of some other application also references is left
// alone: it is not this agent's to delete.
func embeddedCopiesOf(ctx context.Context, tx pgx.Tx, s, applicationID string) ([]string, error) {
	rows, err := tx.Query(ctx, fmt.Sprintf(`
WITH RECURSIVE copies (app_id, depth) AS (
    SELECT $1::uuid, 0
    UNION
    SELECT child_version.application_id, copies.depth + 1
    FROM copies
    JOIN %[1]s.application_versions AS parent_version ON parent_version.application_id = copies.app_id
    JOIN %[1]s.entity_tool_mapping AS mapping
      ON mapping.entity_version_id = parent_version.id AND mapping.entity_type = 'agent'
    JOIN %[1]s.elitea_tools AS tool ON tool.id = mapping.tool_id AND tool.type = 'application'
    JOIN %[1]s.application_versions AS child_version
      ON child_version.status = 'embedded'
     AND child_version.id::text = %[3]s
     AND child_version.application_id::text = tool.settings->>'application_id'
    WHERE copies.depth < %[2]d
), doomed AS (
    SELECT app_id, max(depth) AS depth FROM copies GROUP BY app_id
)
SELECT doomed.app_id::text
FROM doomed
WHERE doomed.depth > 0 AND doomed.app_id <> $1::uuid
  AND NOT EXISTS (
    SELECT 1
    FROM %[1]s.elitea_tools AS tool
    JOIN %[1]s.entity_tool_mapping AS mapping ON mapping.tool_id = tool.id AND mapping.entity_type = 'agent'
    JOIN %[1]s.application_versions AS holder ON holder.id = mapping.entity_version_id
    WHERE tool.type = 'application'
      AND tool.settings->>'application_id' = doomed.app_id::text
      AND holder.application_id NOT IN (SELECT app_id FROM doomed))
ORDER BY doomed.depth DESC, doomed.app_id`, s, embeddedCopyDepth, ApplicationToolSettingsVersionSQL), applicationID)
	if err != nil {
		return nil, fmt.Errorf("applications: delete: read the embedded copies: %w", err)
	}
	defer rows.Close()
	var copies []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("applications: delete: read the embedded copies: %w", err)
		}
		copies = append(copies, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("applications: delete: read the embedded copies: %w", err)
	}
	return copies, nil
}

// deleteSubAgentReferencesOf removes the sub-agent references the versions of
// one application hold, and each reference row nothing maps once they are
// gone. The toolkits the agent used are project rows and stay.
func deleteSubAgentReferencesOf(ctx context.Context, tx pgx.Tx, s, applicationID string) error {
	rows, err := tx.Query(ctx, fmt.Sprintf(`
DELETE FROM %[1]s.entity_tool_mapping AS mapping
USING %[1]s.elitea_tools AS tool
WHERE mapping.tool_id = tool.id AND tool.type = 'application' AND mapping.entity_type = 'agent'
  AND mapping.entity_version_id IN (SELECT id FROM %[1]s.application_versions WHERE application_id = $1)
RETURNING tool.id`, s), applicationID)
	if err != nil {
		return fmt.Errorf("applications: delete sub-agent references: %w", err)
	}
	var toolIDs []objectids.ToolkitID
	for rows.Next() {
		var id objectids.ToolkitID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return fmt.Errorf("applications: delete sub-agent references: %w", err)
		}
		toolIDs = append(toolIDs, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("applications: delete sub-agent references: %w", err)
	}
	if len(toolIDs) == 0 {
		return nil
	}
	// A second statement: a data-modifying CTE's outer query reads the
	// pre-delete snapshot and would still see the mappings removed above.
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
DELETE FROM %[1]s.elitea_tools AS tool
WHERE tool.id = ANY($1)
  AND NOT EXISTS (SELECT 1 FROM %[1]s.entity_tool_mapping AS other WHERE other.tool_id = tool.id)`, s), toolIDs); err != nil {
		return fmt.Errorf("applications: delete orphaned sub-agent references: %w", err)
	}
	return nil
}

func (r *ApplicationsRepo) GetVersion(ctx context.Context, projectID, applicationID, versionID string) (applications.Version, error) {
	s, err := tenantSchema(projectID)
	if err != nil {
		return applications.Version{}, err
	}
	if !isNumericRowID(applicationID) || !isNumericRowID(versionID) {
		return applications.Version{}, apierr.NotFound("version not found")
	}
	if err := refuseSystemApplication(ctx, r.pool, s, applicationID); err != nil {
		return applications.Version{}, versionRefusal(err)
	}
	query := fmt.Sprintf(`SELECT `+versionColumns+`
		FROM %s.application_versions v
		JOIN %s.applications a ON a.id = v.application_id
		WHERE v.application_id = $1 AND v.id = $2`, s, s)
	ver, err := scanVersion(r.pool.QueryRow(ctx, query, applicationID, versionID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return applications.Version{}, apierr.NotFound("version not found")
		}
		return applications.Version{}, fmt.Errorf("applications: get version: %w", err)
	}
	return ver, nil
}

func (r *ApplicationsRepo) ListVersions(ctx context.Context, projectID, applicationID string) ([]applications.Version, error) {
	s, err := tenantSchema(projectID)
	if err != nil {
		return nil, err
	}
	if !isNumericRowID(applicationID) {
		return []applications.Version{}, nil
	}
	if err := refuseSystemApplication(ctx, r.pool, s, applicationID); err != nil {
		if apiErr := (*apierr.APIError)(nil); errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
			return []applications.Version{}, nil
		}
		return nil, err
	}
	query := fmt.Sprintf(`SELECT `+versionColumns+`
		FROM %s.application_versions v
		JOIN %s.applications a ON a.id = v.application_id
		WHERE v.application_id = $1
		ORDER BY v.created_at DESC, v.id DESC`, s, s)

	rows, err := r.pool.Query(ctx, query, applicationID)
	if err != nil {
		return nil, fmt.Errorf("applications: list versions: %w", err)
	}
	defer rows.Close()

	versions := []applications.Version{}
	for rows.Next() {
		ver, err := scanVersion(rows)
		if err != nil {
			return nil, fmt.Errorf("applications: list versions scan: %w", err)
		}
		versions = append(versions, ver)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("applications: list versions rows: %w", err)
	}
	return versions, nil
}

func (r *ApplicationsRepo) CreateVersion(ctx context.Context, projectID, applicationID string, v applications.Version) (applications.Version, error) {
	s, err := tenantSchema(projectID)
	if err != nil {
		return applications.Version{}, err
	}
	if !isNumericRowID(applicationID) {
		return applications.Version{}, apierr.NotFound("application not found")
	}
	if err := refuseSystemApplication(ctx, r.pool, s, applicationID); err != nil {
		return applications.Version{}, err
	}
	if err := rejectDerivedConfig(v.Config); err != nil {
		return applications.Version{}, err
	}
	if !v.AuthorID.Valid() {
		return applications.Version{}, apierr.Unauthorized("an authenticated author is required to create a version")
	}
	// A new version of an installed agent would let its definition drift
	// (ADR-0051); every caller, the REST route and the internal tool, ends here.
	if marketplace.IsInstalledApplication(ctx, r.pool, s, applicationID) {
		return applications.Version{}, apierr.Conflict(marketplace.ReadOnlyMessage)
	}
	if !v.CopySkillsFromVersionID.Valid() && !v.CopyToolsFromVersionID.Valid() {
		return insertVersion(ctx, r.pool, s, applicationID, v)
	}
	project, err := parseProjectID(projectID)
	if err != nil {
		return applications.Version{}, err
	}
	var created applications.Version
	err = tenant.NewExecutor(r.pool).WithinTx(ctx, tenant.Project{ID: project}, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		created, err = insertVersion(ctx, tx, s, applicationID, v)
		if err != nil {
			return err
		}
		if v.CopySkillsFromVersionID.Valid() {
			if _, err = sqlcgen.New(tx).CopyApplicationVersionSkills(ctx, sqlcgen.CopyApplicationVersionSkillsParams{
				SourceVersionID: objectids.ApplicationVersionID(v.CopySkillsFromVersionID),
				TargetVersionID: mustGUIDText[objectids.ApplicationVersionID](created.ID),
			}); err != nil {
				return err
			}
			// A version made from a PUBLISHED one is a draft: it follows the
			// live skills, not the copies frozen at the publish (#3714).
			targetID, ok := guidText[objectids.ApplicationVersionID](created.ID)
			if !ok {
				return fmt.Errorf("applications: create version: id %q is not a GUID", created.ID)
			}
			if err := ThawSkillAttachmentsTx(ctx, tx, s, targetID); err != nil {
				return err
			}
		}
		if v.CopyToolsFromVersionID.Valid() {
			if err := r.copyVersionTools(ctx, tx, s, v.CopyToolsFromVersionID, created.ID); err != nil {
				return err
			}
			return checkCreatedVersionComposition(ctx, tx, s, applicationID, created.ID)
		}
		return nil
	})
	if refusal := applicationcomposition.Refusal(err); refusal != nil {
		return applications.Version{}, refusal
	}
	if err != nil {
		return applications.Version{}, fmt.Errorf("applications: create version with skills: %w", err)
	}
	return created, nil
}

// checkCreatedVersionComposition walks a version that copied its source's
// attachments (copy_tools_from_version_id) as a root of its own kind, inside
// the create transaction (#3542). The copy carries the source's agents and
// pipelines, and the new version may be of another kind: a pipeline runs only
// the attachments its Agent nodes name, while an agent runs every attachment,
// so a chain the pipeline holds without running it can pass the tier limit
// under an agent copy. Nothing attaches
// a version that did not exist before this transaction, so there are no
// ancestors to walk. A refusal rolls the whole create back.
func checkCreatedVersionComposition(ctx context.Context, tx pgx.Tx, schema, applicationID, versionID string) error {
	appID, appOK := guidText[objectids.ApplicationID](applicationID)
	verID, verOK := guidText[objectids.ApplicationVersionID](versionID)
	if !appOK || !verOK {
		return apierr.NotFound("version not found")
	}
	root := applicationcomposition.Identity{ApplicationID: appID, VersionID: verID}
	err := applicationcomposition.Check(ctx, NewCompositionSource(tx, schema), root, nil)
	if refusal := applicationcomposition.Refusal(err); refusal != nil {
		return refusal
	}
	if err != nil {
		return fmt.Errorf("applications: create version composition: %w", err)
	}
	return nil
}

// copyVersionTools copies the toolkit and tool bindings of one version onto
// another version of the SAME application. The join on application_id is the
// ownership check: a source from another application (or project) matches no
// row and copies nothing. entity_type, selected_tools and, where the tenant
// has it, entity_id ride along as publish does
// (internal/api/v2/eliteacore/publish_core.go). entity_id arrives with tenant
// migration 0125, which an older tenant may not have run yet — the same shape
// check the MCP version backup makes (internal/api/v2/mcp/internal_applications_version.go).
func (r *ApplicationsRepo) copyVersionTools(ctx context.Context, tx pgx.Tx, schema string, sourceVersionID objectids.ApplicationVersionID, targetVersionID string) error {
	hasEntityID, err := r.hasEntityToolID(ctx, pgxExecutor{queryer: tx}, schema)
	if err != nil {
		return err
	}
	columns, values := "entity_version_id, entity_type, tool_id, selected_tools, keep_ready, created_at",
		"target.id, mapping.entity_type, mapping.tool_id, mapping.selected_tools, mapping.keep_ready, now() AT TIME ZONE 'UTC'"
	if hasEntityID {
		columns, values = "entity_version_id, entity_id, entity_type, tool_id, selected_tools, keep_ready, created_at",
			"target.id, mapping.entity_id, mapping.entity_type, mapping.tool_id, mapping.selected_tools, mapping.keep_ready, now() AT TIME ZONE 'UTC'"
	}
	_, err = tx.Exec(ctx, fmt.Sprintf(`
		INSERT INTO %s.entity_tool_mapping (%s)
		SELECT %s
		FROM %s.application_versions AS source
		JOIN %s.application_versions AS target ON target.application_id = source.application_id
		JOIN %s.entity_tool_mapping AS mapping ON mapping.entity_version_id = source.id
		WHERE source.id = $1::uuid AND target.id = $2::uuid AND source.id <> target.id`,
		schema, columns, values, schema, schema, schema), sourceVersionID, targetVersionID)
	return err
}

// querier is the subset of pgxpool.Pool / pgx.Tx insertVersion needs, so the
// same statement runs inside Create's transaction and standalone.
type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func insertVersion(ctx context.Context, q querier, s, applicationID string, v applications.Version) (applications.Version, error) {
	name := v.Name
	if name == "" {
		name = defaultVersionName
	}
	agentType := v.AgentType
	if agentType == "" {
		agentType = defaultAgentType
	}
	status := v.Status
	if status == "" {
		status = "draft"
	}
	if agentType == pipelineAgentType {
		if err := pipelinelimits.Check(v.Instructions); err != nil {
			return applications.Version{}, err
		}
		if err := checkHTTPActionOperationsForSchema(ctx, q, s, v.Instructions); err != nil {
			return applications.Version{}, err
		}
		if err := checkDBActionOperationsForSchema(ctx, q, s, v.Instructions); err != nil {
			return applications.Version{}, err
		}
	}
	llmJSON, err := encodeJSONObject(v.LLMSettings)
	if err != nil {
		return applications.Version{}, err
	}
	startersJSON, err := encodeJSONArray(v.ConversationStarters)
	if err != nil {
		return applications.Version{}, err
	}
	metaJSON, err := encodeJSONObject(v.Meta)
	if err != nil {
		return applications.Version{}, err
	}
	pipelineSettingsJSON, err := encodeJSONObject(v.PipelineSettings)
	if err != nil {
		return applications.Version{}, err
	}

	// The INSERT ... RETURNING is wrapped in a CTE so the read projection —
	// which needs the owning applications row for is_default — is the same
	// SQL as GetVersion's.
	// `touched` stamps the OWNING agent, in the same statement. A new version
	// is a change to the agent, and applications.updated_at is what a client
	// sorting by "last modified" reads. It is a CTE and not a second Exec so
	// the two cannot disagree, and the SELECT below still reads the
	// pre-statement `a` row (a data-modifying CTE is invisible to the rest of
	// the query) — which is right: the version projection carries the
	// version's own fields, not the agent's timestamp.
	query := fmt.Sprintf(`
		WITH v AS (
			INSERT INTO %s.application_versions
				(application_id, name, status, author_id, agent_type, instructions,
				 welcome_message, llm_settings, conversation_starters, meta, pipeline_settings, soul, avatar_pack, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9::jsonb, $10::jsonb, $11::jsonb, $12::jsonb, $13::jsonb, now() AT TIME ZONE 'UTC')
			RETURNING *
		), touched AS (
			UPDATE %s.applications SET updated_at = (now() AT TIME ZONE 'UTC')
			WHERE id = (SELECT application_id FROM v)
		)
		SELECT `+versionColumns+` FROM v JOIN %s.applications a ON a.id = v.application_id`, s, s, s)

	ver, err := scanVersion(q.QueryRow(ctx, query,
		applicationID, name, status, v.AuthorID, agentType, v.Instructions,
		v.WelcomeMessage, llmJSON, startersJSON, metaJSON, pipelineSettingsJSON, soulParameter(v.Soul),
		soulParameter(v.AvatarPack),
	))
	if err != nil {
		return applications.Version{}, fmt.Errorf("applications: create version: %w", err)
	}
	return ver, nil
}

// UpdateVersion saves one version and appends its revision
// (version_revisions.go) in one transaction.
func (r *ApplicationsRepo) UpdateVersion(ctx context.Context, projectID, applicationID, versionID string, v applications.Version) (applications.Version, error) {
	if _, err := tenantSchema(projectID); err != nil {
		return applications.Version{}, err
	}
	project, err := parseProjectID(projectID)
	if err != nil {
		return applications.Version{}, apierr.BadRequest("invalid project id")
	}
	var ver applications.Version
	err = tenant.NewExecutor(r.pool).WithinTx(ctx, tenant.Project{ID: project}, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		ver, err = r.updateVersion(ctx, tx, projectID, applicationID, versionID, v)
		return err
	})
	if err != nil {
		return applications.Version{}, err
	}
	return ver, nil
}

// UpdateWithVersion writes the application fields and the nested version in
// one transaction: a refusal or failure of either write rolls back both, so a
// request that answers an error changes nothing.
func (r *ApplicationsRepo) UpdateWithVersion(ctx context.Context, req applications.UpdateRequest, versionID string, v applications.Version) (applications.Application, applications.Version, error) {
	project, err := parseProjectID(req.ProjectID)
	if err != nil {
		return applications.Application{}, applications.Version{}, err
	}
	var app applications.Application
	var ver applications.Version
	err = tenant.NewExecutor(r.pool).WithinTx(ctx, tenant.Project{ID: project}, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if app, err = r.updateApplication(ctx, tx, req); err != nil {
			return err
		}
		ver, err = r.updateVersion(ctx, tx, req.ProjectID, req.ApplicationID, versionID, v)
		return err
	})
	if err != nil {
		return applications.Application{}, applications.Version{}, err
	}
	return app, ver, nil
}

func (r *ApplicationsRepo) updateVersion(ctx context.Context, q relationReader, projectID, applicationID, versionID string, v applications.Version) (applications.Version, error) {
	s, err := tenantSchema(projectID)
	if err != nil {
		return applications.Version{}, err
	}
	if !isNumericRowID(applicationID) || !isNumericRowID(versionID) {
		return applications.Version{}, apierr.NotFound("version not found")
	}
	if err := refuseSystemApplication(ctx, q, s, applicationID); err != nil {
		return applications.Version{}, versionRefusal(err)
	}
	if err := rejectDerivedConfig(v.Config); err != nil {
		return applications.Version{}, err
	}
	if v.Present.Instructions || v.Instructions != "" {
		if err := checkPipelineInstructions(ctx, q, s, applicationID, versionID, v); err != nil {
			return applications.Version{}, err
		}
		if err := checkVersionComposition(ctx, q, s, applicationID, versionID, v.AgentType, v.Instructions, true); err != nil {
			return applications.Version{}, err
		}
	} else if v.AgentType == pipelineAgentType {
		instructions, err := checkStoredPipelineInstructions(ctx, q, s, applicationID, versionID)
		if err != nil {
			return applications.Version{}, err
		}
		if err := checkVersionComposition(ctx, q, s, applicationID, versionID, v.AgentType, instructions, false); err != nil {
			return applications.Version{}, err
		}
	} else if v.AgentType != "" {
		if err := checkVersionComposition(ctx, q, s, applicationID, versionID, v.AgentType, "", false); err != nil {
			return applications.Version{}, err
		}
	}

	setClauses := []string{}
	args := []any{}
	appendSet := func(clause string, value any) {
		args = append(args, value)
		setClauses = append(setClauses, fmt.Sprintf(clause, len(args)))
	}
	// Presence, not emptiness, decides whether a string column joins the SET
	// list. The `|| value != ""` half keeps every caller that fills the value
	// without setting the flag; the flag half is what lets an explicit ""
	// CLEAR the column. Before #824 the test was emptiness alone, so clearing
	// a welcome message answered 201 and read the old text back.
	if v.Present.Name || v.Name != "" {
		appendSet("name = $%d", v.Name)
	}
	if v.Present.AgentType || v.AgentType != "" {
		appendSet("agent_type = $%d", v.AgentType)
	}
	if v.Present.Instructions || v.Instructions != "" {
		appendSet("instructions = $%d", v.Instructions)
	}
	if v.Present.WelcomeMessage || v.WelcomeMessage != "" {
		appendSet("welcome_message = $%d", v.WelcomeMessage)
	}
	// ADR-0050 decision 1a: the soul replaces whole; null clears it. The
	// HTTP layer has checked it against AgentSoulV1.
	if v.Present.Soul || v.Soul != nil {
		appendSet("soul = $%d::jsonb", soulParameter(v.Soul))
	}
	// ADR-0050 decision 6: the avatar pack replaces whole; null clears it.
	// The HTTP layer has checked it (agentmedia.NormalizePack) and put its
	// still into meta.icon_meta, which the meta merge below writes.
	if v.Present.AvatarPack || v.AvatarPack != nil {
		appendSet("avatar_pack = $%d::jsonb", soulParameter(v.AvatarPack))
	}
	if v.LLMSettings != nil {
		encoded, err := encodeJSONObject(v.LLMSettings)
		if err != nil {
			return applications.Version{}, err
		}
		appendSet("llm_settings = $%d::jsonb", encoded)
	}
	if v.ConversationStarters != nil {
		encoded, err := encodeJSONArray(v.ConversationStarters)
		if err != nil {
			return applications.Version{}, err
		}
		appendSet("conversation_starters = $%d::jsonb", encoded)
	}
	// `meta` MERGES, key by key. Every other jsonb column above replaces,
	// and this one used to as well — `meta = $n::jsonb`, a whole-column
	// overwrite.
	//
	// WHY THE DIFFERENCE. `meta` is not one feature's object. It is a bag of
	// independent keys, each written by a different part of the product and
	// read by a different one:
	//
	//	step_limit         the number the Rust runtime admits an agent on
	//	icon_meta          the agent's icon
	//	internal_tools     the built-in tools the version enables
	//	variables          the version's variables (they have no column)
	//	parent_entity_id   ┐
	//	parent_project_id  ├ the fork provenance
	//	parent_author_id   ┘
	//
	// NO client sends the whole bag. The agent editor's own draft models
	// exactly two of those keys (apps/elitea-web/src/entities/
	// application-form/model/initialValues.ts: `{step_limit,
	// internal_tools}`), and the HTTP layer synthesises a one-key
	// `{"variables": …}` for a body that carries `variables` and no `meta`
	// at all. Under the replace, an ordinary save therefore wrote a two-key
	// or one-key object over a six-key column and every absent key was
	// destroyed — silently, behind a 201. `step_limit` is one of the four
	// gates a stored agent must pass to be admitted by the Rust runtime, so
	// editing an agent's variables could make it unrunnable.
	//
	// A merge cannot express "delete this key", and nothing needs to: every
	// key above is owned by the feature that writes it, and a feature clears
	// its own key by sending an empty value for it (`{"variables": []}`
	// still replaces the whole array, because the merge is over TOP-LEVEL
	// keys). The concatenation happens inside the UPDATE, so the read and
	// the write are one statement and two concurrent saves cannot interleave
	// a read-modify-write.
	if v.Meta != nil {
		encoded, err := encodeJSONObject(v.Meta)
		if err != nil {
			return applications.Version{}, err
		}
		// A stored sandbox switch goes with the save on a deployment without one (#3751).
		appendSet("meta = "+internaltools.StripSQL("COALESCE(meta, '{}'::jsonb) || $%[1]d::jsonb"), encoded)
	}
	if v.PipelineSettings != nil {
		encoded, err := encodeJSONObject(v.PipelineSettings)
		if err != nil {
			return applications.Version{}, err
		}
		appendSet("pipeline_settings = $%d::jsonb", encoded)
	}
	if len(setClauses) == 0 {
		return r.GetVersion(ctx, projectID, applicationID, versionID)
	}

	// The state this save changes, read under the row lock: the baseline of
	// the version's first revision (version_revisions.go).
	before, err := readVersionRevisionState(ctx, q, s, applicationID, versionID, true)
	if errors.Is(err, errVersionRevisionStateMissing) {
		return applications.Version{}, apierr.NotFound("version not found")
	}
	if err != nil {
		return applications.Version{}, fmt.Errorf("applications: update version: %w", err)
	}
	// A published or embedded version is a release's row: it is never edited
	// in place, by this path or by the application save that nests a
	// version (UpdateWithVersion), which used to skip the HTTP guard.
	if status, _ := before["status"].(string); status == "published" || status == "embedded" {
		return applications.Version{}, apierr.BadRequest("Published version can not be updated. Unpublish first.")
	}

	// A save that names the instructions it read is refused when they are not
	// the stored ones any more. `before` was read under the version's row lock,
	// in this transaction, so nothing can change them between the check and the
	// write: a newer edit is never overwritten.
	stored, _ := before["instructions"].(string)
	if !applications.InstructionsMatchDigest(stored, v.ExpectedInstructionsSHA256) {
		return applications.Version{}, &apierr.APIError{
			Status: http.StatusConflict, Code: "version_instructions_changed", Message: applications.InstructionsChangedMessage,
		}
	}

	args = append(args, applicationID, versionID)
	// …and the owning agent's `updated_at`, for the reason insertVersion
	// stamps it: a version save IS the save a user made to the agent.
	query := fmt.Sprintf(`
		WITH v AS (
			UPDATE %s.application_versions SET %s
			WHERE application_id = $%d AND id = $%d
			RETURNING *
		), touched AS (
			UPDATE %s.applications SET updated_at = (now() AT TIME ZONE 'UTC')
			WHERE id = (SELECT application_id FROM v)
		)
		SELECT `+versionColumns+` FROM v JOIN %s.applications a ON a.id = v.application_id`,
		s, strings.Join(setClauses, ", "), len(args)-1, len(args), s, s)

	ver, err := scanVersion(q.QueryRow(ctx, query, args...))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return applications.Version{}, apierr.NotFound("version not found")
		}
		// Text PostgreSQL cannot store (a NUL byte) is the client's input, not a server fault.
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "22021" {
			return applications.Version{}, apierr.BadRequest("the version contains a character that cannot be stored")
		}
		return applications.Version{}, fmt.Errorf("applications: update version: %w", err)
	}
	// Every save appends its revision in the same transaction (ADR-0040
	// decision 2): the in-place UPDATE above no longer loses who changed
	// what, and when.
	after, err := readVersionRevisionState(ctx, q, s, applicationID, versionID, false)
	if err != nil {
		return applications.Version{}, fmt.Errorf("applications: update version: %w", err)
	}
	project, _ := parseProjectID(projectID)
	application := mustGUIDText[objectids.ApplicationID](applicationID)
	version := mustGUIDText[objectids.ApplicationVersionID](versionID)
	if err := appendVersionRevision(ctx, q, project, application, version, before, after, v.EditorID); err != nil {
		return applications.Version{}, fmt.Errorf("applications: update version: %w", err)
	}
	return ver, nil
}

// checkPipelineInstructions refuses a write of pipeline instructions above the
// shared save-time bounds (pipelinelimits). Only a write that carries
// instructions is checked, so a version already stored above the bound stays
// editable in its other fields and keeps loading.
//
// The bound is tested before the agent type is known, because it needs no
// database; the stored type is read only when the text is over a bound and the
// request does not name one, so an ordinary agent save costs no extra query. An
// over-bound text for a version that does not exist is a 404, not a guess.
func checkPipelineInstructions(ctx context.Context, q querier, schema, applicationID, versionID string, v applications.Version) error {
	refusal := pipelinelimits.Check(v.Instructions)
	httpOps, httpOpsErr := pipelinelimits.HTTPNodeOperations(v.Instructions)
	dbOps, dbOpsErr := pipelinelimits.DBNodeOperations(v.Instructions)
	if refusal == nil && httpOpsErr == nil && len(httpOps) == 0 && dbOpsErr == nil && len(dbOps) == 0 {
		return nil
	}
	agentType := v.AgentType
	if agentType == "" {
		err := q.QueryRow(ctx, fmt.Sprintf(
			`SELECT COALESCE(agent_type, '') FROM %s.application_versions WHERE application_id = $1 AND id = $2`, schema),
			applicationID, versionID).Scan(&agentType)
		if errors.Is(err, pgx.ErrNoRows) {
			return apierr.NotFound("version not found")
		}
		if err != nil {
			return fmt.Errorf("applications: update version: agent type: %w", err)
		}
	}
	if agentType != pipelineAgentType {
		return nil
	}
	if refusal != nil {
		return refusal
	}
	if httpOpsErr != nil {
		return httpOpsErr
	}
	if err := checkHTTPActionOperationRefs(ctx, q, schema, httpOps); err != nil {
		return err
	}
	if dbOpsErr != nil {
		return dbOpsErr
	}
	return checkDBActionOperationRefs(ctx, q, schema, dbOps)
}

// CheckHTTPActionOperations verifies that every `type: http` node in a
// pipeline references an existing, enabled rule in the owning project.
// Pipelines without HTTP nodes make zero database queries.
func CheckHTTPActionOperations(ctx context.Context, q querier, projectID objectids.ProjectID, instructions string) error {
	ops, err := pipelinelimits.HTTPNodeOperations(instructions)
	if err != nil || len(ops) == 0 {
		return err
	}
	return checkHTTPActionOperationRefsForProject(ctx, q, projectID, ops)
}

func checkHTTPActionOperationsForSchema(ctx context.Context, q querier, schema, instructions string) error {
	ops, err := pipelinelimits.HTTPNodeOperations(instructions)
	if err != nil || len(ops) == 0 {
		return err
	}
	return checkHTTPActionOperationRefs(ctx, q, schema, ops)
}

func checkHTTPActionOperationRefs(ctx context.Context, q querier, schema string, ops []pipelinelimits.HTTPNodeOperation) error {
	projectText, ok := tenantschema.ProjectID(schema)
	projectID, valid := guidText[objectids.ProjectID](projectText)
	if !ok || !valid {
		return apierr.BadRequest("invalid project id")
	}
	return checkHTTPActionOperationRefsForProject(ctx, q, projectID, ops)
}

func checkHTTPActionOperationRefsForProject(ctx context.Context, q querier, projectID objectids.ProjectID, ops []pipelinelimits.HTTPNodeOperation) error {
	seen := make(map[string]bool, len(ops))
	for _, ref := range ops {
		if seen[ref.Operation] {
			continue
		}
		var enabled bool
		err := q.QueryRow(ctx,
			`SELECT enabled FROM elitea_runtime.http_action_rules WHERE project_id = $1 AND name = $2`,
			projectID, ref.Operation,
		).Scan(&enabled)
		if errors.Is(err, pgx.ErrNoRows) {
			return pipelinelimits.UnknownHTTPOperationRefusal(ref.NodeID, ref.Operation)
		}
		if err != nil {
			return fmt.Errorf("applications: check http action rule %q: %w", ref.Operation, err)
		}
		if !enabled {
			return pipelinelimits.DisabledHTTPOperationRefusal(ref.NodeID, ref.Operation)
		}
		seen[ref.Operation] = true
	}
	return nil
}

// CheckDBActionOperations verifies that every `type: db` node in a pipeline
// references an existing, enabled DB action rule in the owning project, obeys
// the rule's mode ceiling, and passes dialect-aware SQL admission.
// Pipelines without DB nodes make zero database queries.
func CheckDBActionOperations(ctx context.Context, q querier, projectID objectids.ProjectID, instructions string) error {
	ops, err := pipelinelimits.DBNodeOperations(instructions)
	if err != nil || len(ops) == 0 {
		return err
	}
	return checkDBActionOperationRefsForProject(ctx, q, projectID, ops)
}

func checkDBActionOperationsForSchema(ctx context.Context, q querier, schema, instructions string) error {
	ops, err := pipelinelimits.DBNodeOperations(instructions)
	if err != nil || len(ops) == 0 {
		return err
	}
	return checkDBActionOperationRefs(ctx, q, schema, ops)
}

func checkDBActionOperationRefs(ctx context.Context, q querier, schema string, ops []pipelinelimits.DBNodeOperation) error {
	projectText, ok := tenantschema.ProjectID(schema)
	projectID, valid := guidText[objectids.ProjectID](projectText)
	if !ok || !valid {
		return apierr.BadRequest("invalid project id")
	}
	return checkDBActionOperationRefsForProject(ctx, q, projectID, ops)
}

func checkDBActionOperationRefsForProject(ctx context.Context, q querier, projectID objectids.ProjectID, ops []pipelinelimits.DBNodeOperation) error {
	type cachedRule struct {
		dialect string
		mode    string
		enabled bool
	}
	cache := make(map[string]cachedRule, len(ops))
	for _, ref := range ops {
		rule, found := cache[ref.Operation]
		if !found {
			err := q.QueryRow(ctx,
				`SELECT dialect, mode, enabled FROM elitea_runtime.db_action_rules WHERE project_id = $1 AND name = $2`,
				projectID, ref.Operation,
			).Scan(&rule.dialect, &rule.mode, &rule.enabled)
			if errors.Is(err, pgx.ErrNoRows) {
				return pipelinelimits.UnknownDBOperationRefusal(ref.NodeID, ref.Operation)
			}
			if err != nil {
				return fmt.Errorf("applications: check db action rule %q: %w", ref.Operation, err)
			}
			cache[ref.Operation] = rule
		}
		if !rule.enabled {
			return pipelinelimits.DisabledDBOperationRefusal(ref.NodeID, ref.Operation)
		}
		if err := pipelinelimits.ValidateDBNodeAgainstRule(ref, rule.dialect, rule.mode); err != nil {
			return err
		}
	}
	return nil
}

// CheckVersionComposition is checkVersionComposition for the other writers of
// a version (the internal MCP update and instruction patch), inside their
// transaction: a refusal is an *apierr.APIError (applicationcomposition.Refusal).
func CheckVersionComposition(ctx context.Context, q relationReader, schema string, applicationID objectids.ApplicationID, versionID objectids.ApplicationVersionID, agentType, instructions string, instructionsWritten bool) error {
	return checkVersionComposition(ctx, q, schema, applicationID.String(), versionID.String(),
		agentType, instructions, instructionsWritten)
}

// checkVersionComposition refuses a version write whose result would break a
// composition bound the Worker enforces (FU-244): the version is walked as it
// is about to be stored (its kind, its pipeline Agent nodes) with its stored
// attachments, and so is every version that attaches it (CheckWithAncestors). Only a write that changes the kind or writes pipeline
// instructions is walked, so an ordinary agent save never pays for it.
// instructionsWritten says whether instructions is the body's new text or the
// stored text of a kind switch.
func checkVersionComposition(ctx context.Context, q relationReader, schema, applicationID, versionID, agentType, instructions string, instructionsWritten bool) error {
	appID, appOK := guidText[objectids.ApplicationID](applicationID)
	verID, verOK := guidText[objectids.ApplicationVersionID](versionID)
	if !appOK || !verOK {
		return apierr.NotFound("version not found")
	}
	source := NewCompositionSource(q, schema)
	id := applicationcomposition.Identity{ApplicationID: appID, VersionID: verID}
	stored, ok, err := source.Version(ctx, id)
	if err != nil {
		return fmt.Errorf("applications: update version: %w", err)
	}
	if !ok {
		return nil
	}
	kind := stored.Kind
	if agentType == pipelineAgentType {
		kind = applicationcomposition.KindPipeline
	} else if agentType != "" {
		kind = applicationcomposition.KindAgent
	}
	if kind == stored.Kind && (!instructionsWritten || kind != applicationcomposition.KindPipeline) {
		return nil
	}
	saved := stored
	saved.Kind = kind
	saved.AgentNodes, saved.StaticPause = nil, false
	if kind == applicationcomposition.KindPipeline {
		saved.AgentNodes, saved.StaticPause, saved.ParallelNode, saved.LLMBranches = applicationcomposition.ReadPipeline(instructions)
	}
	err = applicationcomposition.CheckWithAncestors(ctx, source, id, &saved)
	if refusal := applicationcomposition.Refusal(err); refusal != nil {
		return refusal
	}
	if err != nil {
		return fmt.Errorf("applications: update version: %w", err)
	}
	return nil
}

// checkStoredPipelineInstructions bounds the instructions a version already
// stores when a request turns it into a pipeline without sending new ones, so
// a type change cannot store an over-bound pipeline. Only the length crosses
// the wire for an over-size text; an in-bound text is read to count its nodes.
func checkStoredPipelineInstructions(ctx context.Context, q querier, schema, applicationID, versionID string) (string, error) {
	var size int
	var instructions string
	err := q.QueryRow(ctx, fmt.Sprintf(
		`SELECT octet_length(COALESCE(instructions, '')),
		        CASE WHEN octet_length(COALESCE(instructions, '')) <= $3 THEN COALESCE(instructions, '') ELSE '' END
		   FROM %s.application_versions WHERE application_id = $1 AND id = $2`, schema),
		applicationID, versionID, pipelinelimits.MaxInstructionsBytes).Scan(&size, &instructions)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", apierr.NotFound("version not found")
	}
	if err != nil {
		return "", fmt.Errorf("applications: update version: stored instructions: %w", err)
	}
	if size > pipelinelimits.MaxInstructionsBytes {
		return "", pipelinelimits.ErrInstructionsTooLarge
	}
	if err := pipelinelimits.Check(instructions); err != nil {
		return "", err
	}
	if err := checkHTTPActionOperationsForSchema(ctx, q, schema, instructions); err != nil {
		return "", err
	}
	if err := checkDBActionOperationsForSchema(ctx, q, schema, instructions); err != nil {
		return "", err
	}
	return instructions, nil
}

func (r *ApplicationsRepo) DeleteVersion(ctx context.Context, projectID, applicationID, versionID string) error {
	s, err := tenantSchema(projectID)
	if err != nil {
		return err
	}
	if !isNumericRowID(applicationID) || !isNumericRowID(versionID) {
		return apierr.NotFound("version not found")
	}
	if err := refuseSystemVersion(ctx, r.pool, s, versionID); err != nil {
		return err
	}
	// The one version of an installed agent is its definition (ADR-0051).
	if marketplace.IsInstalledVersion(ctx, r.pool, s, versionID) {
		return apierr.Conflict(marketplace.ReadOnlyMessage)
	}
	project, err := parseProjectID(projectID)
	if err != nil {
		return err
	}
	var count int64
	err = tenant.NewExecutor(r.pool).WithinTx(ctx, tenant.Project{ID: project}, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		count, err = sqlcgen.New(tx).DeleteApplicationVersionWithSkills(ctx, sqlcgen.DeleteApplicationVersionWithSkillsParams{
			ApplicationID: mustGUIDText[objectids.ApplicationID](applicationID),
			VersionID:     mustGUIDText[objectids.ApplicationVersionID](versionID),
		})
		return err
	})
	if err != nil {
		return fmt.Errorf("applications: delete version: %w", err)
	}
	if count == 0 {
		return apierr.NotFound("version not found")
	}
	return nil
}

// SetDefaultVersion records the application's default version in
// applications.meta->>'default_version_id'.
//
// application_versions has no is_default column and its only state column,
// status, is the publish lifecycle (draft/published/embedded) that the
// transport layer's publish guards read — overloading it would conflate two
// independent state machines. meta is the schema's own extension point, the
// cardinality is right (one default per application, not a flag per version),
// and it is already the contract the UI reads: apps/elitea-web/src/entities/
// version/model/selectors.ts resolves the default from the owning entity's
// meta.default_version_id, falling back to the version named "base".
func (r *ApplicationsRepo) SetDefaultVersion(ctx context.Context, projectID, applicationID, versionID string) error {
	s, err := tenantSchema(projectID)
	if err != nil {
		return err
	}
	if !isNumericRowID(applicationID) || !isNumericRowID(versionID) {
		return apierr.NotFound("version not found")
	}
	if err := refuseSystemApplication(ctx, r.pool, s, applicationID); err != nil {
		return versionRefusal(err)
	}

	// The version must exist and belong to this application; otherwise the
	// previous implementation reported success while writing a dangling id.
	var exists bool
	if err := r.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT EXISTS (SELECT 1 FROM %s.application_versions WHERE application_id = $1 AND id = $2)`, s),
		applicationID, versionID).Scan(&exists); err != nil {
		return fmt.Errorf("applications: set default version: %w", err)
	}
	if !exists {
		return apierr.NotFound("version not found")
	}

	ct, err := r.pool.Exec(ctx, fmt.Sprintf(`
		UPDATE %s.applications
		SET meta = jsonb_set(COALESCE(meta, '{}'::jsonb), '{`+defaultVersionMetaKey+`}', to_jsonb($1::text)),
			updated_at = (now() AT TIME ZONE 'UTC')
		WHERE id = $2`, s), versionID, applicationID)
	if err != nil {
		return fmt.Errorf("applications: set default version: %w", err)
	}
	if ct.RowsAffected() == 0 {
		return apierr.NotFound("application not found")
	}
	return nil
}

func (r *ApplicationsRepo) BatchReplaceVersion(ctx context.Context, projectID, oldVersionID, newVersionID string, deleteOld bool) error {
	s, err := tenantSchema(projectID)
	if err != nil {
		return err
	}
	if !isNumericRowID(oldVersionID) || !isNumericRowID(newVersionID) {
		return apierr.NotFound("version not found")
	}
	for _, id := range []string{oldVersionID, newVersionID} {
		if err := refuseSystemVersion(ctx, r.pool, s, id); err != nil {
			return err
		}
	}

	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("applications: batch replace version: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var bothExist bool
	if err := tx.QueryRow(ctx, fmt.Sprintf(
		`SELECT COUNT(*) = 2 FROM %s.application_versions WHERE id = ANY($1::uuid[])`, s),
		[]string{oldVersionID, newVersionID}).Scan(&bothExist); err != nil {
		return fmt.Errorf("applications: batch replace version: %w", err)
	}
	if !bothExist {
		return apierr.NotFound("version not found")
	}

	if _, err := tx.Exec(ctx, fmt.Sprintf(
		`UPDATE %s.entity_tool_mapping SET entity_version_id = $1 WHERE entity_version_id = $2`, s),
		newVersionID, oldVersionID); err != nil {
		return fmt.Errorf("applications: batch replace version: %w", err)
	}
	if deleteOld {
		if _, err := tx.Exec(ctx,
			fmt.Sprintf(`DELETE FROM %s.application_versions WHERE id = $1`, s), oldVersionID); err != nil {
			return fmt.Errorf("applications: batch replace version delete old: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("applications: batch replace version: commit: %w", err)
	}
	return nil
}

func applicationListSort(schema, sortBy string) string {
	switch sortBy {
	case "name":
		return "LOWER(a.name)"
	case "id":
		// A GUID carries no order of creation: the oldest first is the creation time.
		return "a.created_at"
	case "updated_at":
		return "a.updated_at"
	case "author", "authors":
		return "LOWER(COALESCE(NULLIF(u.name,''),NULLIF(u.email,''),u.id::text,''))"
	case "likes":
		return fmt.Sprintf("(SELECT COUNT(*) FROM %s.social_likes l WHERE l.entity_name='application' AND l.entity_id=a.id)", schema)
	default:
		return "a.created_at"
	}
}

// soulParameter is a nullable jsonb column's parameter (the soul, the
// avatar pack): SQL NULL for none.
func soulParameter(soul json.RawMessage) any {
	if len(soul) == 0 {
		return nil
	}
	return string(soul)
}

// nestingTiersBudget bounds the composition walk of one list page: the tiers
// only decorate the rows, and the attach re-checks, so a slow walk must not
// hold the list up.
const nestingTiersBudget = 2 * time.Second

// fillNestingTiers adds, to every row, the agent tiers its default version
// (the card version, the one an attach picks) uses as a tool and the limit
// (issue 3542), from the composition check an attach runs
// (applicationcomposition.SubtreeTiers), so a picker's disabled row and the
// attach refusal agree. A row with no version, or whose tiers the walk cannot
// state, gets neither field. The fields are advisory: when the walk fails or
// runs past nestingTiersBudget, the page is served without them and the attach
// check stays the gate. The walk reads through the pool, after the list's
// snapshot transaction, so a version edited in between can be judged on its
// newer tools; the attach check reads them again either way.
func (r *ApplicationsRepo) fillNestingTiers(ctx context.Context, schema string, items []applications.Application) {
	var ids []applicationcomposition.Identity
	var indexes []int
	for i := range items {
		appID, ok := guidText[objectids.ApplicationID](items[i].ID)
		if !ok || !items[i].DefaultVersionID.Valid() {
			continue
		}
		ids = append(ids, applicationcomposition.Identity{ApplicationID: appID, VersionID: items[i].DefaultVersionID})
		indexes = append(indexes, i)
	}
	if len(ids) == 0 {
		return
	}
	walkCtx, cancel := context.WithTimeout(ctx, nestingTiersBudget)
	defer cancel()
	tiers, err := applicationcomposition.SubtreeTiers(walkCtx, NewCompositionSource(r.pool, schema), ids)
	if err != nil {
		slog.WarnContext(ctx, "applications: list nesting tiers unavailable; serving the page without them", "error", err)
		return
	}
	limit := applicationcomposition.MaxAgentTiers
	for k, i := range indexes {
		if tiers[k] < 0 {
			continue
		}
		subtree := tiers[k]
		items[i].AgentSubtreeTiers = &subtree
		items[i].MaxAgentNestingTiers = &limit
	}
}

// cardVersionJoin selects the version the Agents card describes (#3133): the
// one a chat from the card runs, which is the agent's default version
// (`meta.default_version_id`), else `base`, else the first. It is the rule
// the clients apply (`defaultRunVersionId`), so the persona role and the
// avatar on the card are the ones the conversation then shows. The list's
// other metadata keeps the first version (`av`), as before. `has_swarm`
// (issue 3425) reads it too: the default version is the one the + Agent menu
// attaches, so the row says whether that attach would be refused.
func cardVersionJoin(schema string) string {
	return fmt.Sprintf(` LEFT JOIN LATERAL (SELECT cv.id, cv.soul, cv.avatar_pack, cv.meta FROM %s.application_versions cv
 WHERE cv.application_id=a.id
 ORDER BY (cv.id::text = COALESCE(a.meta->>'`+defaultVersionMetaKey+`', '')) DESC, (cv.name = 'base') DESC, cv.created_at ASC, cv.id ASC
 LIMIT 1) dv ON TRUE`, schema)
}

// SwarmModeSQL is the SQL test for "this version has Swarm Mode on": its
// `meta.internal_tools` array lists `swarm`. A version with Swarm Mode on
// cannot be attached as a tool of another agent or pipeline (issue 3425);
// the list row reports it as `has_swarm` and the relation write refuses it.
// A missing or non-array `internal_tools` is false, never NULL. The relation
// write in api/v2/eliteacore uses it too, so the row and the refusal share
// one rule.
func SwarmModeSQL(metaColumn string) string {
	return "COALESCE(" + metaColumn + "->'internal_tools' @> '[\"swarm\"]'::jsonb, false)"
}

// surfaceCardPersona puts what the Agents list card draws (#3133) on the
// list row's passthrough `meta`, the way #1995 surfaced `icon_meta`: the
// version's persona role (`soul.role`) and its avatar pack, so the card can
// play the agent's own live avatar. Both come from the card's version
// (`cardVersionJoin`); an empty role or a missing pack adds nothing.
func surfaceCardPersona(meta map[string]any, personaRole, avatarPack string) {
	if role := strings.TrimSpace(personaRole); role != "" {
		meta["persona_role"] = role
	}
	if avatarPack == "" || avatarPack == "null" {
		return
	}
	var pack map[string]any
	if err := json.Unmarshal([]byte(avatarPack), &pack); err == nil && len(pack) > 0 {
		meta["avatar_pack"] = pack
	}
}

// systemApplicationSQL is true for an application the platform owns: one whose
// meta carries a `system` key. Only the platform writes that key (the
// evaluation code scorer, issue 4128); the update routes write name,
// description and icon alone.
func systemApplicationSQL(alias string) string {
	return "COALESCE(" + alias + ".meta ->> 'system', '') <> ''"
}

// refuseSystemApplication answers "not found" for a system application, so
// that no route reads, edits, versions or deletes it: it is the platform's, not
// the project's. An id that is not an application is left to the caller.
func refuseSystemApplication(ctx context.Context, q querier, schema, applicationID string) error {
	var system bool
	err := q.QueryRow(ctx, fmt.Sprintf(
		`SELECT EXISTS (SELECT 1 FROM %[1]s.applications a WHERE a.id = $1 AND %[2]s)`,
		schema, systemApplicationSQL("a")), applicationID).Scan(&system)
	if err != nil {
		return fmt.Errorf("applications: system check: %w", err)
	}
	if system {
		return apierr.NotFound("application not found")
	}
	return nil
}

// versionRefusal words the system-application refusal of a version route as
// the version's own 404, and leaves any other error as it is.
func versionRefusal(err error) error {
	if apiErr := (*apierr.APIError)(nil); errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
		return apierr.NotFound("version not found")
	}
	return err
}

// refuseSystemVersion is refuseSystemApplication for a version id.
func refuseSystemVersion(ctx context.Context, q querier, schema, versionID string) error {
	var system bool
	err := q.QueryRow(ctx, fmt.Sprintf(
		`SELECT EXISTS (SELECT 1 FROM %[1]s.application_versions v JOIN %[1]s.applications a ON a.id = v.application_id
		  WHERE v.id = $1 AND %[2]s)`, schema, systemApplicationSQL("a")), versionID).Scan(&system)
	if err != nil {
		return fmt.Errorf("applications: system check: %w", err)
	}
	if system {
		return apierr.NotFound("version not found")
	}
	return nil
}

// SystemApplications answers, for the router's guard, whether an application
// or a version id belongs to a system application (see systemApplicationSQL).
type SystemApplications struct {
	pool *pgxpool.Pool
}

// NewSystemApplications builds the checker; a nil pool answers "no" to
// everything, so a router without a database keeps its routes.
func NewSystemApplications(pool *pgxpool.Pool) *SystemApplications {
	return &SystemApplications{pool: pool}
}

// IsSystemApplication reports whether the id is a system application of the
// project. An id that is not a number, or a project with no tenant, is not.
func (c *SystemApplications) IsSystemApplication(ctx context.Context, projectID, applicationID string) (bool, error) {
	if c == nil || c.pool == nil || !isNumericRowID(applicationID) {
		return false, nil
	}
	s, err := tenantSchema(projectID)
	if err != nil {
		return false, nil
	}
	err = refuseSystemApplication(ctx, c.pool, s, applicationID)
	return isNotFoundAnswer(err), nonNotFound(err)
}

// IsSystemVersion is IsSystemApplication for a version id.
func (c *SystemApplications) IsSystemVersion(ctx context.Context, projectID, versionID string) (bool, error) {
	if c == nil || c.pool == nil || !isNumericRowID(versionID) {
		return false, nil
	}
	s, err := tenantSchema(projectID)
	if err != nil {
		return false, nil
	}
	err = refuseSystemVersion(ctx, c.pool, s, versionID)
	return isNotFoundAnswer(err), nonNotFound(err)
}

func isNotFoundAnswer(err error) bool {
	var apiErr *apierr.APIError
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound
}

func nonNotFound(err error) error {
	if err == nil || isNotFoundAnswer(err) {
		return nil
	}
	return err
}

// NotSystemApplicationSQL is the predicate for a query that lists, counts,
// exposes or resolves applications on behalf of a person: true for every
// application that is not the platform's (see systemApplicationSQL). It reads
// the key through the row's JSON form, so it also holds on a tenant fixture
// whose applications table has no meta column.
func NotSystemApplicationSQL(alias string) string {
	return "COALESCE(to_jsonb(" + alias + ") -> 'meta' ->> 'system', '') = ''"
}

// CheckDraftComposition runs, for the text of a pipeline that is a draft of a
// saved version, the composition check the save runs (cycles and depth over
// the version and every version that attaches it). A refusal is an
// *apierr.APIError; any other error is a failed read.
func CheckDraftComposition(ctx context.Context, q relationReader, projectID string, applicationID objectids.ApplicationID, versionID objectids.ApplicationVersionID, instructions string) error {
	schema, err := tenantschema.Quote(projectID)
	if err != nil {
		return apierr.NotFound("version not found")
	}
	return CheckVersionComposition(ctx, q, schema, applicationID, versionID, pipelineAgentType, instructions, true)
}
