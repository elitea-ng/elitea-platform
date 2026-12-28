import assert from "node:assert/strict";
import { test } from "node:test";

import { DEFAULT_SIZE, agentStateSql, expectedCounts, normalize, projectsSql, seedSql } from "./guid-switch-seed.mjs";

test("the seed is the same every time", () => {
  assert.equal(seedSql({ projects: 3 }), seedSql({ projects: 3 }));
});

test("the seed fills the schema of every project and the shared tables, in one transaction", () => {
  const sql = seedSql({ projects: 4 });
  assert.ok(sql.startsWith("BEGIN;") && sql.trimEnd().endsWith("COMMIT;"));
  for (const n of [1, 2, 3, 4]) assert.ok(sql.includes(`INSERT INTO p_${n}.applications`), `project ${n}`);
  assert.ok(!sql.includes("p_5."));
  for (const table of [
    "elitea_marketplace.listings",
    "elitea_marketplace.installs",
    "public.webhooks",
    "elitea_runtime.legal_holds",
    "elitea_runtime.execution_jobs",
    "p_2.pipeline_triggers",
    "p_2.pipeline_schedules",
    "elitea_chat.agent_teams",
  ]) {
    assert.ok(sql.includes(`INSERT INTO ${table}`), table);
  }
});

test("runs are open, paused and ended", () => {
  const sql = seedSql({ projects: 2 });
  assert.match(sql, /\('open', 1\), \('paused', 2\), \('done', 3\)/);
  assert.match(sql, /'SUSPENDED'/);
  assert.match(sql, /SET state = 'SUCCEEDED'/);
});

test("the same object number appears in more than one project", () => {
  // Every project's agents are numbered from 1: the case that a switch must not mix up.
  const sql = seedSql({ projects: 3, agents: 2 });
  assert.equal(sql.match(/INSERT INTO p_\d+\.applications \(name, owner_id\) SELECT 'agent '/g).length, 3);
});

test("a size must be a whole number and there are at least two projects", () => {
  assert.throws(() => normalize({ projects: 1 }), /at least 2/);
  assert.throws(() => normalize({ chats: 0 }), /at least 1/);
  assert.throws(() => normalize({ agents: "x" }), /whole number/);
  assert.deepEqual(normalize({}), DEFAULT_SIZE);
});

test("the number of listings follows the agents of the other projects", () => {
  assert.equal(normalize({ projects: 2, agents: 3, listings: 10 }).listings, 3);
});

test("the expected counts follow the size", () => {
  const c = expectedCounts({ projects: 4, agents: 5, chats: 2, messages: 3, listings: 6 });
  assert.equal(c.projects, 4);
  assert.equal(c.applications, 4 * 5 + 6);
  assert.equal(c.messageGroups, 4 * 2 * 3);
  assert.equal(c.listings, 8);
});

test("projects are added from 2 on, with their tenant schemas", () => {
  const sql = projectsSql({ projects: 5 });
  assert.match(sql, /generate_series\(2, 5\)/);
  assert.match(sql, /create_tenant_schema\('p_' \|\| g\)/);
});

test("the agent worker's rows are numbers, one writer, one session and one sandbox receipt for every project", () => {
  const sql = agentStateSql({ projects: 3 });
  assert.match(sql, /agent_session_writers/);
  assert.match(sql, /INTO elitea_runtime\.agent_sessions/);
  assert.match(sql, /INTO elitea_runtime\.sandbox_jobs/);
  assert.equal(sql.match(/generate_series\(1, 3\)/g).length, 3);
});
