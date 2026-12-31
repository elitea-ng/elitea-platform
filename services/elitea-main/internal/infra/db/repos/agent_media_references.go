package repos

// The references of agent-media files (ADR-0050 decision 6, #1855): which
// `/api/v2/agent_media/{project}/{sha256}.{ext}` files something still
// names, so the orphan sweep can tell a draft nobody saved from a file a
// pack shows.
//
// THE SET IS GLOBAL. Publish, the catalogue mirror and the MCP copy carry a
// pack into another project with its source URLs, so a file of project 7 may
// be named only by a version in the public project. A sweep that judged
// project 7's bucket by project 7's own rows would delete a published agent's
// avatar.
//
// EVERY PLACE A URL IS KEPT IS READ, not only the live pack: a version's
// meta.icon_meta (old clients, and an icon picked on its own), a
// conversation participant's settings (its icon snapshot), and the
// lifecycle store's revision snapshots and release definitions, which a
// restore or a pinned release brings back. A column a tenant does not have
// is skipped; a read that fails fails the whole set, and the sweep then
// deletes nothing (fail closed).

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

// agentMediaURLPattern is agentmedia's URL shape as a PostgreSQL regular
// expression: group 1 the project, group 2 the file.
const agentMediaURLPattern = `/api/v2/agent_media/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})/([0-9a-f]{64}\.(?:png|jpg|webp|svg|mp4|webm))`

// agentMediaLike prefilters rows before the regular expression runs.
const agentMediaLike = `%/api/v2/agent_media/%`

// pictureURLPattern is the shape of the three addresses of a stored picture:
// group 1 its kind, group 2 the project, group 3 the file. The bucket that holds
// the file is named by the kind (pictureBuckets).
const pictureURLPattern = `/(api/v2/agent_media|icons|avatars)/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})/([A-Za-z0-9_-]+(?:\.[A-Za-z0-9]{1,8})?)`

// pictureLike prefilters rows before the regular expression runs.
const pictureLike = `%/%/%-%-%-%-%`

// pictureBuckets maps the kind of a picture address to its bucket.
var pictureBuckets = map[string]string{"api/v2/agent_media": "agent-media", "icons": "icons", "avatars": "avatars"}

// pictureExtraTenantColumns are the tenant columns that can hold a picture
// address besides those of an agent pack.
var pictureExtraTenantColumns = [][2]string{
	{"skill_versions", "meta"},
}

// pictureExtraSharedColumns are the shared columns that can: a person's avatar and
// the marketplace listing and its versions, which carry an agent's icon to every
// project that installs it.
var pictureExtraSharedColumns = [][3]string{
	{"centry", "social_users", "avatar"},
	{"elitea_marketplace", "listings", "icon"},
	{"elitea_marketplace", "listing_versions", "definition"},
	{"elitea_runtime", "ephemeral_agents", "avatar"},
}

// agentMediaTenantColumns are the per-tenant columns that can hold a media URL.
var agentMediaTenantColumns = [][2]string{
	{"application_versions", "avatar_pack"},
	{"application_versions", "meta"},
	{"chat_participant_mapping", "entity_settings"},
	{"chat_participants", "meta"},
}

// agentMediaSharedColumns are the lifecycle store's columns that can.
var agentMediaSharedColumns = [][3]string{
	{"elitea_lifecycle", "version_revisions", "snapshot"},
	{"elitea_lifecycle", "application_releases", "definition"},
}

// AgentMediaReferencesRepository reads the global reference set.
type AgentMediaReferencesRepository struct {
	pool *pgxpool.Pool
}

// NewAgentMediaReferencesRepository builds the repository.
func NewAgentMediaReferencesRepository(pool *pgxpool.Pool) (*AgentMediaReferencesRepository, error) {
	if pool == nil {
		return nil, errors.New("agent media references: pool is required")
	}
	return &AgentMediaReferencesRepository{pool: pool}, nil
}

