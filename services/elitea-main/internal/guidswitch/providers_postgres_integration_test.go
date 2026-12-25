package guidswitch_test

// The content of DeepWiki and Inventory comes through the switch (ADR-0068). A
// wiki and a graph keep every row: the pages, the nodes, the index, the sections,
// the entities with their vectors, the relations, the sources and the answers of
// the models that were paid for. Only the ids change. These tests run the real
// list on a database of the real migrations plus the real history of the two
// services, with rows, and read the result.

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const (
	deepWikiMigrations  = "../../../elitea-deepwiki-engine/migrations"
	inventoryMigrations = "../../../elitea-inventory-engine/migrations"
)

// providerHistory returns the SQL of a service, in order. The file that gives the
// id columns the type uuid is the one the tests run themselves, so it is left out
// of the history of the old release.
func providerHistory(t *testing.T, dir string, withGUIDs bool) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.sql"))
	require.NoError(t, err)
	sort.Strings(files)
	require.NotEmpty(t, files)
	var out []string
	for _, file := range files {
		if strings.HasSuffix(file, "_guid_ids.sql") && !withGUIDs {
			continue
		}
		text, err := os.ReadFile(file)
		require.NoError(t, err)
		out = append(out, string(text))
	}
	return out
}

func applyAll(t *testing.T, pool *pgxpool.Pool, scripts []string) {
	t.Helper()
	for _, script := range scripts {
		exec(t, pool, script)
	}
}

// guidMigration is the file of one service that changes its id columns.
func guidMigration(t *testing.T, dir, name string) string {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(dir, name))
	require.NoError(t, err)
	return string(text)
}

// projectRows makes the projects and toolkits that the rows of the services name:
// project 1 with the toolkits 1 and 2, project 2 with the toolkit 1.
const toolkitRows = `
INSERT INTO p_1.elitea_tools (name, type, owner_id, author_id) VALUES ('t1', 'x', 1, 1), ('t2', 'x', 1, 1);
INSERT INTO p_2.elitea_tools (name, type, owner_id, author_id) VALUES ('t1', 'x', 1, 1);
`

// wikiRows are two wikis with the same id in two projects, and a wiki of a
// project that is gone.
const wikiRows = `
INSERT INTO public.wikis (project_id, wiki_id, repo, branch, display_name, stats, active_generation) VALUES
  (1, 'wiki-a', 'org/a', 'main', 'A of one', '{"pages": 3}', 'g1'),
  (2, 'wiki-a', 'org/a', 'main', 'A of two', '{"pages": 5}', 'g2'),
  (99, 'wiki-gone', 'org/g', 'main', 'G', '{}', NULL);
INSERT INTO public.wiki_nodes (project_id, wiki_id, node_id, rel_path, symbol_name, source_text) VALUES
  (1, 'wiki-a', 'n1', 'a.go', 'Alpha', 'func Alpha() {}'), (1, 'wiki-a', 'n2', 'b.go', 'Beta', 'func Beta() {}'),
  (2, 'wiki-a', 'n1', 'a.go', 'AlphaTwo', 'x'), (99, 'wiki-gone', 'n1', 'g.go', 'Gone', 'y');
INSERT INTO public.wiki_edges (project_id, wiki_id, source_id, target_id, rel_type) VALUES
  (1, 'wiki-a', 'n1', 'n2', 'calls'), (2, 'wiki-a', 'n1', 'n1', 'self'), (99, 'wiki-gone', 'n1', 'n1', 'self');
INSERT INTO public.wiki_bm25_meta (project_id, wiki_id, branch, doc_count, avgdl, k1, b) VALUES (1, 'wiki-a', 'main', 2, 10, 1.2, 0.75), (99, 'wiki-gone', 'main', 1, 1, 1.2, 0.75);
INSERT INTO public.wiki_bm25_docs (project_id, wiki_id, branch, doc_idx, node_id, length) VALUES (1, 'wiki-a', 'main', 0, 'n1', 7), (1, 'wiki-a', 'main', 1, 'n2', 9), (99, 'wiki-gone', 'main', 0, 'n1', 1);
INSERT INTO public.wiki_bm25_terms (project_id, wiki_id, branch, term, df) VALUES (1, 'wiki-a', 'main', 'alpha', 1), (99, 'wiki-gone', 'main', 'gone', 1);
INSERT INTO public.wiki_bm25_postings (project_id, wiki_id, branch, term, doc_idx, tf) VALUES (1, 'wiki-a', 'main', 'alpha', 0, 3), (99, 'wiki-gone', 'main', 'gone', 0, 1);
INSERT INTO public.wiki_sections (project_id, wiki_id, section_id, page_key, ordinal, heading, markdown) VALUES
  (1, 'wiki-a', 's1', 'overview', 0, 'Overview', 'The overview page.'), (1, 'wiki-a', 's2', 'overview', 1, 'More', 'More text.'), (99, 'wiki-gone', 's1', 'p', 0, 'G', 'g');
INSERT INTO public.wiki_section_pages (project_id, wiki_id, page_key, fingerprint) VALUES (1, 'wiki-a', 'overview', 'fp-1'), (99, 'wiki-gone', 'p', 'fp-g');
INSERT INTO public.wiki_stale_generations (project_id, wiki_id, generation) VALUES (1, 'wiki-a', 'g0'), (99, 'wiki-gone', 'g0');
INSERT INTO deepwiki_build.builds (build_id, wiki_id, owner, project_id) VALUES ('b1', 'wiki-a', 'replica-1', 1), ('b99', 'wiki-gone', 'replica-1', 99);
INSERT INTO deepwiki_build.wiki_nodes (build_id, node_id) VALUES ('b1', 'n1'), ('b99', 'n1');
`

