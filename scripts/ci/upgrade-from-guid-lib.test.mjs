// Scenarios for upgrade-from-guid-lib.mjs: the pure parts of the leg that upgrades a
// platform with GUIDs (9.0.1) to this tree's build.

import assert from "node:assert/strict";
import { test } from "node:test";

import {
  CONVERSION_DATABASES,
  GUID_RELEASES,
  HEADS_SQL,
  NOT_PREPARED,
  PAT_SECRET,
  RENAME_PREP,
  USER,
  columnsSql,
  convertedPathProblems,
  headOf,
  headProblems,
  idProblems,
  idsSql,
  isGuidRelease,
  outages,
  parseColumns,
  parseHeads,
  parseIds,
  patBearer,
  prepRowSql,
  restartCounts,
  restartsSince,
  treeHeads,
} from "./upgrade-from-guid-lib.mjs";

test("9.0.1 is the GUID release and 8.1.0 is not", () => {
  assert.ok(isGuidRelease("9.0.1"));
  assert.ok(!isGuidRelease("8.1.0"));
  assert.deepEqual(Object.keys(GUID_RELEASES), ["9.0.1"]);
});

test("the bearer of the seeded token is the v2 form with the secret as base64url", () => {
  const bearer = patBearer("42");
  assert.match(bearer, /^elitea_pat_42_[A-Za-z0-9_-]+$/);
  assert.equal(Buffer.from(bearer.split("_").pop(), "base64url").toString(), PAT_SECRET);
});

test("the head is the highest number, and files that are no migration are ignored", () => {
  assert.equal(headOf(["0001_a.sql", "0447_widen.sql", "0099_x.sql", "README.md", "embed.go"]), 447);
  assert.equal(headOf([]), 0);
});

test("the heads of this tree are read from its migration folders", () => {
  const heads = treeHeads(new URL("../../", import.meta.url));
  assert.ok(heads.shared >= 447, `shared head ${heads.shared}`);
  assert.ok(heads.tenant > 0, `tenant head ${heads.tenant}`);
});

test("the ledger is read and compared with the tree", () => {
  const ledger = parseHeads("shared|447|1\ntenant|300|3\nnoise\n");
  assert.deepEqual(ledger, { shared: { head: 447, targets: 1 }, tenant: { head: 300, targets: 3 } });
  assert.match(HEADS_SQL, /min\(head\)/);
  assert.deepEqual(headProblems(ledger, { shared: 447, tenant: 300 }), []);
  assert.equal(headProblems(ledger, { shared: 448, tenant: 300 }).length, 1);
  assert.equal(headProblems(ledger, { shared: 447, tenant: 301 }).length, 1);
  assert.equal(headProblems({}, { shared: 447, tenant: 1 }).length, 1);
  assert.match(HEADS_SQL, /elitea_runtime\.schema_migrations/);
});

test("ids are read per table, and an id that is gone is reported", () => {
  const before = parseIds("p.t|a,b,c\np.empty|\nbad line\nq.s|x\n");
  assert.deepEqual([...before["p.t"]], ["a", "b", "c"]);
  assert.equal(before["p.empty"].size, 0);
  const after = parseIds("p.t|a,b,c,d\np.empty|\nq.s|x\n");
  const ok = idProblems(before, after);
  assert.deepEqual(ok.lost, []);
  assert.equal(ok.tables, 3);
  assert.equal(ok.ids, 4);
  const lost = idProblems(before, parseIds("p.t|a,c\np.empty|\n"));
  assert.equal(lost.lost.length, 2);
  assert.match(lost.lost[0], /p\.t: 1 of 3 ids are gone \(b\)/);
  assert.match(lost.lost[1], /q\.s: the table is gone/);
});

test("a volatile table is not held to its ids, but it must exist", () => {
  const before = parseIds("elitea_runtime.browser_sessions|a,b\nelitea_runtime.schema_migrations|1\n");
  const result = idProblems(before, parseIds("elitea_runtime.browser_sessions|\nelitea_runtime.schema_migrations|1,2\n"));
  assert.deepEqual(result.lost, []);
  assert.equal(result.tables, 0, "nothing was compared, and the result says so");
  assert.equal(idProblems(before, {}).lost.length, 2);
});

test("the ids query joins the tables with UNION ALL and refuses a name that is not a plain identifier", () => {
  const sql = idsSql(["a.b", "c.d", "x; DROP TABLE y.z"]);
  assert.equal(sql.split("UNION ALL").length, 2);
  assert.ok(!sql.includes("DROP"));
});

test("an outage is a stretch of failed samples, from the last good one to the next good one", () => {
  const sample = (at, ok) => ({ at, ok });
  assert.deepEqual(outages([sample(0, true), sample(1000, true)]), { count: 0, longest: 0, total: 0, stretches: [] });
  const result = outages([sample(0, true), sample(1000, false), sample(2000, false), sample(3000, true), sample(4000, true), sample(5000, false), sample(6000, true)]);
  assert.equal(result.count, 2);
  assert.equal(result.longest, 3000);
  assert.equal(result.total, 5000);
  // a stretch that is still open at the end counts
  assert.equal(outages([sample(0, true), sample(1000, false), sample(4000, false)]).longest, 4000);
});

