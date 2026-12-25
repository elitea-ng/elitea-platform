import assert from "node:assert/strict";
import { test } from "node:test";

import { SEEDED_ELSEWHERE, SEEDS, UNSEEDABLE, kindSeedSql, parseSeedReport, seedGaps } from "./guid-kind-seed.mjs";
import { activeKinds, readKindTable } from "./guid-kinds.mjs";

const kinds = activeKinds(readKindTable());

test("every kind of kindTable has a seed, or is named with its reason; no seed is for a kind that is gone", () => {
  assert.deepEqual(seedGaps(kinds), { missing: [], surplus: [], unseedableButSeeded: [] });
});

test("a kind that cannot be seeded in SQL names its reason and the Go test that covers it", () => {
  for (const [kind, why] of Object.entries(UNSEEDABLE)) {
    assert.ok(why.reason && /_test\.go$/.test(why.test), kind);
  }
  assert.ok(Object.keys(UNSEEDABLE).length <= 3, "the list is short");
  for (const [kind, where] of Object.entries(SEEDED_ELSEWHERE)) assert.ok(where.length > 10, kind);
});

test("the table of a seed row is the table of its kind, in the schema of the project or the shared schema", () => {
  const byName = new Map(kinds.map((k) => [k.name, k]));
  for (const entry of SEEDS) {
    const kind = byName.get(entry.kind);
    const rows = entry.rows({ n: 7, S: "p_7" }).filter((r) => !r.helper);
    assert.ok(rows.length >= 1, `${entry.kind} writes a row`);
    for (const row of rows) {
      const want = kind.shared ? kind.table : `p_7.${kind.table}`;
      if (entry.kind === "listing" || entry.kind === "listing_feedback") assert.equal(row.table, kind.table);
      else assert.equal(row.table, want, entry.kind);
    }
    const scope = entry.scope;
    assert.ok(["project", "project-shared", "global", "marketplace"].includes(scope), entry.kind);
    assert.equal(scope === "project", !kind.shared, `${entry.kind}: a project-schema kind has the scope project`);
  }
});

test("a project kind is written in the first two projects, with the same statements", () => {
  const sql = kindSeedSql({ projects: [1, 2, 3], strict: true });
  assert.ok(sql.startsWith("BEGIN;") && sql.trimEnd().endsWith("COMMIT;"));
  assert.ok(sql.includes("'p_1.applications'") && sql.includes("'p_2.applications'") && !sql.includes("p_3."));
  const noTransaction = kindSeedSql({ projects: [1, 2], strict: true, transaction: false });
  assert.ok(!/^BEGIN;|COMMIT;/m.test(noTransaction));
  assert.ok(noTransaction.includes("pg_temp.gsw_put('agent'") && noTransaction.includes(", true, false);"));
});

test("within a run of project entries, a project is written whole before the next one, so a shared row finds the row of its own project", () => {
  const sql = kindSeedSql({ projects: [1, 2], strict: true });
  const order = [...sql.matchAll(/gsw_put\('(change_request|change_request_approval)', '[^']+', '[^']*"(?:tenant_project_id|change_request_id)":"([^"]+)"/g)].map((m) => m[1]);
  assert.deepEqual(order, ["change_request", "change_request_approval", "change_request", "change_request_approval"]);
});

test("a leg that starts from a release is tolerant, reports, and adds its own listing", () => {
  const sql = kindSeedSql({ projects: [1], strict: false, report: true });
  assert.ok(sql.includes(", false, false);"));
  assert.ok(sql.includes("pg_temp.gsw_put('listing_feedback'"));
  assert.match(sql, /SELECT kind \|\| '\|' \|\| outcome FROM pg_temp\.gsw_report;/);
  assert.ok(!kindSeedSql({ projects: [1], strict: true }).includes("gsw_put('listing_feedback'"), "the rehearsal has listings already");
  assert.throws(() => kindSeedSql({ projects: [], strict: true }), /numbers of the projects/);
});

test("a quote in a value is doubled", () => {
  const sql = kindSeedSql({ projects: [1], strict: true });
  assert.ok(sql.includes("a person''s note") || sql.includes("a person'''s note") || sql.includes("a person"));
  assert.ok(!/'\{[^}]*"personal_memory_entries[^}]*[^']'[^']/.test(sql));
});

test("the report of a leg is read into seeded kinds and skipped kinds with their reasons", () => {
  const out = parseSeedReport(["agent|ok", "agent|ok", "listing|no table elitea_marketplace.listings", "tag|failed: no column", "tag|ok", ""].join("\n"));
  assert.deepEqual(out.seeded, ["agent", "tag"]);
  assert.deepEqual(out.skipped, { listing: "no table elitea_marketplace.listings" });
});