// graphRows are the graphs: one with every table filled, one of the same toolkit
// number in another project, one of a toolkit that is gone and one of a project
// that is gone.
const graphRows = `
INSERT INTO inventory_graph.graphs (project_id, application_id, attributes, vector_generation) VALUES
  (1, 1, '{"name": "graph one"}', 'gen-1'), (1, 2, '{}', NULL), (2, 1, '{}', NULL), (1, 77, '{}', NULL), (99, 1, '{}', NULL);
INSERT INTO inventory_graph.entities (project_id, application_id, entity_id, ordinal, attributes, embedding, embedding_text_hash) VALUES
  (1, 1, 'e1', 0, '{"name": "Alpha", "type": "service"}', '{0.25, 0.5, 0.75}', 'h1'),
  (1, 1, 'e2', 1, '{"name": "Beta", "type": "service"}', '{0.1, 0.2, 0.3}', 'h2'),
  (2, 1, 'e1', 0, '{"name": "Other"}', NULL, NULL),
  (1, 77, 'e1', 0, '{"name": "Gone toolkit"}', NULL, NULL),
  (99, 1, 'e1', 0, '{"name": "Gone project"}', NULL, NULL);
INSERT INTO inventory_graph.relations (project_id, application_id, source_id, target_id, ordinal, attributes) VALUES
  (1, 1, 'e1', 'e2', 0, '{"weight": 2, "relation_type": "calls"}'), (99, 1, 'e1', 'e1', 0, '{}');
INSERT INTO inventory_graph.sources (project_id, application_id, toolkit_id, toolkit_name, toolkit_type, status, entities_count, commit_sha) VALUES
  (1, 1, '2', 'repo', 'github', 'completed', 2, 'abc123'),
  (1, 1, '55', 'deleted source', 'github', 'completed', 0, NULL),
  (2, 1, '1', 'repo of two', 'github', 'pending', 0, NULL),
  (99, 1, '1', 'gone', 'github', 'pending', 0, NULL);
INSERT INTO inventory_graph.documents (project_id, application_id, source_name, document_key, version, mime) VALUES
  (1, 1, 'repo', 'README.md', 'v-1', 'text/markdown'), (99, 1, 'x', 'y', 'z', 'text/plain');
INSERT INTO inventory_graph.deleted_toolkits (project_id, application_id) VALUES (1, 55), (99, 1);
INSERT INTO inventory_graph.vector_staged_generations (project_id, application_id, generation) VALUES (1, 1, 'gen-0'), (99, 1, 'gen-x');
INSERT INTO inventory_graph.extraction_checkpoints (project_id, application_id, source_name, document_key, version, model_key, prompt_version, extraction, relations) VALUES
  (1, 1, 'repo', 'README.md', 'v-1', 'model-a', 'p1', '{"entities": [{"name": "Alpha"}]}', '[{"from": "Alpha", "to": "Beta"}]'),
  (99, 1, 'x', 'y', 'z', 'm', 'p', '{}', NULL);
INSERT INTO inventory_graph.extraction_rebuilds (project_id, application_id, source_name) VALUES (1, 1, 'repo'), (99, 1, 'x');
`

