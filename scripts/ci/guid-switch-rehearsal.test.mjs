import assert from "node:assert/strict";
import crypto from "node:crypto";
import { readdirSync } from "node:fs";
import { test } from "node:test";

import {
  KNOWN_DIFFERENCES,
  formatSeconds,
  mappingProblems,
  oldAgentStateFiles,
  parseMapping,
  parseStepLog,
  renderReport,
  rowCountProblems,
  tenantTotal,
  unknownDifferences,
  withDatabase,
} from "./guid-switch-rehearsal.mjs";

test("the older agent-state history stops before the migration that makes GUID columns", () => {
  const files = oldAgentStateFiles(readdirSync(new URL("../../services/elitea-main/migrations/agentstate/", import.meta.url)));
  assert.equal(files.length, 19);
  assert.match(files[0], /^0001_/);
  assert.ok(!files.some((name) => name.includes("project_guid_columns")));
});

const G1 = "0e9b5fce-0b65-4fcd-a2c7-b0c63990a542";
const G2 = "ae970a4c-5609-45e6-9e3f-110c347e87cc";

test("withDatabase changes only the database of the URL", () => {
  assert.equal(withDatabase("postgres://u:p@localhost:5432/postgres?sslmode=disable", "gsw_prep"), "postgres://u:p@localhost:5432/gsw_prep?sslmode=disable");
});

test("the step log gives the time since the step before", () => {
  const log = [
    '{"time":"2026-12-23T10:00:02.000Z","level":"INFO","msg":"guidswitch: step finished","step":"map","units":14}',
    "not json",
    '{"time":"2026-12-23T10:00:02.500Z","level":"INFO","msg":"other"}',
    '{"time":"2026-12-23T10:00:05.000Z","level":"INFO","msg":"guidswitch: step finished","step":"drop","units":173}',
  ].join("\n");
  const steps = parseStepLog(log, Date.parse("2026-12-23T10:00:00.000Z"));
  assert.deepEqual(steps, [
    { name: "map", units: 14, seconds: 2 },
    { name: "drop", units: 173, seconds: 3 },
  ]);
});

test("a mapping file with another header is refused", () => {
  assert.throws(() => parseMapping("a,b\n1,2"), /unexpected header/);
  assert.deepEqual(parseMapping(`kind,project_number,old_number,guid,old_digest,new_digest\nagent,2,1,${G1},,\n`), [{ kind: "agent", project: 2, old: 1, guid: G1, oldDigest: "", newDigest: "" }]);
  assert.throws(() => parseMapping(`kind,project_number,old_number,guid\nagent,2,1,${G1}\n`), /unexpected header/);
});

function mapping(rows) {
  const bytes = Buffer.from(`kind,project_number,old_number,guid,old_digest,new_digest\n${rows.join("\n")}\n`);
  return { bytes, sum: `${crypto.createHash("sha256").update(bytes).digest("hex")}  map.csv\n`, parsed: parseMapping(bytes.toString()) };
}

test("a digest in the mapping file needs both columns, as 64 hexadecimal digits, and they differ", () => {
  const h = (c) => c.repeat(64);
  const sound = mapping([`agent_version,1,1,${G1},${h("a")},${h("b")}`]);
  assert.deepEqual(mappingProblems(sound.parsed, sound.sum, sound.bytes, {}), []);
  for (const row of [`agent_version,1,1,${G1},${h("a")},`, `agent_version,1,1,${G1},${h("a")},${h("a")}`, `agent_version,1,1,${G1},xyz,${h("b")}`]) {
    const m = mapping([row]);
    assert.ok(mappingProblems(m.parsed, m.sum, m.bytes, {}).some((p) => /digest/.test(p)), row);
  }
});

test("a sound mapping file has no problem", () => {
  const m = mapping([`project,1,1,${G1},,`, `agent,1,1,${G2},,`]);
  assert.deepEqual(mappingProblems(m.parsed, m.sum, m.bytes, { project: 1, agent: 1 }), []);
});

