// The pure parts of the leg that upgrades a platform which already has GUIDs
// (9.0.1) to the build of this tree (epic 4671, story: tests of the upgrade to
// 10.0.0). The leg is scripts/ci/upgrade-from-guid-kind.mjs; the tests are
// upgrade-from-guid-lib.test.mjs.
//
// Nothing here talks to a cluster. The script gives these functions what it read.

import { readdirSync } from "node:fs";

/** The releases that already hold GUIDs: the conversion has nothing to do, only the ordinary migrations run. */
export const GUID_RELEASES = Object.freeze({
  "9.0.1": { note: "the release before the console rename; ids are GUIDs, one id per object (contract 2.0)" },
});

export const isGuidRelease = (version) => Object.hasOwn(GUID_RELEASES, version);

/** The seeded credential of deploy/kind/seed.sql. A public fixture of a throw-away cluster, not a secret. */
export const PAT_UUID = "4b1d0000-0000-4000-8000-00000000d0c5";
export const PAT_SECRET = "kind-verify-fixture-secret-00001";

/** The bearer of the seeded token: `elitea_pat_<lookup_no>_<secret, base64url>` (issue 3523). */
export const patBearer = (lookupNo, secret = PAT_SECRET) => `elitea_pat_${lookupNo}_${Buffer.from(secret).toString("base64url")}`; // a string or the 32 bytes

/** The highest migration number among file names `0447_name.sql`. */
export function headOf(names) {
  let head = 0;
  for (const name of names) {
    const m = /^(\d+)_.*\.sql$/.exec(name);
    if (m) head = Math.max(head, Number(m[1]));
  }
  return head;
}

/** The heads of this tree: the shared and the tenant migrations. */
export function treeHeads(root) {
  const dir = (kind) => readdirSync(new URL(`services/elitea-main/migrations/${kind}/`, root)).filter((n) => n.endsWith(".sql"));
  return { shared: headOf(dir("shared")), tenant: headOf(dir("tenant")) };
}

/**
 * The ledger query: one line `target_kind|lowest head|targets` per kind. A tenant kind has one head for each project
 * schema, and every one of them must be at the tree's head, so the lowest is the one that counts.
 */
export const HEADS_SQL =
  "SELECT target_kind || '|' || min(head) || '|' || count(*) FROM (SELECT target_kind, target_id, max(version) AS head FROM elitea_runtime.schema_migrations GROUP BY 1, 2) h GROUP BY target_kind ORDER BY 1";

/** The lines of HEADS_SQL as {kind: {head, targets}}. */
export function parseHeads(text) {
  const out = {};
  for (const line of String(text).split("\n")) {
    const m = /^([a-z_]+)\|(\d+)\|(\d+)$/.exec(line.trim());
    if (m) out[m[1]] = { head: Number(m[2]), targets: Number(m[3]) };
  }
  return out;
}

/** What is wrong with the ledger compared with the tree's files. The shared head must be exactly the tree's. */
export function headProblems(ledger, tree) {
  const out = [];
  if (!ledger.shared) out.push("the ledger has no shared migrations");
  else if (ledger.shared.head !== tree.shared) out.push(`shared migrations are at ${ledger.shared.head}, the tree's head is ${tree.shared}`);
  if (ledger.tenant && ledger.tenant.head !== tree.tenant) out.push(`tenant migrations are at ${ledger.tenant.head}, the tree's head is ${tree.tenant}`);
  return out;
}

/** Tables whose rows an ordinary running platform removes or replaces by itself. Their ids are not a promise. */
export const VOLATILE_TABLES = /(session|lease|lock|heartbeat|nonce|attempt|pending|cache|queue|outbox|inbox|job|state|ledger|schema_migrations|elitea_upgrade|presence|rate|throttle|probe|registration|projection)/i;

/** The query that lists every table that has an `id` column of type uuid. */
export const ID_TABLES_SQL = `SELECT c.table_schema || '.' || c.table_name
FROM information_schema.columns c
JOIN information_schema.tables t USING (table_schema, table_name)
WHERE c.column_name = 'id' AND c.data_type = 'uuid' AND t.table_type = 'BASE TABLE'
  AND c.table_schema NOT IN ('pg_catalog', 'information_schema')
ORDER BY 1`;

/** One query that returns `schema.table|id,id,...` for each table (ids sorted). */
export function idsSql(tables) {
  const safe = tables.filter((t) => /^[a-z0-9_]+\.[a-z0-9_]+$/.test(t));
  return safe.map((t) => `SELECT '${t}' || '|' || coalesce(string_agg(id::text, ',' ORDER BY id), '') FROM ${t}`).join("\nUNION ALL\n");
}

/** The ids of every table as {table: Set}. */
export function parseIds(text) {
  const out = {};
  for (const line of String(text).split("\n")) {
    const at = line.indexOf("|");
    if (at < 0) continue;
    const table = line.slice(0, at).trim();
    if (!/^[a-z0-9_]+\.[a-z0-9_]+$/.test(table)) continue;
    const ids = line.slice(at + 1).trim();
    out[table] = new Set(ids ? ids.split(",") : []);
  }
  return out;
}