// TenantProjects lists the projects whose tenant schema has agent versions,
// in id order: the buckets the sweep looks in.
func (r *AgentMediaReferencesRepository) TenantProjects(ctx context.Context) ([]objectids.ProjectID, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT (`+tenantschema.SQLProjectID("namespace.nspname")+`)::uuid
		  FROM pg_class AS relation
		  JOIN pg_namespace AS namespace ON namespace.oid = relation.relnamespace
		 WHERE relation.relname = 'application_versions'
		   AND relation.relkind = 'r'
		   AND `+tenantschema.SQLIsSchema("namespace.nspname")+`
		 ORDER BY 1`)
	if err != nil {
		return nil, fmt.Errorf("agent media references: list tenants: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[objectids.ProjectID])
}

// Referenced answers every file any project still names, keyed
// `{project}/{file}`.
func (r *AgentMediaReferencesRepository) Referenced(ctx context.Context) (map[string]struct{}, error) {
	sources, err := r.sources(ctx)
	if err != nil {
		return nil, err
	}
	referenced := map[string]struct{}{}
	for _, source := range sources {
		rows, err := r.pool.Query(ctx, fmt.Sprintf(`
			SELECT DISTINCT match[1] || '/' || match[2]
			  FROM (SELECT %[2]s::text AS body FROM %[1]s WHERE %[2]s::text LIKE $1) AS source,
			       regexp_matches(source.body, $2, 'g') AS match`, source.table, source.column),
			agentMediaLike, agentMediaURLPattern)
		if err != nil {
			return nil, fmt.Errorf("agent media references: read %s.%s: %w", source.table, source.column, err)
		}
		keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, fmt.Errorf("agent media references: read %s.%s: %w", source.table, source.column, err)
		}
		for _, key := range keys {
			referenced[key] = struct{}{}
		}
	}
	return referenced, nil
}

// ReferencedPictures answers every stored picture that any row still names, as
// `{bucket}/{project}/{file}`: the files of the buckets agent-media, icons and
// avatars. The set is GLOBAL, like Referenced: a published, installed or mirrored
// agent shows the pictures of its source project. A read that fails fails the
// whole set, and the caller then deletes no picture (fail closed).
func (r *AgentMediaReferencesRepository) ReferencedPictures(ctx context.Context) (map[string]struct{}, error) {
	tenant := append(append([][2]string{}, agentMediaTenantColumns...), pictureExtraTenantColumns...)
	shared := append(append([][3]string{}, agentMediaSharedColumns...), pictureExtraSharedColumns...)
	sources, err := r.sourcesOf(ctx, tenant, shared)
	if err != nil {
		return nil, err
	}
	referenced := map[string]struct{}{}
	for _, source := range sources {
		rows, err := r.pool.Query(ctx, fmt.Sprintf(`
			SELECT DISTINCT match[1] || '|' || match[2] || '|' || match[3]
			  FROM (SELECT %[2]s::text AS body FROM %[1]s WHERE %[2]s::text LIKE $1) AS source,
			       regexp_matches(source.body, $2, 'g') AS match`, source.table, source.column),
			pictureLike, pictureURLPattern)
		if err != nil {
			return nil, fmt.Errorf("picture references: read %s.%s: %w", source.table, source.column, err)
		}
		keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, fmt.Errorf("picture references: read %s.%s: %w", source.table, source.column, err)
		}
		for _, key := range keys {
			kind, rest, _ := strings.Cut(key, "|")
			if bucket, ok := pictureBuckets[kind]; ok {
				referenced[bucket+"/"+strings.ReplaceAll(rest, "|", "/")] = struct{}{}
			}
		}
	}
	return referenced, nil
}

// DeletedProjects lists the projects whose delete is recorded in the journal and
// that have no row any more: the buckets of their pictures that other rows named
// are swept when nothing names them.
func (r *AgentMediaReferencesRepository) DeletedProjects(ctx context.Context) ([]objectids.ProjectID, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT d.project_id FROM centry.project_deletions AS d
		 WHERE NOT EXISTS (SELECT 1 FROM centry.project AS p WHERE p.id = d.project_id)
		 ORDER BY 1`)
	if err != nil {
		return nil, fmt.Errorf("picture references: list deleted projects: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[objectids.ProjectID])
}

type agentMediaSource struct {
	table  string // quoted schema.table
	column string // quoted column
}

// sources lists the (table, column) pairs present in this database.
func (r *AgentMediaReferencesRepository) sources(ctx context.Context) ([]agentMediaSource, error) {
	return r.sourcesOf(ctx, agentMediaTenantColumns, agentMediaSharedColumns)
}

func (r *AgentMediaReferencesRepository) sourcesOf(ctx context.Context, tenantColumns [][2]string, sharedColumnList [][3]string) ([]agentMediaSource, error) {
	tables := make([]string, 0, len(tenantColumns))
	columns := make([]string, 0, len(tenantColumns))
	for _, pair := range tenantColumns {
		tables = append(tables, pair[0])
		columns = append(columns, pair[1])
	}
	sharedSchemas := make([]string, 0, len(sharedColumnList))
	sharedTables := make([]string, 0, len(sharedColumnList))
	sharedColumns := make([]string, 0, len(sharedColumnList))
	for _, triple := range sharedColumnList {
		sharedSchemas = append(sharedSchemas, triple[0])
		sharedTables = append(sharedTables, triple[1])
		sharedColumns = append(sharedColumns, triple[2])
	}
	rows, err := r.pool.Query(ctx, `
		SELECT c.table_schema, c.table_name, c.column_name
		  FROM information_schema.columns AS c
		  JOIN unnest($1::text[], $2::text[]) AS wanted(table_name, column_name)
		    ON wanted.table_name = c.table_name AND wanted.column_name = c.column_name
		 WHERE `+tenantschema.SQLIsSchema("c.table_schema")+`
		UNION
		SELECT c.table_schema, c.table_name, c.column_name
		  FROM information_schema.columns AS c
		  JOIN unnest($3::text[], $4::text[], $5::text[]) AS wanted(table_schema, table_name, column_name)
		    ON wanted.table_schema = c.table_schema AND wanted.table_name = c.table_name AND wanted.column_name = c.column_name
		 ORDER BY 1, 2, 3`, tables, columns, sharedSchemas, sharedTables, sharedColumns)
	if err != nil {
		return nil, fmt.Errorf("agent media references: list sources: %w", err)
	}
	defer rows.Close()
	var sources []agentMediaSource
	for rows.Next() {
		var schemaName, table, column string
		if err := rows.Scan(&schemaName, &table, &column); err != nil {
			return nil, fmt.Errorf("agent media references: list sources: %w", err)
		}
		sources = append(sources, agentMediaSource{
			table:  pgx.Identifier{schemaName, table}.Sanitize(),
			column: pgx.Identifier{column}.Sanitize(),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("agent media references: list sources: %w", err)
	}
	return sources, nil
}

// AgentMediaReferenceKey is the key Referenced answers for one file.
func AgentMediaReferenceKey(projectID objectids.ProjectID, file string) string {
	return projectID.String() + "/" + strings.TrimSpace(file)
}