// refreshRows are the memory and the confirmations of the poller of Inventory
// sources. The ids are text.
const refreshRows = `
INSERT INTO elitea_runtime.inventory_refresh_sources (project_id, toolkit_id, source_id, next_poll_at, head_sha, etag, outcome) VALUES
  ('1', '1', '2', now(), repeat('a', 40), 'etag-1', 'up_to_date'),
  ('1', '2', '1', now(), '', '', ''),
  ('2', '1', '1', now(), '', '', ''),
  ('99', '1', '1', now(), '', '', ''),
  ('1', '1', '55', now(), '', '', '');
INSERT INTO elitea_runtime.inventory_refresh_grants (project_id, toolkit_id, source_id, actor_user_id, scope_hash, source_fingerprint) VALUES
  ('1', '1', '2', '7', repeat('b', 64), repeat('c', 64)), ('99', '1', '1', '7', repeat('b', 64), '');
INSERT INTO elitea_runtime.inventory_refresh_scan (singleton, last_scan_at, cursor_project_id) VALUES (true, now(), '2');
`

func guidOf(t *testing.T, pool *pgxpool.Pool, sql string) string {
	t.Helper()
	return scalar[string](t, pool, sql)
}

// objectGUIDs are the GUIDs of the objects that the rows name, read before the switch.
type objectGUIDs struct {
	project1, project2 string
	tool1p1, tool2p1   string
	tool1p2            string
}

func readGUIDs(t *testing.T, pool *pgxpool.Pool) objectGUIDs {
	t.Helper()
	return objectGUIDs{
		project1: guidOf(t, pool, `SELECT uuid::text FROM centry.project WHERE id = 1`),
		project2: guidOf(t, pool, `SELECT uuid::text FROM centry.project WHERE id = 2`),
		tool1p1:  guidOf(t, pool, `SELECT uuid::text FROM p_1.elitea_tools WHERE id = 1`),
		tool2p1:  guidOf(t, pool, `SELECT uuid::text FROM p_1.elitea_tools WHERE id = 2`),
		tool1p2:  guidOf(t, pool, `SELECT uuid::text FROM p_2.elitea_tools WHERE id = 1`),
	}
}

// switchOptions runs the whole list; the columns that other steps convert are
// claimed, as the other tests of the real list do.
func switchOptions(t *testing.T, pool *pgxpool.Pool, extra ...guidswitch.Step) guidswitch.Options {
	t.Helper()
	report, err := guidswitch.Check(context.Background(), pool, platformmigrations.IDColumns, guidswitch.DefaultRules())
	require.NoError(t, err)
	require.Empty(t, report.Problems, "the check finds nothing in the way, with the tables of the services in")
	var keys []string
	for _, d := range report.Deferred {
		keys = append(keys, d.Column)
	}
	o := guidswitch.Options{Confirm: true, Parallel: 4, AllowDeferred: true, NoMappingFile: true,
		Rules: guidswitch.DefaultRules(), Replacements: guidswitch.DefaultReplacements()}
	o.After = append([]guidswitch.Step{claimStep{keys: keys}}, extra...)
	return o
}

func count(t *testing.T, pool *pgxpool.Pool, table string) int {
	t.Helper()
	return scalar[int](t, pool, `SELECT count(*) FROM `+table)
}

func rows(t *testing.T, pool *pgxpool.Pool, sql string) []string {
	t.Helper()
	return column(t, pool, sql)
}

