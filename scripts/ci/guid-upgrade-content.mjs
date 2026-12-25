// Content that the GUID upgrade must keep (ADR-0068): a wiki of DeepWiki, a
// graph of Inventory with its paid answers of the model, and the state of the
// Inventory refresh. The rehearsal seeds them into the database of the older
// release, and after the switch and after a return it reads them again.
//
// The engines own their tables. They are made here with the migrations the
// older release had, in order, up to the one before the GUID migration. The
// GUID migration of each engine runs after the switch, as the migrate Job of
// the chart does, and must change nothing.

import fs from "node:fs";
import path from "node:path";

/** The project and the toolkits that the content hangs on. The seed has them in every project from 2. */
export const CONTENT = Object.freeze({ project: 2, graphToolkit: 1, sourceToolkit: 2, goneToolkit: 99 });

const ENGINES = Object.freeze({
  deepwiki: { dir: "services/elitea-deepwiki-engine/migrations", guid: "0013_guid_ids.sql" },
  inventory: { dir: "services/elitea-inventory-engine/migrations", guid: "0014_guid_ids.sql" },
});

/** The migration files of an engine before its GUID migration, in order. */
export function engineHistory(root, engine) {
  const { dir, guid } = ENGINES[engine];
  return fs
    .readdirSync(path.join(root, dir))
    .filter((f) => /^\d{4}_.*\.sql$/.test(f) && f < guid)
    .sort()
    .map((f) => path.join(root, dir, f));
}

/** The GUID migration of an engine. */
export function engineGuidMigration(root, engine) {
  const { dir, guid } = ENGINES[engine];
  return path.join(root, dir, guid);
}

/** The rows of one wiki, one graph and one refresh source of the project, with numbers as the older release wrote them. */
export function contentSql() {
  const { project: p, graphToolkit: g, sourceToolkit: s, goneToolkit: gone } = CONTENT;
  return `
INSERT INTO public.wikis (project_id, wiki_id, repo, branch, display_name, stats)
VALUES (${p}, 'gup-repo', 'example/gup', 'main', 'Rehearsal wiki', '{"pages": 2}');
INSERT INTO public.wiki_nodes (project_id, wiki_id, node_id, rel_path, source_text, docstring)
VALUES (${p}, 'gup-repo', 'n1', 'src/a.rs', 'fn generated_page() {}', 'A page that cost a model call'),
       (${p}, 'gup-repo', 'n2', 'src/b.rs', 'fn second_page() {}', 'Another page');
INSERT INTO public.wiki_edges (project_id, wiki_id, source_id, target_id, rel_type)
VALUES (${p}, 'gup-repo', 'n1', 'n2', 'calls');

INSERT INTO inventory_graph.graphs (project_id, application_id, attributes, revision)
VALUES (${p}, ${g}, '{"kind": "rehearsal"}', 3);
INSERT INTO inventory_graph.entities (project_id, application_id, entity_id, ordinal, attributes, embedding)
VALUES (${p}, ${g}, 'e1', 0, '{"name": "Entity One", "type": "service", "note": "kept"}', '{0.5,0.25,0.125}');
INSERT INTO inventory_graph.sources (project_id, application_id, toolkit_id, toolkit_name, toolkit_type, status)
VALUES (${p}, ${g}, '${s}', 'source toolkit', 'git', 'completed');
INSERT INTO inventory_graph.extraction_checkpoints (project_id, application_id, source_name, document_key, version, model_key, prompt_version, extraction)
VALUES (${p}, ${g}, 'source toolkit', 'doc-1', 'v1', 'model-a', 'p1', '{"entities": ["paid answer"]}');
-- The tombstone of a toolkit that no longer exists names a number without a GUID.
INSERT INTO inventory_graph.deleted_toolkits (project_id, application_id)
VALUES (${p}, ${gone});

INSERT INTO elitea_runtime.inventory_refresh_sources (project_id, toolkit_id, source_id, head_sha, etag, pending, next_poll_at)
VALUES ('${p}', '${g}', '${s}', repeat('a', 40), 'etag-1', true, now());
INSERT INTO elitea_runtime.inventory_refresh_grants (project_id, toolkit_id, source_id, actor_user_id, scope_hash, source_fingerprint)
VALUES ('${p}', '${g}', '${s}', '1', repeat('b', 64), repeat('c', 64));
`;
}

/**
 * What the content says, as one JSON text per question. The project, toolkit and
 * source columns are read as text, so the same questions work on numbers and on
 * GUIDs; "type" names the column type.
 */