/**
 * The tables that lost an id, or are gone. A volatile table is compared by its existence only.
 * `compared` counts the tables and ids that were really compared, so that an empty comparison cannot read as a pass.
 */
export function idProblems(before, after) {
  const lost = [];
  let tables = 0;
  let ids = 0;
  for (const [table, set] of Object.entries(before)) {
    if (!(table in after)) {
      lost.push(`${table}: the table is gone`);
      continue;
    }
    if (VOLATILE_TABLES.test(table)) continue;
    tables += 1;
    ids += set.size;
    const missing = [...set].filter((id) => !after[table].has(id));
    if (missing.length) lost.push(`${table}: ${missing.length} of ${set.size} ids are gone (${missing.slice(0, 2).join(", ")})`);
  }
  return { lost, tables, ids };
}

/**
 * The outages in a series of samples {at (ms), ok}: the stretches of failed samples. The longest and the total, in ms.
 * A stretch counts from the last good sample to the next good one, so a failure between two samples is not missed.
 */
export function outages(samples) {
  const stretches = [];
  let lastGood = null;
  let open = null;
  for (const s of samples) {
    if (s.ok) {
      if (open !== null) {
        stretches.push(s.at - open);
        open = null;
      }
      lastGood = s.at;
    } else if (open === null) {
      open = lastGood ?? s.at;
    }
  }
  if (open !== null && samples.length) stretches.push(samples[samples.length - 1].at - open);
  return { count: stretches.length, longest: Math.max(0, ...stretches), total: stretches.reduce((a, b) => a + b, 0), stretches };
}

/** The restarts that happened since `base` ({pod/container: count}). A pod that is new has no base: any restart counts. */
export function restartsSince(pods, base = {}) {
  const out = [];
  for (const pod of pods) {
    const statuses = [...(pod.status?.containerStatuses ?? []), ...(pod.status?.initContainerStatuses ?? [])];
    for (const c of statuses) {
      const key = `${pod.metadata.name}/${c.name}`;
      const was = base[key] ?? 0;
      if ((c.restartCount ?? 0) > was) out.push({ key, restarts: (c.restartCount ?? 0) - was, reason: c.lastState?.terminated?.reason ?? "" });
    }
  }
  return out;
}

/** The restarts of the pods as {pod/container: count}, to compare with later. */
export function restartCounts(pods) {
  const out = {};
  for (const pod of pods) {
    for (const c of [...(pod.status?.containerStatuses ?? []), ...(pod.status?.initContainerStatuses ?? [])]) out[`${pod.metadata.name}/${c.name}`] = c.restartCount ?? 0;
  }
  return out;
}

/**
 * Whether the upgrade job's log says it found the database converted: the ordinary migrations ran and nothing was
 * stopped, fenced or copied. Returns the problems.
 */
export function convertedPathProblems(lines) {
  const out = [];
  if (!lines.some((l) => l.msg.startsWith("the database is converted already"))) out.push('the log does not say "the database is converted already"');
  const steps = lines.filter((l) => l.msg === "step starts").map((l) => l.step);
  if (steps.length) out.push(`a window step started on a converted database: ${steps.join(", ")}`);
  for (const bad of ["maintenance is on", "the copy is complete", "the platform is back in the old state"]) {
    if (lines.some((l) => l.msg.startsWith(bad))) out.push(`the log says "${bad}"`);
  }
  const errors = lines.filter((l) => l.level === "ERROR");
  if (errors.length) out.push(`${errors.length} error line(s): ${errors.slice(0, 2).map((l) => l.msg).join("; ")}`);
  return out;
}

/** Databases that a conversion leaves behind. A converted database must have none of them. */
export const CONVERSION_DATABASES = /^(elitea_pre_guid|elitea_guid_new)/;

/** In a prep row: the account of the seeded token, written in the type of the column it goes into. */
export const USER = Symbol("the account of the seeded token");

/**
 * The data that the rename's own checks (T1 to T8 of docs/console-rename-inventory.md) need in the
 * start state. The leg writes each row into the 9.0.1 database, and `marker` finds it again: the leg checks that the
 * row is still there after the upgrade, and the rename PR adds the check of what the rename does to it.
 * `set` holds SQL expressions; every other NOT NULL column without a default gets a value of its type.
 */