test("a wrong checksum, a repeated GUID, a bad form and a wrong count are each found", () => {
  const m = mapping([`project,1,1,${G1},,`, `agent,1,1,${G1}`, "agent,1,2,not-a-guid"]);
  const problems = mappingProblems(m.parsed, "0".repeat(64), m.bytes, { project: 1, agent: 3 });
  assert.ok(problems.some((p) => /SHA-256/.test(p)));
  assert.ok(problems.some((p) => /twice/.test(p)));
  assert.ok(problems.some((p) => /not a version 4/.test(p)));
  assert.ok(problems.some((p) => /has 2 agent rows, the database had 3/.test(p)));
});

test("a listing version may share the GUID of its twin", () => {
  const m = mapping([`agent,1,1,${G1}`, `listing_version,1,1,${G1}`]);
  assert.deepEqual(mappingProblems(m.parsed, m.sum, m.bytes, {}), []);
});

test("only the tracked differences from a fresh install pass", () => {
  const known = "column elitea_runtime.legal_holds.project_guid: only in the converted database";
  const other = "column public.x.y: type uuid, want integer";
  const tracked = [{ pattern: /legal_holds\.project_guid: only in the converted database$/, why: "an example for this test" }];
  assert.deepEqual(unknownDifferences([known, "", other], tracked), [other]);
  assert.deepEqual(unknownDifferences([known, "", other]), [known, other], "nothing is tracked now");
  assert.ok(KNOWN_DIFFERENCES.every((k) => k.why.length > 20), "every known difference says why");
});

test("rows lost in a table are found, also in a tenant schema that was renamed", () => {
  const before = { "p_1.chats": 5, "p_2.chats": 5, "centry.project": 2, "elitea_runtime.security_signal_counters": 2, "centry.audit_events": 10 };
  const guid = { 1: G1, 2: G2 };
  const key = (n) => `p_${guid[n].replaceAll("-", "")}.chats`;
  const good = { [key(1)]: 5, [key(2)]: 5, "centry.project": 2, "elitea_runtime.security_signal_counters": 0, "centry.audit_events": 12 };
  assert.deepEqual(rowCountProblems(before, good, guid), []);
  assert.match(rowCountProblems(before, { ...good, [key(2)]: 4 }, guid)[0], /was?|4 rows, were 5/);
  assert.match(rowCountProblems(before, { ...good, "centry.project": 1 }, guid)[0], /centry\.project: 1 rows, were 2/);
  assert.match(rowCountProblems(before, { ...good, "elitea_runtime.security_signal_counters": 2 }, guid)[0], /start again/);
  assert.match(rowCountProblems(before, { ...good, "centry.audit_events": 10 }, guid)[0], /closing event/);
  const gone = { ...good };
  delete gone[key(1)];
  assert.match(rowCountProblems(before, gone, guid)[0], /table is gone/);
});

test("tenantTotal adds one table over the projects", () => {
  assert.equal(tenantTotal({ "p_1.chats": 2, "p_20.chats": 3, "p_20.chats_x": 9, "public.chats": 7 }, "chats"), 5);
});

test("the report names every step, the time and the failures", () => {
  const md = renderReport({
    size: { projects: 2 },
    rows: 10,
    steps: [{ name: "the switch", seconds: 125, ok: true }, { name: "restore", seconds: 1.234, ok: false, error: "boom" }],
    switchSteps: [{ name: "map", units: 3, seconds: 0.5 }],
    checks: [{ name: "a", ok: true }, { name: "b", ok: false, detail: "why" }],
    notes: ["a note"],
  });
  assert.match(md, /\| the switch \| 2 min 5 s \| ok \|/);
  assert.match(md, /\| restore \| 1\.2 s \| FAILED: boom \|/);
  assert.match(md, /\| map \| 3 \| 0\.5 s \|/);
  assert.match(md, /\| b \| FAILED: why \|/);
  assert.match(md, /- a note/);
  assert.equal(formatSeconds(59.94), "59.9 s");
});
