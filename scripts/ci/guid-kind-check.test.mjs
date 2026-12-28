import assert from "node:assert/strict";
import { test } from "node:test";

import { MAPPING_SQL, afterSql, beforeSql, kindProblems, kindSummary, mappingFromRows, parseAfter, parseBefore, parseMapping } from "./guid-kind-check.mjs";
import { readKindTable } from "./guid-kinds.mjs";

const kinds = [
  { name: "project", table: "centry.project", shared: true, inMap: true, keepSeq: false, parent: "", waiting: "" },
  { name: "agent", table: "applications", shared: false, inMap: true, keepSeq: false, parent: "", waiting: "" },
  { name: "tag", table: "tags", shared: false, inMap: true, keepSeq: true, parent: "", waiting: "" },
  { name: "message_item", table: "chat_message_items", shared: false, inMap: false, keepSeq: true, parent: "", waiting: "" },
  { name: "canvas_item", table: "chat_messages_canvas", shared: false, inMap: false, keepSeq: false, parent: "message_item", waiting: "" },
];
const before = {
  project: { tables: 1, rows: 3, idsum: 6 },
  agent: { tables: 3, rows: 4, idsum: 8 },
  tag: { tables: 3, rows: 2, idsum: 2 },
  message_item: { tables: 3, rows: 5, idsum: 15 },
  canvas_item: { tables: 3, rows: 2, idsum: 4 },
};
const after = {
  project: { tables: 1, rows: 3, uuidTables: 1, nil: 0, seqsum: 0, seqNull: 0, seqTables: 0 },
  agent: { tables: 3, rows: 4, uuidTables: 3, nil: 0, seqsum: 0, seqNull: 0, seqTables: 0 },
  tag: { tables: 3, rows: 2, uuidTables: 3, nil: 0, seqsum: 2, seqNull: 0, seqTables: 3 },
  message_item: { tables: 3, rows: 5, uuidTables: 3, nil: 0, seqsum: 15, seqNull: 0, seqTables: 3 },
  canvas_item: { tables: 3, rows: 2, uuidTables: 3, nil: 0, seqsum: 0, seqNull: 0, seqTables: 0 },
};
const mapping = { project: { rows: 3, sum: 6, nil: 0 }, agent: { rows: 4, sum: 8, nil: 0 }, tag: { rows: 2, sum: 2, nil: 0 }, listing_version: { rows: 9, sum: 9, nil: 0 } };
const run = (over = {}) => kindProblems(kinds, { before, after, mapping, requireRows: true, ...over });

test("a database that the switch converted well has no problem", () => {
  assert.deepEqual(run().problems, []);
});

test("a kind without a row in the seed is a problem, except where it is named", () => {
  const empty = { ...before, tag: { tables: 3, rows: 0, idsum: 0 } };
  assert.deepEqual(run({ before: empty }).problems.filter((p) => p.startsWith("tag: the seed")), ["tag: the seed wrote no row"]);
  assert.ok(!run({ before: empty, requireRows: false }).problems.some((p) => p.includes("the seed wrote")));
});

test("a table that the release did not have is reported as not checked, never as a failure", () => {
  const out = run({ before: { ...before, tag: { tables: 0, rows: 0, idsum: 0 } } });
  assert.deepEqual(out.notChecked, ["tag: no table in the database before the switch"]);
  assert.deepEqual(out.problems, []);
});

test("rows lost, an id that is not a uuid and a nil GUID are found", () => {
  const bad = { ...after, agent: { ...after.agent, rows: 3, uuidTables: 2, nil: 1 } };
  const found = run({ after: bad }).problems;
  assert.ok(found.includes("agent: 3 rows after the switch, 4 before"));
  assert.ok(found.includes("agent: the id column is a uuid in 2 of 3 tables"));
  assert.ok(found.includes("agent: 1 rows have the nil GUID"));
});

test("a kind that keeps its number must hold the old ids in seq", () => {
  assert.ok(run({ after: { ...after, tag: { ...after.tag, seqsum: 9 } } }).problems.includes("tag: the numbers in seq add up to 9, the old ids to 2"));
  assert.ok(run({ after: { ...after, tag: { ...after.tag, seqNull: 1 } } }).problems.includes("tag: 1 rows have no seq"));
  assert.ok(run({ after: { ...after, message_item: { ...after.message_item, seqTables: 0 } } }).problems.includes("message_item: seq is missing in 3 of 3 tables"));
});

test("on a leg that opens the platform a table may have grown, never shrunk", () => {
  const grown = { ...after, tag: { ...after.tag, rows: 3, seqsum: 9 } };
  assert.ok(run({ after: grown }).problems.includes("tag: 3 rows after the switch, 2 before"));
  assert.deepEqual(run({ after: grown, rowsMayGrow: true }).problems, []);
  const lost = { ...after, tag: { ...after.tag, rows: 1 } };
  assert.ok(run({ after: lost, rowsMayGrow: true }).problems.includes("tag: 1 rows after the switch, 2 before"));
});