const pod = (name, containers) => ({ metadata: { name }, status: { containerStatuses: containers } });

test("a restart since the base is reported, and a new pod that restarted is too", () => {
  const before = [pod("main-1", [{ name: "main", restartCount: 0 }])];
  const base = restartCounts(before);
  assert.deepEqual(base, { "main-1/main": 0 });
  const after = [pod("main-1", [{ name: "main", restartCount: 2, lastState: { terminated: { reason: "OOMKilled" } } }]), pod("main-2", [{ name: "main", restartCount: 1 }])];
  const found = restartsSince(after, base);
  assert.deepEqual(found.map((f) => [f.key, f.restarts, f.reason]), [["main-1/main", 2, "OOMKilled"], ["main-2/main", 1, ""]]);
  assert.deepEqual(restartsSince(before, base), []);
});

const line = (msg, extra = {}) => ({ msg, ...extra });

test("the converted path: only the ordinary migrations, no window, no error", () => {
  assert.deepEqual(convertedPathProblems([line("the database is converted already: the ordinary migrations ran")]), []);
  const bad = convertedPathProblems([line("step starts", { step: "maintenance" }), line("maintenance is on"), line("boom", { level: "ERROR" })]);
  assert.equal(bad.length, 4);
  assert.ok(bad[0].includes("converted already"));
});

test("the databases of a conversion are named", () => {
  assert.ok(CONVERSION_DATABASES.test("elitea_pre_guid"));
  assert.ok(CONVERSION_DATABASES.test("elitea_guid_new_x"));
  assert.ok(!CONVERSION_DATABASES.test("elitea_upgrade_elitea"));
  assert.ok(!CONVERSION_DATABASES.test("elitea"));
});

const ctx = { origin: "https://x.invalid", project: "'p'", userExpr: "(SELECT 1)" };

test("a prep row is made from the NOT NULL columns without a default, with the overrides", () => {
  const columns = parseColumns(
    ["id|uuid|false|true", "resource|text|false|false", "note|text|true|false", "created_at|timestamp with time zone|false|true", "n|integer|false|false", "user_id|uuid|false|false"].join("\n"),
  );
  const row = { table: "elitea_auth.t", set: { resource: "'{ORIGIN}/mcp/admin'", user_id: USER } };
  const made = prepRowSql(row, columns, ctx);
  assert.equal(made.sql, "INSERT INTO elitea_auth.t (resource, n, user_id) VALUES ('https://x.invalid/mcp/admin', 0, (SELECT 1))");
  const numeric = prepRowSql({ table: "a.b", set: { u: USER } }, parseColumns("u|bigint|false|false"), ctx);
  assert.match(numeric.sql, /VALUES \(1\)/, "a number column gets the number of the first account");
});

test("a prep row that cannot be built says why, and does not guess", () => {
  assert.match(prepRowSql({ table: "a.b", set: {} }, parseColumns("x|point|false|false"), ctx).error, /type point/);
  assert.match(prepRowSql({ table: "a b", set: {} }, [], ctx).error, /plain table name/);
  assert.match(prepRowSql({ table: "a.b", set: {} }, [], ctx).error, /no columns/);
  assert.match(prepRowSql({ table: "a.b", set: { gone: "1" } }, parseColumns("x|text|true|false"), ctx).error, /no column gone/);
  assert.match(columnsSql("elitea_auth.native_sessions"), /table_name = 'native_sessions'/);
});

test("every prep row names its test, a table, a marker and a reason; what is not prepared is named too", () => {
  for (const group of RENAME_PREP) {
    assert.match(group.test, /^T[1-8]$/);
    assert.ok(group.why.length > 20, group.name);
    for (const row of group.rows) {
      assert.match(row.table, /^[a-z0-9_]+\.[a-z0-9_]+$/);
      assert.ok(row.marker.length > 5, row.table);
    }
  }
  assert.deepEqual([...new Set(RENAME_PREP.map((g) => g.test))].sort(), ["T1", "T3", "T4"]);
  for (const row of NOT_PREPARED) assert.ok(row.why.length > 20, row.what);
});

test("a bearer made from 32 bytes has the secret length that the server parses (43 characters), and a longer secret does not", () => {
  const secret = (b) => b.split("_").pop();
  assert.equal(secret(patBearer("7", Buffer.alloc(32, 1))).length, 43);
  assert.notEqual(secret(patBearer("7", "upgrade-probe-secret-00000000-0000-4000-8000-000000000000")).length, 43, "the first try with this secret read 401");
  assert.equal(secret(patBearer("7")).length, 43, "the seeded fixture secret is 32 bytes");
});

test("a webhook answer: 202 and 204 ran, 503 'could not be started' is accepted but ran nothing, 401 is a refusal", async () => {
  const { accepted, ran } = await import("./upgrade-from-guid-seed.mjs");
  assert.ok(accepted({ status: 202, body: "" }) && ran({ status: 202, body: "" }));
  const stopped = { status: 503, body: '{"error":"the run could not be started"}' };
  assert.ok(accepted(stopped) && !ran(stopped));
  assert.ok(!accepted({ status: 401, body: '{"error":"this webhook cannot be used"}' }));
  assert.ok(!accepted({ status: 503, body: "something else broke" }));
});