// The tables of the services are in the main database: every row of a wiki and a
// graph comes through, with the GUIDs of its project and toolkit.
func TestSwitchKeepsTheContentOfWikisAndGraphs(t *testing.T) {
	pool := realDatabase(t)
	fresh := realDatabase(t)
	ctx := context.Background()
	applyAll(t, pool, providerHistory(t, deepWikiMigrations, false))
	applyAll(t, pool, providerHistory(t, inventoryMigrations, false))
	exec(t, pool, toolkitRows)
	exec(t, pool, wikiRows)
	exec(t, pool, graphRows)
	exec(t, pool, refreshRows)
	g := readGUIDs(t, pool)

	// What the content is, without the ids, to compare after.
	const wikiContent = `SELECT string_agg(wiki_id || '|' || display_name || '|' || stats::text || '|' || COALESCE(active_generation, ''), ';' ORDER BY display_name) FROM public.wikis WHERE wiki_id <> 'wiki-gone'`
	const nodeContent = `SELECT string_agg(wiki_id || '|' || node_id || '|' || symbol_name || '|' || source_text, ';' ORDER BY symbol_name) FROM public.wiki_nodes WHERE wiki_id <> 'wiki-gone'`
	const entityContent = `SELECT string_agg(entity_id || '|' || name || '|' || embedding::text || '|' || embedding_text_hash, ';' ORDER BY entity_id) FROM inventory_graph.entities WHERE embedding IS NOT NULL`
	const checkpointContent = `SELECT string_agg(source_name || '|' || document_key || '|' || version || '|' || model_key || '|' || prompt_version || '|' || extraction::text || '|' || relations::text, ';') FROM inventory_graph.extraction_checkpoints WHERE model_key = 'model-a'`
	wikiBefore, nodeBefore := scalar[string](t, pool, wikiContent), scalar[string](t, pool, nodeContent)
	entityBefore, checkpointBefore := scalar[string](t, pool, entityContent), scalar[string](t, pool, checkpointContent)

	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, switchOptions(t, pool)))

	// DeepWiki: the wikis of the two projects stay, the wiki of the gone project goes.
	require.Equal(t, 2, count(t, pool, "public.wikis"))
	require.ElementsMatch(t, []string{g.project1, g.project2}, rows(t, pool, `SELECT project_id::text FROM public.wikis`))
	require.Equal(t, "g1", scalar[string](t, pool, `SELECT active_generation FROM public.wikis WHERE project_id = $1`, g.project1))
	require.Equal(t, wikiBefore, scalar[string](t, pool, wikiContent), "the wiki rows are the same but for the id")
	require.Equal(t, nodeBefore, scalar[string](t, pool, nodeContent), "the nodes are the same")
	require.Equal(t, 3, count(t, pool, "public.wiki_nodes"))
	require.Equal(t, 2, count(t, pool, "public.wiki_edges"))
	require.Equal(t, 1, count(t, pool, "public.wiki_bm25_meta"))
	require.Equal(t, 2, count(t, pool, "public.wiki_bm25_docs"))
	require.Equal(t, 1, count(t, pool, "public.wiki_bm25_terms"))
	require.Equal(t, 1, count(t, pool, "public.wiki_bm25_postings"))
	require.Equal(t, 2, count(t, pool, "public.wiki_sections"))
	require.Equal(t, 1, count(t, pool, "public.wiki_section_pages"))
	require.Equal(t, 1, count(t, pool, "public.wiki_stale_generations"))
	require.Equal(t, 1, count(t, pool, "deepwiki_build.builds"))
	require.Equal(t, g.project1, scalar[string](t, pool, `SELECT project_id::text FROM deepwiki_build.builds`))
	require.Equal(t, g.project1, scalar[string](t, pool, `SELECT project_id::text FROM public.wiki_sections LIMIT 1`))
	// The search index of a section still answers: the generated column is intact.
	require.Equal(t, 1, scalar[int](t, pool, `SELECT count(*) FROM public.wiki_sections WHERE fts @@ plainto_tsquery('deepwiki_porter', 'overview')`))
	// The keys are back: a delete of a wiki takes its nodes, and a project that no
	// one has cannot own a node.
	require.Equal(t, "CHECK ((project_id <> '00000000-0000-0000-0000-000000000000'::uuid))",
		scalar[string](t, pool, `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname = 'wikis_project_id_check'`))
	exec(t, pool, `DELETE FROM public.wikis WHERE project_id = $1`, g.project2)
	require.Equal(t, 2, count(t, pool, "public.wiki_nodes"), "the wiki of project two took its node with it")

	// Inventory: three graphs stay, with every row and the vectors of the entities.
	require.Equal(t, 3, count(t, pool, "inventory_graph.graphs"))
	require.ElementsMatch(t, []string{g.project1 + "/" + g.tool1p1, g.project1 + "/" + g.tool2p1, g.project2 + "/" + g.tool1p2},
		rows(t, pool, `SELECT project_id::text || '/' || application_id::text FROM inventory_graph.graphs`))
	require.Equal(t, 3, count(t, pool, "inventory_graph.entities"))
	require.Equal(t, entityBefore, scalar[string](t, pool, entityContent), "the vectors of the entities are the same")
	require.Equal(t, 1, count(t, pool, "inventory_graph.relations"))
	require.Equal(t, checkpointBefore, scalar[string](t, pool, checkpointContent), "the answers of the models are the same")
	require.Equal(t, 1, count(t, pool, "inventory_graph.documents"))
	require.Equal(t, 1, count(t, pool, "inventory_graph.vector_staged_generations"))
	require.Equal(t, 1, count(t, pool, "inventory_graph.extraction_rebuilds"))
	require.Equal(t, 1, count(t, pool, "inventory_graph.extraction_checkpoints"))
	require.Equal(t, "gen-1", scalar[string](t, pool, `SELECT vector_generation FROM inventory_graph.graphs WHERE application_id = $1`, g.tool1p1))
	// The source toolkit is text, and it is the GUID of the toolkit; a source that
	// names a toolkit that is gone goes.
	require.ElementsMatch(t, []string{g.tool2p1, g.tool1p2}, rows(t, pool, `SELECT toolkit_id FROM inventory_graph.sources`))
	require.Equal(t, 0, count(t, pool, "inventory_graph.deleted_toolkits"), "a tombstone names a toolkit that has no GUID")

	// The poller: its memory and the confirmations stay, with the GUIDs.
	require.Equal(t, 3, count(t, pool, "elitea_runtime.inventory_refresh_sources"))
	require.Equal(t, "up_to_date|etag-1|"+strings.Repeat("a", 40), scalar[string](t, pool,
		`SELECT outcome || '|' || etag || '|' || head_sha FROM elitea_runtime.inventory_refresh_sources WHERE project_id = $1 AND toolkit_id = $2 AND source_id = $3`, g.project1, g.tool1p1, g.tool2p1))
	require.ElementsMatch(t, []string{g.project1 + "/" + g.tool1p1 + "/" + g.tool2p1, g.project1 + "/" + g.tool2p1 + "/" + g.tool1p1, g.project2 + "/" + g.tool1p2 + "/" + g.tool1p2},
		rows(t, pool, `SELECT project_id || '/' || toolkit_id || '/' || source_id FROM elitea_runtime.inventory_refresh_sources`))
	require.Equal(t, 1, count(t, pool, "elitea_runtime.inventory_refresh_grants"))
	require.Equal(t, strings.Repeat("b", 64)+"|"+strings.Repeat("c", 64)+"|"+guidswitch.NilGUID, scalar[string](t, pool,
		`SELECT scope_hash || '|' || source_fingerprint || '|' || actor_user_id FROM elitea_runtime.inventory_refresh_grants WHERE project_id = $1`, g.project1), "a confirmation keeps its digests")
	require.Equal(t, g.project2, scalar[string](t, pool, `SELECT cursor_project_id FROM elitea_runtime.inventory_refresh_scan`))
	// The checks on the text ids accept a GUID and refuse a number.
	_, err := pool.Exec(ctx, `INSERT INTO elitea_runtime.inventory_refresh_grants (project_id, toolkit_id, source_id, actor_user_id, scope_hash) VALUES ('5', '6', '7', '1', repeat('d', 64))`)
	require.Error(t, err)
	exec(t, pool, `INSERT INTO elitea_runtime.inventory_refresh_grants (project_id, toolkit_id, source_id, actor_user_id, scope_hash) VALUES ($1, $2, $3, '00000000-0000-4000-8000-000000000001', repeat('d', 64))`, g.project1, g.tool2p1, g.tool1p1)

	// No number is left in any column of the services, and the catalog is a fresh
	// install after the changes that the list allows: the tables of a service are
	// not a difference.
	for _, table := range []string{"public.wikis", "inventory_graph.graphs", "inventory_graph.sources"} {
		require.Zero(t, scalar[int](t, pool, `SELECT count(*) FROM information_schema.columns WHERE table_schema || '.' || table_name = $1 AND data_type IN ('integer', 'bigint') AND column_name LIKE '%\_id'`, table), table)
	}
	have, err := guidswitch.ReadSignature(ctx, pool)
	require.NoError(t, err)
	want, err := guidswitch.ReadSignature(ctx, fresh)
	require.NoError(t, err)
	differences, err := guidswitch.Compare(have, want, platformmigrations.IDColumns)
	require.NoError(t, err)
	for _, d := range differences {
		for _, name := range []string{"wiki", "inventory_graph", "inventory_refresh", "deepwiki_build"} {
			require.NotContainsf(t, d, name, "a table of a service or the poller is a difference: %s", d)
		}
	}

	// The migrations of the services run after the upgrade. On the converted tables
	// they have nothing to do, also the second time, and they delete nothing.
	for i := 0; i < 2; i++ {
		exec(t, pool, guidMigration(t, deepWikiMigrations, "0013_guid_ids.sql"))
		exec(t, pool, guidMigration(t, inventoryMigrations, "0014_guid_ids.sql"))
	}
	require.Equal(t, 1, count(t, pool, "public.wikis"))
	require.Equal(t, 3, count(t, pool, "inventory_graph.entities"))
	require.Equal(t, entityBefore, scalar[string](t, pool, entityContent))

	// A second run of the switch has nothing to do.
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, switchOptions(t, pool)))
}

