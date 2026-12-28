// Package vectorguids moves the points of the vector store to the GUID keys of
// ADR-0068, with their vectors. Only the memory of agents is embedded again.
//
// # What changes in a point
//
// A point of the release before the switch holds the project's NUMBER in the
// payload (`project_id`), a memory point also its toolkit's number
// (`toolkit_id`), and the namespace of a wiki, a graph, an agent's memory and a
// memory toolkit is a hash of numbers. The platform now reads `project_guid`,
// `toolkit_guid` (memory) and a namespace that is a hash of GUIDs. So the upgrade
// moves each point:
//
//	toolkit_index  stays, and gets project_guid where it is (its namespace is the
//	               registry's index id, which holds no number)
//	deepwiki       copied under UUIDv5("<project guid>/<wiki id>")
//	inventory      copied under UUIDv5("<project guid>/<toolkit guid>")
//	agent_memory   not moved: the id of the entry is part of its key and becomes a
//	               GUID, so the conversion queues the entries to be embedded again
//	memory         copied under the v5 hash of the toolkit GUID and its label
//
// A point of personal memory also holds its person's number, in the owner
// (`user:<number>`), and the owner is part of the point id. Its copy gets the
// owner `user:<GUID>`, with the GUID that public.auth_core__user holds for that
// number. A person who no longer exists, or an owner that cannot be read, has no
// new owner: those points are not copied, and they are counted and logged. The
// owner `project` of shared memory stays.
//
// A copy keeps the dense vector and the text. The service makes the sparse (BM25)
// vector again from the text on its own, which is not a call to a model. The old
// points are not changed, so a return to the old platform finds everything as it
// was; the clean-up after the keep time deletes them (Cleaner).
//
// # Where it runs
//
// The pass runs in the upgrade job on the COPY of the database, before the
// conversion, so the numbers and the GUIDs of the objects are both there. The
// clean-up runs after the swap.
package vectorguids

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	vectorv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/vector/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

const (
	// projectOwner is the owner of a memory that everyone in the project shares.
	projectOwner = "project"
	// personPrefix starts the owner of a personal memory; the person follows.
	personPrefix = "user:"
)

// defaultLabel is the label of a memory toolkit that sets none
// (agent-runtime families::memory::DEFAULT_NAMESPACE).
const defaultLabel = "default"

// Toolkit is one toolkit of a project, with what its vector namespaces hold.
type Toolkit struct {
	Number int64
	GUID   string
	// Labels are the memory labels the toolkit can have had: the one in its
	// settings and the default.
	Labels []string
}

// Agent is one agent (application) of a project.
type Agent struct {
	Number int64
	GUID   string
}

// Project is what the points of one project are resolved against: its GUID, its
// objects and its wikis, all read once.
type Project struct {
	Number   int64
	GUID     string
	Toolkits []Toolkit
	Agents   []Agent
	// Wikis are the wiki ids of the project.
	Wikis []string
	// Users is the GUID of each person that owns a personal memory here, by
	// number. A person who no longer exists is not in it.
	Users map[int64]string
}

// Target is where one group of old points goes.
type Target struct {
	// Namespace is the new namespace; empty for a toolkit index, which keeps its.
	Namespace string
	// ToolkitNumber and ToolkitGUID name the toolkit of a memory group.
	ToolkitNumber string
	ToolkitGUID   string
	// UserGUID is the person of a group of personal memory; empty for any other.
	UserGUID string
}