export const FACTS = Object.freeze({
  wikis: `SELECT count(*) || ' ' || pg_typeof(project_id)::text || ' ' || string_agg(display_name || '/' || (stats->>'pages'), ',') FROM public.wikis GROUP BY project_id`,
  wiki_nodes: `SELECT string_agg(node_id || ':' || source_text || ':' || docstring, '|' ORDER BY node_id) FROM public.wiki_nodes`,
  wiki_edges: `SELECT string_agg(source_id || '>' || target_id || ':' || rel_type, '|') FROM public.wiki_edges`,
  graph: `SELECT revision || ' ' || attributes::text || ' ' || pg_typeof(project_id)::text || ' ' || pg_typeof(application_id)::text FROM inventory_graph.graphs`,
  entity: `SELECT name || ' ' || type || ' ' || embedding::text || ' ' || attributes::text FROM inventory_graph.entities`,
  checkpoint: `SELECT source_name || ' ' || document_key || ' ' || model_key || ' ' || extraction::text FROM inventory_graph.extraction_checkpoints`,
  sources: `SELECT count(*) FROM inventory_graph.sources`,
  tombstones: `SELECT count(*) FROM inventory_graph.deleted_toolkits`,
  refresh: `SELECT head_sha || ' ' || etag || ' ' || pending::text FROM elitea_runtime.inventory_refresh_sources`,
  grant: `SELECT scope_hash || ' ' || source_fingerprint || ' ' || actor_user_id FROM elitea_runtime.inventory_refresh_grants`,
});

/** The ids that the content holds, as text, in the order project, graph toolkit, source toolkit. */
export const IDS = Object.freeze({
  wikiProject: `SELECT project_id::text FROM public.wikis`,
  nodeProject: `SELECT DISTINCT project_id::text FROM public.wiki_nodes`,
  graphProject: `SELECT project_id::text FROM inventory_graph.graphs`,
  graphToolkit: `SELECT application_id::text FROM inventory_graph.graphs`,
  sourceToolkit: `SELECT toolkit_id FROM inventory_graph.sources`,
  refreshIds: `SELECT project_id || ' ' || toolkit_id || ' ' || source_id FROM elitea_runtime.inventory_refresh_sources`,
  grantIds: `SELECT project_id || ' ' || toolkit_id || ' ' || source_id FROM elitea_runtime.inventory_refresh_grants`,
});

/** Reads every fact with `query(sql)` (it returns the text of the one value). */
export function readFacts(query, questions = FACTS) {
  const out = {};
  for (const [name, sql] of Object.entries(questions)) out[name] = query(sql);
  return out;
}

/** The names of the facts that differ between two readings, as "name: before -> after". */
export function factDifferences(a, b) {
  return Object.keys({ ...a, ...b })
    .filter((k) => a[k] !== b[k])
    .map((k) => `${k}: ${JSON.stringify(a[k])} -> ${JSON.stringify(b[k])}`);
}

/**
 * The facts after the switch. The column types and the ids change; the text, the
 * numbers and the arrays do not. A fact that names a type is compared with the
 * type in its new form.
 */
export function expectedAfter(before) {
  return {
    ...before,
    wikis: before.wikis.replace(" integer ", " uuid "),
    graph: before.graph.replaceAll(" bigint", " uuid"),
    // The tombstone names a toolkit that has no GUID: it is removed.
    tombstones: "0",
  };
}

/** The ids after the switch must be the GUIDs of the objects the numbers named. */
export function idProblems(ids, guids) {
  const problems = [];
  const same = (name, want) => {
    if (ids[name] !== want) problems.push(`${name}: ${JSON.stringify(ids[name])}, want ${JSON.stringify(want)}`);
  };
  same("wikiProject", guids.project);
  same("nodeProject", guids.project);
  same("graphProject", guids.project);
  same("graphToolkit", guids.graphToolkit);
  same("sourceToolkit", guids.sourceToolkit);
  same("refreshIds", `${guids.project} ${guids.graphToolkit} ${guids.sourceToolkit}`);
  same("grantIds", `${guids.project} ${guids.graphToolkit} ${guids.sourceToolkit}`);
  return problems;
}

/** The questions that give the GUID of each object, from the mapping the upgrade keeps. */
export const GUID_SQL = Object.freeze({
  project: `SELECT guid::text FROM elitea_audit.guid_number_map WHERE kind = 'project' AND old_project_number = ${CONTENT.project} AND old_number = ${CONTENT.project}`,
  graphToolkit: `SELECT guid::text FROM elitea_audit.guid_number_map WHERE kind = 'toolkit' AND old_project_number = ${CONTENT.project} AND old_number = ${CONTENT.graphToolkit}`,
  sourceToolkit: `SELECT guid::text FROM elitea_audit.guid_number_map WHERE kind = 'toolkit' AND old_project_number = ${CONTENT.project} AND old_number = ${CONTENT.sourceToolkit}`,
});