// The release before the first GUIDs can be older than the newest tables of a
// service: 7.11.0 ends at the 0010 file of both. The switch then runs on the tables
// that are there, and the later files of the service run on tables that hold GUIDs.
func TestTheLaterMigrationsOfTheServicesRunAfterTheSwitch(t *testing.T) {
	pool := realDatabase(t)
	ctx := context.Background()
	const released = 10
	wikiFiles, graphFiles := providerHistory(t, deepWikiMigrations, true), providerHistory(t, inventoryMigrations, true)
	applyAll(t, pool, wikiFiles[:released])
	applyAll(t, pool, graphFiles[:released])
	exec(t, pool, toolkitRows)
	exec(t, pool, `INSERT INTO public.wikis (project_id, wiki_id, repo, branch) VALUES (1, 'wiki-a', 'org/a', 'main')`)
	exec(t, pool, `INSERT INTO inventory_graph.graphs (project_id, application_id) VALUES (1, 1)`)
	g := readGUIDs(t, pool)

	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, switchOptions(t, pool)))
	applyAll(t, pool, wikiFiles[released:])
	applyAll(t, pool, graphFiles[released:])

	require.Equal(t, g.project1, scalar[string](t, pool, `SELECT project_id::text FROM public.wikis`))
	require.Equal(t, g.tool1p1, scalar[string](t, pool, `SELECT application_id::text FROM inventory_graph.graphs`))
	require.Zero(t, scalar[int](t, pool, `SELECT count(*) FROM information_schema.columns
WHERE table_schema IN ('public', 'inventory_graph') AND column_name IN ('project_id', 'application_id')
  AND (table_name LIKE 'wiki%' OR table_schema = 'inventory_graph') AND data_type <> 'uuid'`), "a table of a service still holds numbers")
	exec(t, pool, `INSERT INTO public.wiki_sections (project_id, wiki_id, section_id, page_key, ordinal) VALUES ($1, 'wiki-a', 's1', 'overview', 0)`, g.project1)
	exec(t, pool, `INSERT INTO public.wiki_section_pages (project_id, wiki_id, page_key, fingerprint) VALUES ($1, 'wiki-a', 'overview', 'fp')`, g.project1)
}

