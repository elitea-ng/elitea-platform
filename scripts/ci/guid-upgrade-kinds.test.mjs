import assert from "node:assert/strict";
import { test } from "node:test";

import { checkKindsAfter, droppedRows, listKinds, projectNumbers, reportSeed, seedOldRelease } from "./guid-upgrade-kinds.mjs";
import { readKindTable } from "./guid-kinds.mjs";

const kinds = readKindTable();

class FakeReport {
  items = [];
  check(name, ok, detail = "") {
    this.items.push({ name, ok: Boolean(ok), detail });
    return ok;
  }
  pass(name, detail = "") {
    this.items.push({ name, ok: true, detail });
  }
  get failed() {
    return this.items.filter((i) => !i.ok);
  }
}

test("project numbers are read from the output of the query and nothing else", () => {
  assert.deepEqual(projectNumbers("1\n2\nCOMMIT\n\n"), [1, 2]);
  assert.deepEqual(projectNumbers(""), []);
});

test("the self-test rows are read, and an answer without them stops the leg", () => {
  assert.deepEqual(droppedRows("self-test|0|0\n"), {});
  assert.throws(() => droppedRows(""), /cannot be read/);
});

test("the kinds are listed, and a long list is cut", () => {
  assert.equal(listKinds([]), "none");
  assert.equal(listKinds(["a", "b"]), "a, b");
  assert.match(listKinds(Array.from({ length: 200 }, (_, i) => `kind_${i}`)), /\.\.\. \(200 kinds\)$/);
});

const lineOf = (k, tables, rows, idsum) => `${k.name}|${tables}|${rows}|${idsum}`;

test("a release is seeded tolerantly in its first two project schemas and its counts are read", () => {
  const sent = [];
  const sql = (db, text) => {
    sent.push(text);
    if (text.includes("pg_namespace WHERE nspname ~ '^p_[0-9]+$'")) return "1\n2\n3";
    if (text.includes("self-test|")) return "self-test|1|4";
    if (text.includes("pg_temp.gsw_put")) return "BEGIN\nagent|ok\nlisting|no table elitea_marketplace.listings\nCOMMIT";
    return kinds.map((k) => lineOf(k, k.name === "listing" ? 0 : 1, k.name === "agent" ? 2 : 0, k.name === "agent" ? 3 : 0)).join("\n");
  };
  const seed = seedOldRelease(sql, { kinds });
  assert.deepEqual(seed.projects, [1, 2, 3]);
  assert.deepEqual(seed.seeded, ["agent"]);
  assert.deepEqual(seed.skipped, { listing: "no table elitea_marketplace.listings" });
  const seedScript = sent.find((t) => t.includes("pg_temp.gsw_put"));
  assert.ok(seedScript.includes("'p_1.applications'") && seedScript.includes("'p_2.applications'") && !seedScript.includes("'p_3.applications'"));
  assert.ok(seedScript.includes(", false, false);"), "tolerant");
  assert.equal(seed.before.agent.rows, 2);
  assert.deepEqual(seed.dropped, { suspension: { rows: 1, idsum: 4 } });
});

test("a database with no project schema is reported and nothing is seeded", () => {
  const seed = seedOldRelease((db, text) => (text.includes("self-test|") ? "self-test|0|0" : ""), { kinds });
  const report = new FakeReport();
  reportSeed(report, seed, "7.11.0");
  assert.ok(report.failed.some((i) => i.name.includes("has a project schema")));
});

test("the seed report names the kinds with no table and the kinds the release refused", () => {
  const before = Object.fromEntries(kinds.map((k) => [k.name, { tables: k.name === "listing" ? 0 : 1, rows: k.name === "tag" ? 0 : 1, idsum: 1 }]));
  const seed = { projects: [1], seeded: ["agent"], skipped: { listing: "no table x", tag: "failed: no column" }, before, kinds };
  const report = new FakeReport();
  reportSeed(report, seed, "8.0.0");
  assert.deepEqual(report.failed, []);
  const text = report.items.map((i) => `${i.name} ${i.detail}`).join("\n");
  assert.match(text, /no table in 8\.0\.0: listing/);
  assert.match(text, /tag \(failed: no column\)/);
  const bad = { ...seed, seeded: ["agent", "tag"] };
  const report2 = new FakeReport();
  reportSeed(report2, bad, "8.0.0");
  assert.deepEqual(report2.failed.map((i) => i.detail), ["tag"]);
});

test("after the upgrade the converted database is compared with the counts before and the mapping table", () => {
  const before = Object.fromEntries(kinds.map((k) => [k.name, { tables: 1, rows: 2, idsum: 3 }]));
  const seed = { projects: [1], seeded: [], skipped: {}, before, kinds };
  const afterLines = kinds.map((k) => `${k.name}|1|2|1|0|${k.keepSeq ? 3 : 0}|0|${k.keepSeq ? 1 : 0}`).join("\n");
  const mappingLines = kinds.filter((k) => k.inMap && !k.parent).map((k) => `${k.name}|2|3|0`).join("\n");
  const run = (mapping) => {
    const report = new FakeReport();
    checkKindsAfter((db, text) => (text.includes("guid_number_map") ? mapping : afterLines), seed, report, { label: "upgrade" });
    return report;
  };
  assert.deepEqual(run(mappingLines).failed, []);
  const wrong = run(mappingLines.replace(/^agent\|2\|3\|0$/m, "agent|1|3|0"));
  assert.match(wrong.failed[0].detail, /agent: the mapping has 1 rows, the table had 2/);
});