// Target resolves one group by its source, its old namespace and, for memory, its
// old owner. ok is false when the group belongs to an object that no longer exists
// (or to a label that the toolkit no longer has), or when its owner is no person
// that exists: its points are not copied.
func (p *Project) Target(source vectorv1.Source, oldNamespace, oldOwner string) (target Target, ok bool) {
	switch source {
	case vectorv1.Source_SOURCE_TOOLKIT_INDEX:
		return Target{}, true
	case vectorv1.Source_SOURCE_INVENTORY:
		for _, toolkit := range p.Toolkits {
			if legacyInventoryNamespace(p.Number, toolkit.Number) == oldNamespace {
				return Target{Namespace: inventoryNamespace(p.GUID, toolkit.GUID)}, true
			}
		}
	case vectorv1.Source_SOURCE_AGENT_MEMORY:
		for _, agent := range p.Agents {
			if legacyAgentMemoryNamespace(p.Number, agent.Number) == oldNamespace {
				return Target{Namespace: agentMemoryNamespace(p.GUID, agent.GUID)}, true
			}
		}
	case vectorv1.Source_SOURCE_DEEPWIKI:
		for _, wiki := range p.Wikis {
			if legacyDeepWikiNamespace(p.Number, wiki) == oldNamespace {
				return Target{Namespace: deepWikiNamespace(p.GUID, wiki)}, true
			}
		}
	case vectorv1.Source_SOURCE_MEMORY:
		user, ok := p.owner(oldOwner)
		if !ok {
			return Target{}, false
		}
		for _, toolkit := range p.Toolkits {
			for _, label := range toolkit.Labels {
				if legacyMemoryNamespace(toolkit.Number, label) == oldNamespace {
					return Target{
						Namespace:     memoryNamespaceNow(toolkit.GUID, label),
						ToolkitNumber: fmt.Sprint(toolkit.Number),
						ToolkitGUID:   toolkit.GUID,
						UserGUID:      user,
					}, true
				}
			}
		}
	}
	return Target{}, false
}

// owner finds the person of a memory group: the GUID, or "" for shared memory. ok
// is false for an owner that names no person that exists.
func (p *Project) owner(old string) (userGUID string, ok bool) {
	if old == projectOwner {
		return "", true
	}
	number, ok := personNumber(old)
	if !ok {
		return "", false
	}
	userGUID, ok = p.Users[number]
	return userGUID, ok
}

// personNumber reads the number of the person from an old owner. ok is false for
// text that the previous release did not write.
func personNumber(owner string) (number int64, ok bool) {
	digits, ok := strings.CutPrefix(owner, personPrefix)
	if !ok {
		return 0, false
	}
	number, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || number <= 0 || strconv.FormatInt(number, 10) != digits {
		return 0, false
	}
	return number, true
}

// Resolver reads the objects of a project from the platform database.
type Resolver struct {
	pool *pgxpool.Pool
	// wikiPool is the database of DeepWiki when the service keeps its tables apart.
	// Nil means that the tables are in pool, if DeepWiki is installed at all.
	wikiPool *pgxpool.Pool
}

// NewResolver reads from pool, which sees the shared schemas, the project
// schemas and, when DeepWiki shares the database, the DeepWiki tables.
func NewResolver(pool *pgxpool.Pool) *Resolver { return &Resolver{pool: pool} }

// WithWikiPool reads the wiki ids from the database of DeepWiki, which keeps its
// tables apart from the platform database. A table that is missing there is an
// error: the database was named, so the wikis must be readable, and a wiki whose
// id is not known would lose its points without a message.
func (r *Resolver) WithWikiPool(pool *pgxpool.Pool) *Resolver {
	r.wikiPool = pool
	return r
}

// ErrNoWikiTable says that the named database of DeepWiki has no table of wikis.
var ErrNoWikiTable = errors.New("vector guids: the DeepWiki database has no table public.wikis")

// Project reads one project. ok is false when the project does not exist.
func (r *Resolver) Project(ctx context.Context, number int64) (p *Project, ok bool, err error) {
	if number <= 0 {
		return nil, false, nil
	}
	var guid uuid.UUID
	err = r.pool.QueryRow(ctx, `SELECT uuid FROM centry.project WHERE id = $1`, number).Scan(&guid)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("vector guids: read the project %d: %w", number, err)
	}
	p = &Project{Number: number, GUID: guid.String()}
	if p.Toolkits, err = r.toolkits(ctx, number); err != nil {
		return nil, false, err
	}
	if p.Agents, err = r.agents(ctx, number); err != nil {
		return nil, false, err
	}
	if p.Wikis, err = r.wikis(ctx, number); err != nil {
		return nil, false, err
	}
	return p, true, nil
}

// ErrNoUserTable says that there are personal memories and no table of users to
// find their people in.
var ErrNoUserTable = errors.New("vector guids: there are personal memories, but the database has no table public.auth_core__user")