// A service that is not installed has no table, and its lines do nothing.
func TestSwitchWithoutTheTablesOfTheServices(t *testing.T) {
	pool := realDatabase(t)
	ctx := context.Background()
	exec(t, pool, toolkitRows)
	exec(t, pool, refreshRows)
	report, err := guidswitch.Check(ctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules())
	require.NoError(t, err)
	require.Empty(t, report.Problems)
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, switchOptions(t, pool)))
	require.Equal(t, 3, count(t, pool, "elitea_runtime.inventory_refresh_sources"))
	require.False(t, scalar[bool](t, pool, `SELECT to_regclass('public.wikis') IS NOT NULL`))
}

// A table of a service whose column has another type than the list says is a
// problem like any other column.
func TestAServiceTableWithAnotherTypeIsAProblem(t *testing.T) {
	pool := realDatabase(t)
	exec(t, pool, `CREATE TABLE public.wikis (project_id text NOT NULL, wiki_id text NOT NULL, PRIMARY KEY (project_id, wiki_id))`)
	report, err := guidswitch.Check(context.Background(), pool, platformmigrations.IDColumns, guidswitch.DefaultRules())
	require.NoError(t, err)
	var found bool
	for _, p := range report.Problems {
		if p.Column == "shared public.wikis.project_id" {
			found = true
			require.Contains(t, p.Problem, "the type is text")
		}
	}
	require.True(t, found, "%v", report.Problems)
}

// The database of a service with a column of another type than the list says is
// a problem that the check names, before anything is converted.
func TestAServiceDatabaseWithAnotherTypeIsAProblem(t *testing.T) {
	db, _ := newEmptyDatabase(t)
	exec(t, db, `CREATE TABLE public.wikis (project_id text NOT NULL, wiki_id text NOT NULL, PRIMARY KEY (project_id, wiki_id))`)
	problems, err := guidswitch.CheckProvider(context.Background(), db, guidswitch.ProviderDeepWiki, platformmigrations.IDColumns, guidswitch.DefaultRules())
	require.NoError(t, err)
	require.NotEmpty(t, problems)
	require.Contains(t, problems[0].Problem, "the type is text")
}