export const RENAME_PREP = Object.freeze([
  {
    test: "T3",
    name: "a device session and an authorization request for the old MCP audience",
    rows: [
      {
        table: "elitea_auth.native_sessions",
        set: { user_id: USER, client_id: "'rename-prep'", device_name: "'rename-prep'", platform: "'other'", idle_timeout_seconds: "3600", resource: "'{ORIGIN}/mcp/admin'" },
        marker: "client_id = 'rename-prep'",
      },
      {
        table: "elitea_auth.native_authorizations",
        set: {
          handle_hash: "md5('prep-handle') || md5('prep-handle-2')",
          binder_hash: "md5('prep-binder') || md5('prep-binder-2')",
          client_id: "'rename-prep'",
          redirect_uri: "'https://rename-prep.invalid/callback'",
          code_challenge: "repeat('A', 43)",
          state: "'rename-prep'",
          device_name: "'rename-prep'",
          platform: "'other'",
          expires_at: "now() + interval '1 hour'",
          resource: "'{ORIGIN}/mcp/admin'",
        },
        marker: "client_id = 'rename-prep'",
      },
    ],
    why: "the rename ends the audience /mcp/admin: a session and a request of the old audience must exist to be refused after it",
  },
  {
    test: "T4",
    name: "a break-glass access notice that is not sent yet",
    rows: [
      {
        table: "elitea_auth.admin_access_notices",
        set: {
          kind: "'inherit_token'",
          recipient_user_id: USER,
          recipient_email: "'rename-prep@example.invalid'",
          created_at: "now()",
          next_attempt_at: "now() + interval '10 years'",
        },
        marker: "recipient_email = 'rename-prep@example.invalid'",
      },
    ],
    why: "an unsent notice builds its address when the mail goes out, so it must carry the new address; the due date is far away so that the leg itself sends nothing",
  },
  {
    test: "T1",
    name: "a bell notification that holds a relative console link",
    rows: [
      {
        table: "centry.notifications",
        set: {
          project_id: "{PROJECT}",
          user_id: USER,
          event_type: "'security_signal'",
          meta: `'{"kind":"signal","signal_id":"00000000-0000-4000-8000-0000000000aa","scope":"central","link":"/security/signals/00000000-0000-4000-8000-0000000000aa?scope=central","message":"rename-prep"}'::jsonb`,
          created_at: "now()",
          updated_at: "now()",
        },
        marker: "meta->>'message' = 'rename-prep'",
      },
    ],
    why: "the web adds the console base when the row is shown: an old row must open under the new base",
  },
]);

/** Not made in this leg, with the reason. */
export const NOT_PREPARED = Object.freeze([
  { test: "T1", what: "a bookmark or a saved link of the old console address", why: "held by people, stored nowhere" },
  { test: "T1", what: "a saved browser session of an administrator", why: "the form sign-in of the kind stack is a browser flow with a signed attempt cookie; the rename PR adds it together with the check of T1" },
  { test: "T5", what: "audit rows with a console route, made by a real request", why: "made by the leg when a request of the seeded token is audited (counted in the report); an audit row is chained and cannot be inserted by hand" },
]);

/**
 * The INSERT of one prep row, built from the columns the release holds. `set` is SQL; the markers {ORIGIN} and
 * {PROJECT} are replaced by what the leg knows. A NOT NULL column without a default that `set` does not name gets a
 * value of its type. Returns {sql} or {error} when a column has a type this builder does not know.
 * columns = [{name, type, nullable, hasDefault}].
 */
export function prepRowSql(row, columns, { origin, project, userExpr }) {
  if (!/^[a-z0-9_]+\.[a-z0-9_]+$/.test(row.table)) return { error: `${row.table} is not a plain table name` };
  if (columns.length === 0) return { error: `${row.table} has no columns in this release` };
  const unknown = Object.keys(row.set).filter((k) => !columns.some((c) => c.name === k));
  if (unknown.length) return { error: `${row.table} has no column ${unknown.join(", ")}` };
  const dummy = (type) => {
    if (/^(character varying|text|character)$/.test(type)) return "'rename-prep'";
    if (/^(integer|bigint|smallint|numeric|double precision|real)$/.test(type)) return "0";
    if (type === "uuid") return "gen_random_uuid()";
    if (/^timestamp/.test(type)) return "now()";
    if (type === "boolean") return "false";
    if (type === "jsonb" || type === "json") return "'{}'::jsonb";
    if (type === "ARRAY") return "'{}'";
    return null;
  };
  const names = [];
  const values = [];
  for (const c of columns) {
    if (Object.hasOwn(row.set, c.name)) {
      let v = row.set[c.name];
      if (v === USER) v = c.type === "uuid" ? userExpr : "1";
      names.push(c.name);
      values.push(String(v).replaceAll("{ORIGIN}", origin).replaceAll("{PROJECT}", project));
    } else if (!c.nullable && !c.hasDefault) {
      const v = dummy(c.type);
      if (v === null) return { error: `${row.table}.${c.name} is of type ${c.type}, which the prep builder does not know` };
      names.push(c.name);
      values.push(v);
    }
  }
  return { sql: `INSERT INTO ${row.table} (${names.join(", ")}) VALUES (${values.join(", ")})` };
}

/** The query for the columns of a table, one `name|type|nullable|hasDefault` per line. */
export const columnsSql = (table) => {
  const [schema, name] = table.split(".");
  return `SELECT column_name || '|' || data_type || '|' || (is_nullable = 'YES') || '|' || (column_default IS NOT NULL OR is_generated = 'ALWAYS' OR is_identity = 'YES') FROM information_schema.columns WHERE table_schema = '${schema}' AND table_name = '${name}' ORDER BY ordinal_position`;
};

export function parseColumns(text) {
  return String(text)
    .split("\n")
    .map((l) => l.trim().split("|"))
    .filter((p) => p.length === 4)
    .map(([name, type, nullable, hasDefault]) => ({ name, type, nullable: nullable === "true", hasDefault: hasDefault === "true" }));
}