test("rows that the conversion removes on purpose are missing in the table and stay in the mapping", () => {
  const less = { ...after, tag: { ...after.tag, rows: 1, seqsum: 1 } };
  assert.deepEqual(run({ after: less, dropped: { tag: { rows: 1, idsum: 1 } } }).problems, []);
  assert.ok(run({ dropped: { tag: { rows: 1, idsum: 1 } } }).problems.includes("tag: 2 rows after the switch, 1 before"), "a row that should have gone is found");
});

test("on a leg that opens the platform the mapping may hold rows of the new migrations, never fewer", () => {
  const more = { ...mapping, agent: { rows: 5, sum: 13, nil: 0 } };
  assert.deepEqual(run({ mapping: more, rowsMayGrow: true }).problems, []);
  assert.ok(run({ mapping: { ...mapping, agent: { rows: 3, sum: 6, nil: 0 } }, rowsMayGrow: true }).problems.includes("agent: the mapping has 3 rows, the table had 4"));
});

test("the mapping has as many rows as the table, with the same old numbers; a kind that is not mapped has none", () => {
  assert.ok(run({ mapping: { ...mapping, agent: { rows: 5, sum: 8, nil: 0 } } }).problems.includes("agent: the mapping has 5 rows, the table had 4"));
  assert.ok(run({ mapping: { ...mapping, agent: { rows: 4, sum: 9, nil: 0 } } }).problems.some((p) => p.startsWith("agent: the old numbers of the mapping")));
  assert.ok(run({ mapping: { ...mapping, agent: { rows: 4, sum: 8, nil: 1 } } }).problems.includes("agent: 1 mapping rows have the nil GUID"));
  assert.ok(run({ mapping: { ...mapping, message_item: { rows: 5, sum: 15, nil: 0 } } }).problems.length === 0, "a kind that is not mapped is not compared");
  assert.ok(run({ mapping: { ...mapping, ghost: { rows: 1, sum: 1, nil: 0 } } }).problems.includes("the mapping holds the kind ghost, which kindTable does not list as a mapped kind"));
});

test("the mapping file gives the same counts as the table", () => {
  const guid = "11111111-1111-4111-8111-111111111111";
  assert.deepEqual(mappingFromRows([{ kind: "agent", old: 1, guid }, { kind: "agent", old: 2, guid }, { kind: "tag", old: 5, guid: "00000000-0000-0000-0000-000000000000" }]), {
    agent: { rows: 2, sum: 3, nil: 0 },
    tag: { rows: 1, sum: 5, nil: 1 },
  });
});

test("the answers of the queries are read", () => {
  assert.deepEqual(parseBefore("agent|3|4|8\n\ntag|0|0|0\n"), { agent: { tables: 3, rows: 4, idsum: 8 }, tag: { tables: 0, rows: 0, idsum: 0 } });
  assert.deepEqual(parseAfter("tag|3|2|3|0|2|0|3"), { tag: { tables: 3, rows: 2, uuidTables: 3, nil: 0, seqsum: 2, seqNull: 0, seqTables: 3 } });
  assert.deepEqual(parseMapping("agent|4|8|0"), { agent: { rows: 4, sum: 8, nil: 0 } });
});

test("the queries name every kind of kindTable, once, and read the mapping table", () => {
  const all = readKindTable();
  for (const sql of [beforeSql(all), afterSql(all)]) {
    for (const k of all) assert.equal(sql.split(`('${k.name}',`).length, 2, k.name);
  }
  assert.match(beforeSql(all), /\('agent', '\^p_\(\[0-9\]\+\|\[0-9a-f\]\{32\}\)\$', 'applications'\)/);
  assert.match(beforeSql(all), /\('bucket', '\^elitea_storage\$', 'buckets'\)/);
  assert.match(MAPPING_SQL, /elitea_audit\.guid_number_map/);
});

test("the summary says what was checked", () => {
  assert.match(kindSummary(kinds, before, ["x: none"]), /5 kinds with rows of 5 that have a table, of 5 in kindTable; not checked: x: none/);
});

test("the schemas named to be skipped are left out of the count of the tables of a kind", () => {
  const all = readKindTable();
  const plain = afterSql(all);
  const skipped = afterSql(all, { skipSchemas: ["p_0123456789abcdef0123456789abcdef"] });
  assert.ok(!plain.includes("<> ALL"));
  assert.ok(skipped.includes("n.nspname <> ALL (ARRAY['p_0123456789abcdef0123456789abcdef']::text[])"));
  // The condition is in the join, so a kind whose only table is in a skipped schema is still listed.
  assert.ok(skipped.indexOf("LEFT JOIN pg_namespace n ON n.nspname ~ v.ns AND n.nspname <> ALL") > 0);
});