// The services have databases of their own. The main run gives the map to the
// converter of each, and the content comes through there too.
func TestSwitchKeepsTheContentInTheDatabasesOfTheServices(t *testing.T) {
	pool := realDatabase(t)
	ctx := context.Background()
	wiki, _ := newEmptyDatabase(t)
	graph, _ := newEmptyDatabase(t)
	applyAll(t, wiki, providerHistory(t, deepWikiMigrations, false))
	applyAll(t, graph, providerHistory(t, inventoryMigrations, false))
	exec(t, pool, toolkitRows)
	exec(t, wiki, wikiRows)
	exec(t, graph, graphRows)
	g := readGUIDs(t, pool)

	problems, err := guidswitch.CheckProvider(ctx, wiki, guidswitch.ProviderDeepWiki, platformmigrations.IDColumns, guidswitch.DefaultRules())
	require.NoError(t, err)
	require.Empty(t, problems)
	problems, err = guidswitch.CheckProvider(ctx, graph, guidswitch.ProviderInventory, platformmigrations.IDColumns, guidswitch.DefaultRules())
	require.NoError(t, err)
	require.Empty(t, problems)

	step := guidswitch.ProviderStep{
		Pools: map[string]*pgxpool.Pool{guidswitch.ProviderDeepWiki: wiki, guidswitch.ProviderInventory: graph},
		List:  platformmigrations.IDColumns,
	}
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, switchOptions(t, pool, step)))

	require.Equal(t, 2, count(t, wiki, "public.wikis"))
	require.ElementsMatch(t, []string{g.project1, g.project2}, rows(t, wiki, `SELECT project_id::text FROM public.wikis`))
	require.Equal(t, 3, count(t, wiki, "public.wiki_nodes"))
	require.Equal(t, 2, count(t, wiki, "public.wiki_sections"))
	require.Equal(t, 1, count(t, wiki, "deepwiki_build.builds"))
	require.Equal(t, 2, scalar[int](t, wiki, `SELECT count(*) FROM pg_constraint WHERE conname IN ('wiki_nodes_project_id_wiki_id_fkey', 'wiki_sections_project_id_wiki_id_fkey') AND contype = 'f'`),
		"the foreign keys came back")
	require.Equal(t, 3, count(t, graph, "inventory_graph.graphs"))
	require.Equal(t, 3, count(t, graph, "inventory_graph.entities"))
	require.Equal(t, "0.25,0.5,0.75", scalar[string](t, graph, `SELECT array_to_string(embedding, ',') FROM inventory_graph.entities WHERE entity_id = 'e1' AND project_id = $1`, g.project1))
	require.ElementsMatch(t, []string{g.tool2p1, g.tool1p2}, rows(t, graph, `SELECT toolkit_id FROM inventory_graph.sources`))
	require.Equal(t, 1, count(t, graph, "inventory_graph.extraction_checkpoints"))
	require.Equal(t, 0, count(t, graph, "inventory_graph.deleted_toolkits"))

	// The helper tables are gone from those databases, and the record stays.
	for _, db := range []*pgxpool.Pool{wiki, graph} {
		require.False(t, scalar[bool](t, db, `SELECT to_regclass('elitea_switch.guid_map') IS NOT NULL`))
		finished, err := guidswitch.Finished(ctx, db)
		require.NoError(t, err)
		require.True(t, finished)
	}

	// A second call finds the work done, and the migrations of the services have
	// nothing to do on the converted databases.
	detail, err := guidswitch.ConvertProvider(ctx, wiki, guidswitch.ProviderDeepWiki, platformmigrations.IDColumns, nil, guidswitch.Options{Rules: guidswitch.DefaultRules()})
	require.NoError(t, err)
	require.Equal(t, true, detail["finished before"])
	for i := 0; i < 2; i++ {
		exec(t, wiki, guidMigration(t, deepWikiMigrations, "0013_guid_ids.sql"))
		exec(t, graph, guidMigration(t, inventoryMigrations, "0014_guid_ids.sql"))
	}
	require.Equal(t, 2, count(t, wiki, "public.wikis"))
	require.Equal(t, 3, count(t, graph, "inventory_graph.graphs"))
}

