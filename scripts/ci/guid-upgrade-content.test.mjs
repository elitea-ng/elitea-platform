import assert from "node:assert/strict";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

import { CONTENT, FACTS, contentSql, engineGuidMigration, engineHistory, expectedAfter, factDifferences, idProblems, readFacts } from "./guid-upgrade-content.mjs";

const ROOT = fileURLToPath(new URL("../../", import.meta.url));

test("the history of an engine ends before its GUID migration and the GUID migration is the next file", () => {
  for (const [engine, last, guid] of [
    ["deepwiki", "0012_wiki_section_pages.sql", "0013_guid_ids.sql"],
    ["inventory", "0013_source_indexed_commit.sql", "0014_guid_ids.sql"],
  ]) {
    const files = engineHistory(ROOT, engine).map((f) => f.split("/").pop());
    assert.equal(files.at(-1), last);
    assert.equal(files[0].slice(0, 4), "0001");
    assert.ok(!files.includes(guid));
    assert.ok(engineGuidMigration(ROOT, engine).endsWith(guid));
  }
});

test("the content names the project and toolkits it hangs on, and every fact has a question", () => {
  const sql = contentSql();
  for (const table of ["public.wikis", "public.wiki_nodes", "inventory_graph.graphs", "inventory_graph.entities", "inventory_graph.extraction_checkpoints", "elitea_runtime.inventory_refresh_grants"]) {
    assert.ok(sql.includes(table), table);
  }
  assert.ok(sql.includes(`${CONTENT.goneToolkit}`));
  assert.deepEqual(Object.keys(FACTS).sort(), ["checkpoint", "entity", "grant", "graph", "refresh", "sources", "tombstones", "wiki_edges", "wiki_nodes", "wikis"]);
});

const before = {
  wikis: "1 integer Rehearsal wiki/2",
  graph: '3 {"kind": "rehearsal"} bigint bigint',
  tombstones: "1",
  entity: "Entity One service {0.5,0.25,0.125}",
};

test("after the switch only the types of the ids change, and the tombstone of a toolkit without a GUID is gone", () => {
  const after = expectedAfter(before);
  assert.equal(after.wikis, "1 uuid Rehearsal wiki/2");
  assert.equal(after.graph, '3 {"kind": "rehearsal"} uuid uuid');
  assert.equal(after.tombstones, "0");
  assert.equal(after.entity, before.entity);
  assert.deepEqual(factDifferences(after, { ...after }), []);
});

test("a lost row or a changed answer is a difference", () => {
  const after = expectedAfter(before);
  assert.deepEqual(factDifferences(after, { ...after, wikis: "" }), ['wikis: "1 uuid Rehearsal wiki/2" -> ""']);
  assert.equal(factDifferences(after, { ...after, entity: "Entity One service {0.5,0.25}" }).length, 1);
});

test("the ids must be the GUIDs, and a number that is left is named", () => {
  const guids = { project: "p", graphToolkit: "g", sourceToolkit: "s" };
  const good = { wikiProject: "p", nodeProject: "p", graphProject: "p", graphToolkit: "g", sourceToolkit: "s", refreshIds: "p g s", grantIds: "p g s" };
  assert.deepEqual(idProblems(good, guids), []);
  const bad = idProblems({ ...good, refreshIds: "2 1 2", sourceToolkit: "2" }, guids);
  assert.equal(bad.length, 2);
  assert.match(bad.join(" "), /refreshIds/);
});

test("readFacts asks every question once", () => {
  const asked = [];
  const got = readFacts((sql) => (asked.push(sql), "x"), { a: "A", b: "B" });
  assert.deepEqual(asked, ["A", "B"]);
  assert.deepEqual(got, { a: "x", b: "x" });
});