// Users reads the GUIDs of the people that own a personal memory in groups. A
// missing table is an error: without it every personal memory would look like the
// memory of a person who is gone.
func (r *Resolver) Users(ctx context.Context, groups []*vectorv1.OldKeyGroup) (map[int64]string, error) {
	var numbers []int64
	for _, group := range groups {
		if group.GetSource() != vectorv1.Source_SOURCE_MEMORY {
			continue
		}
		if number, ok := personNumber(group.GetOwner()); ok && !slices.Contains(numbers, number) {
			numbers = append(numbers, number)
		}
	}
	users := make(map[int64]string, len(numbers))
	if len(numbers) == 0 {
		return users, nil
	}
	rows, err := r.pool.Query(ctx, `SELECT id::bigint, uuid::text FROM public.auth_core__user WHERE id = ANY($1::bigint[])`, numbers)
	if err != nil {
		if isMissing(err) {
			return nil, ErrNoUserTable
		}
		return nil, fmt.Errorf("vector guids: read the users: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var number int64
		var guid string
		if err := rows.Scan(&number, &guid); err != nil {
			return nil, fmt.Errorf("vector guids: read the users: %w", err)
		}
		users[number] = guid
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("vector guids: read the users: %w", err)
	}
	return users, nil
}

// toolkits reads the number, the GUID and the memory label of every toolkit. A
// project whose schema or table does not exist has none.
func (r *Resolver) toolkits(ctx context.Context, project int64) ([]Toolkit, error) {
	schema, err := tenantschema.LegacyQuoteInt(project)
	if err != nil {
		return nil, fmt.Errorf("vector guids: %w", err)
	}
	// The label is read the way the runtime reads it: a string value, taken as it
	// is. Anything else is the default.
	rows, err := r.pool.Query(ctx, `
SELECT id::bigint, uuid::text,
       CASE WHEN jsonb_typeof(settings::jsonb -> 'namespace') = 'string' THEN settings::jsonb ->> 'namespace' ELSE '' END
  FROM `+schema+`.elitea_tools`)
	if err != nil {
		if isMissing(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("vector guids: read the toolkits of project %d: %w", project, err)
	}
	defer rows.Close()
	var out []Toolkit
	for rows.Next() {
		var t Toolkit
		var label string
		if err := rows.Scan(&t.Number, &t.GUID, &label); err != nil {
			return nil, fmt.Errorf("vector guids: read the toolkits of project %d: %w", project, err)
		}
		t.Labels = []string{defaultLabel}
		if strings.TrimSpace(label) != "" && label != defaultLabel {
			t.Labels = append(t.Labels, label)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("vector guids: read the toolkits of project %d: %w", project, err)
	}
	return out, nil
}

func (r *Resolver) agents(ctx context.Context, project int64) ([]Agent, error) {
	schema, err := tenantschema.LegacyQuoteInt(project)
	if err != nil {
		return nil, fmt.Errorf("vector guids: %w", err)
	}
	rows, err := r.pool.Query(ctx, `SELECT id::bigint, uuid::text FROM `+schema+`.applications`)
	if err != nil {
		if isMissing(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("vector guids: read the agents of project %d: %w", project, err)
	}
	defer rows.Close()
	var out []Agent
	for rows.Next() {
		var a Agent
		if err := rows.Scan(&a.Number, &a.GUID); err != nil {
			return nil, fmt.Errorf("vector guids: read the agents of project %d: %w", project, err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("vector guids: read the agents of project %d: %w", project, err)
	}
	return out, nil
}

// wikis reads the wiki ids of the project from the DeepWiki table. The table is
// in the platform database when DeepWiki shares it, and in the DeepWiki database
// when the service keeps its own (WithWikiPool). A platform database without the
// table has no wikis; a DeepWiki database without it is an error.
func (r *Resolver) wikis(ctx context.Context, project int64) ([]string, error) {
	pool, own := r.pool, r.wikiPool != nil
	if own {
		pool = r.wikiPool
	}
	// Compared as text, so a table that was converted already finds nothing
	// instead of failing.
	rows, err := pool.Query(ctx, `SELECT DISTINCT wiki_id FROM public.wikis WHERE project_id::text = $1`, fmt.Sprint(project))
	if err != nil {
		if isMissing(err) {
			if own {
				return nil, ErrNoWikiTable
			}
			return nil, nil
		}
		return nil, fmt.Errorf("vector guids: read the wikis of project %d: %w", project, err)
	}
	wikis, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("vector guids: read the wikis of project %d: %w", project, err)
	}
	return wikis, nil
}

// isMissing reports a schema or table that does not exist.
func isMissing(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "42P01" || pgErr.Code == "3F000")
}