// A database of a service that has no table yet is left alone: its own migration
// makes the tables with GUID columns.
func TestAServiceDatabaseWithoutTablesIsLeftAlone(t *testing.T) {
	pool := realDatabase(t)
	ctx := context.Background()
	empty, _ := newEmptyDatabase(t)
	exec(t, pool, toolkitRows)
	step := guidswitch.ProviderStep{Pools: map[string]*pgxpool.Pool{guidswitch.ProviderDeepWiki: empty}, List: platformmigrations.IDColumns}
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, switchOptions(t, pool, step)))
	require.False(t, scalar[bool](t, empty, `SELECT to_regnamespace('elitea_switch') IS NOT NULL`), "nothing was made in it")
	// The migration of the service then makes the tables, and the 0013 file turns the
	// empty tables into GUID tables.
	applyAll(t, empty, providerHistory(t, deepWikiMigrations, true))
	require.Equal(t, "uuid", scalar[string](t, empty, `SELECT data_type FROM information_schema.columns WHERE table_name = 'wikis' AND column_name = 'project_id'`))
}

// A table that still holds numbers when the migration of the service runs stops it
// with a clear text, and no row is deleted.
func TestTheMigrationsOfTheServicesRefuseRowsWithNumbers(t *testing.T) {
	wiki, _ := newEmptyDatabase(t)
	graph, _ := newEmptyDatabase(t)
	applyAll(t, wiki, providerHistory(t, deepWikiMigrations, false))
	applyAll(t, graph, providerHistory(t, inventoryMigrations, false))
	exec(t, wiki, wikiRows)
	exec(t, graph, graphRows)
	_, err := wiki.Exec(context.Background(), guidMigration(t, deepWikiMigrations, "0013_guid_ids.sql"))
	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr)
	require.Contains(t, pgErr.Message, "holds rows whose project is a number")
	require.Contains(t, pgErr.Hint, "elitea-migrate upgrade")
	_, err = graph.Exec(context.Background(), guidMigration(t, inventoryMigrations, "0014_guid_ids.sql"))
	require.ErrorAs(t, err, &pgErr)
	require.Contains(t, pgErr.Message, "holds rows whose project or toolkit is a number")
	require.Contains(t, pgErr.Hint, "elitea-migrate upgrade")
	require.Equal(t, 3, count(t, wiki, "public.wikis"), "nothing was deleted")
	require.Equal(t, 5, count(t, graph, "inventory_graph.graphs"), "nothing was deleted")
	require.Equal(t, "integer", scalar[string](t, wiki, `SELECT data_type FROM information_schema.columns WHERE table_name = 'wikis' AND column_name = 'project_id'`), "the migration is one transaction")
}

// A new install: empty tables get the new type, and a table of the platform that
// shares the schema is not touched.
func TestTheMigrationsOfTheServicesOnANewInstall(t *testing.T) {
	wiki, _ := newEmptyDatabase(t)
	graph, _ := newEmptyDatabase(t)
	exec(t, wiki, `CREATE TABLE public.schedules (id serial PRIMARY KEY, project_id bigint); INSERT INTO public.schedules (project_id) VALUES (4)`)
	applyAll(t, wiki, providerHistory(t, deepWikiMigrations, true))
	applyAll(t, graph, providerHistory(t, inventoryMigrations, true))
	for _, table := range []string{"public.wikis", "public.wiki_nodes", "public.wiki_bm25_postings", "public.wiki_sections", "deepwiki_build.builds"} {
		require.Equal(t, "uuid", scalar[string](t, wiki, `SELECT data_type FROM information_schema.columns WHERE table_schema || '.' || table_name = $1 AND column_name = 'project_id'`, table), table)
	}
	for _, table := range []string{"graphs", "entities", "relations", "sources", "documents", "deleted_toolkits", "vector_staged_generations", "extraction_checkpoints", "extraction_rebuilds"} {
		for _, column := range []string{"project_id", "application_id"} {
			require.Equal(t, "uuid", scalar[string](t, graph, `SELECT data_type FROM information_schema.columns WHERE table_schema = 'inventory_graph' AND table_name = $1 AND column_name = $2`, table, column), table+"."+column)
		}
	}
	require.Equal(t, "bigint", scalar[string](t, wiki, `SELECT data_type FROM information_schema.columns WHERE table_name = 'schedules' AND column_name = 'project_id'`), "a table of the platform is not the service's")
	require.Equal(t, 1, count(t, wiki, "public.schedules"))
	// A second run on a new install does nothing.
	exec(t, wiki, guidMigration(t, deepWikiMigrations, "0013_guid_ids.sql"))
	exec(t, graph, guidMigration(t, inventoryMigrations, "0014_guid_ids.sql"))
}
