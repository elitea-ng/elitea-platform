#!/usr/bin/env node
// The upgrade rehearsal of the GUID switch (ADR-0068, story 27).
//
// It makes a database with the schema of the preparation release (the history
// of this tree, where every id is still a number), fills it with test data
// (guid-switch-seed.mjs), takes a snapshot, runs "elitea-migrate switch" the way
// the runbook does, checks the result, compares it with a freshly installed
// database, and then restores the snapshot and checks that the old state is back.
// Every step is timed; the report is printed, written as JSON and added to the
// job summary. The window is announced only after a report of a rehearsal on a
// copy of the largest deployment.
//
// Needs: psql (any version that reads PostgreSQL 18), a PostgreSQL 18 server with
// a superuser, and the built binary of elitea-migrate (ELITEA_MIGRATE).
//
//   GUID_SWITCH_ADMIN_URL   postgres://user:pw@host:port/postgres (default: the CI service)
//   ELITEA_MIGRATE          path of the binary (default: elitea-migrate on PATH)
//   GUID_SWITCH_OUT         folder for the report and the mapping file (default: ./guid-switch-rehearsal)
//   GUID_SWITCH_SIZE        JSON, for example {"projects":200,"chats":50}; the defaults are in guid-switch-seed.mjs
//   GUID_SWITCH_PARALLEL    value of -parallel (default 8)

import { spawnSync } from "node:child_process";
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { EXTRA_MAP_KINDS, afterSql, beforeSql, kindProblems, kindSummary, mappingFromRows, parseAfter, parseBefore } from "./guid-kind-check.mjs";
import { activeKinds, readKindTable } from "./guid-kinds.mjs";
import { agentStateSql, expectedCounts, normalize, projectsSql, seedSql } from "./guid-switch-seed.mjs";

/**
 * Differences between the converted database and a fresh install that are known
 * and tracked, each with the reason. None is left: any difference fails the job.
 */
export const KNOWN_DIFFERENCES = Object.freeze([]);

/**
 * What `elitea-migrate -all-tenants` (the chart's migrate hook and the compose
 * migrate service) does on a converted database. It reads the project ids as
 * text and builds the schema name of a number or of a GUID, so it passes. The
 * runbook lets the hook run at the first start; if this value changes, read the
 * runbook again.
 */
export const MIGRATE_ON_CONVERTED = "passes";

/** Keys of the `-check` JSON that this job knows. Any other key with a value fails the job. */
export const KNOWN_CHECK_KEYS = Object.freeze(["ready", "started", "check", "guids", "sealing", "counters", "streams", "left", "public_project", "notes", "blocking"]);

/** Tables whose row count changes in a correct switch, and by how much. */
export const EXPECTED_ROW_CHANGES = Object.freeze({
  // The counters of the security rules start again (their key is a digest of numbers).
  "elitea_runtime.security_signal_counters": { after: 0, why: "the counters of the security rules start again" },
  // The index names bundles by an object key that holds the old project number; a worker prepares again.
  "elitea_runtime.sandbox_dependency_cache": { after: 0, why: "the index of the sandbox dependency cache starts again (its object keys held the old project numbers)" },
  // The old admin chain is closed and the new one is opened (decision 10).
  "centry.audit_events": { delta: 2, why: "the closing event of the old admin chain and the opening event of the new one" },
  "elitea_runtime.audit_events_chain": { delta: 2, why: "the chain rows of those two events" },
  "elitea_runtime.audit_events_chain_heads": { delta: 1, why: "the head of the new admin chain" },
});

/** Kinds whose rows the switch changes in number (none: a kind keeps every row; the mapping holds each of them). */
export const KIND_ROW_CHANGES = Object.freeze({});

/** Tables whose row count may change by a number that depends on the data, and why. */
export const OPEN_ROW_CHANGES = Object.freeze({
  "elitea_identity.security_audit_events": "one closing event for each old partition of the security audit and one opening event for each new one",
});

// ---------------------------------------------------------------------------
// Pure helpers (tested in guid-switch-rehearsal.test.mjs)

export function withDatabase(url, name) {
  const u = new URL(url);
  u.pathname = `/${name}`;
  return u.toString();
}

/** The "step finished" lines of the switch command's log, with the time since the previous one. */
export function parseStepLog(stderr, startMs) {
  const steps = [];
  let previous = startMs;
  for (const line of stderr.split("\n")) {
    if (!line.startsWith("{")) continue;
    let entry;
    try {
      entry = JSON.parse(line);
    } catch {
      continue;
    }
    if (entry.msg !== "guidswitch: step finished") continue;
    const at = Date.parse(entry.time);
    if (Number.isNaN(at)) continue;
    steps.push({ name: entry.step, units: entry.units, seconds: Math.max(0, (at - previous) / 1000) });
    previous = at;
  }
  return steps;
}

/** The mapping file: kind, project number, old number, GUID, and the old and new digest (hexadecimal, empty for most rows). */
export function parseMapping(csv) {
  const lines = csv.trimEnd().split("\n");
  if (lines[0] !== "kind,project_number,old_number,guid,old_digest,new_digest") throw new Error(`the mapping file has an unexpected header: ${lines[0]}`);
  return lines.slice(1).map((line) => {
    const [kind, project, old, guid, oldDigest, newDigest] = line.split(",");
    return { kind, project: Number(project), old: Number(old), guid, oldDigest, newDigest };
  });
}

const UUID_V4 = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

/** What is wrong with a mapping file, as a list of sentences. Empty when it is sound. */
export function mappingProblems(rows, sha256File, fileBytes, counts, knownKinds = null) {
  const problems = [];
  const sum = crypto.createHash("sha256").update(fileBytes).digest("hex");
  const [recorded] = sha256File.trim().split(/\s+/);
  if (recorded !== sum) problems.push(`the SHA-256 file says ${recorded}, the file has ${sum}`);
  const seen = new Set();
  for (const row of rows) {
    const hex64 = /^[0-9a-f]{64}$/;
    if ((row.oldDigest || row.newDigest) && !(hex64.test(row.oldDigest) && hex64.test(row.newDigest) && row.oldDigest !== row.newDigest)) problems.push(`${row.kind} ${row.project}/${row.old}: the old and the new digest must both be 64 hexadecimal digits and differ`);
    if (!UUID_V4.test(row.guid)) problems.push(`${row.kind} ${row.project}/${row.old}: ${row.guid} is not a version 4 GUID`);
    if (row.kind !== "listing_version") {
      if (seen.has(row.guid)) problems.push(`the GUID ${row.guid} is in the file twice`);
      seen.add(row.guid);
    }
  }
  const byKind = new Map();
  for (const row of rows) byKind.set(row.kind, (byKind.get(row.kind) ?? 0) + 1);
  if (knownKinds) {
    for (const kind of byKind.keys()) if (!knownKinds.includes(kind)) problems.push(`the file has rows of the kind ${kind}, which kindTable does not know`);
  }
  for (const [kind, want] of Object.entries(counts)) {
    const have = byKind.get(kind) ?? 0;
    if (have !== want) problems.push(`the file has ${have} ${kind} rows, the database had ${want}`);
  }
  return problems;
}

/** The comparison lines of "switch -compare-url" that are not known. */
export function unknownDifferences(lines, known = KNOWN_DIFFERENCES) {
  return lines.filter((line) => line.trim() !== "" && !known.some((k) => k.pattern.test(line)));
}

/** Row counts before and after: the tables that changed and should not have, and the ones that should have and did not. */
export function rowCountProblems(before, after, projectGuid, changes = EXPECTED_ROW_CHANGES, open = OPEN_ROW_CHANGES) {
  const problems = [];
  const renamed = {};
  for (const [key, count] of Object.entries(after)) renamed[key] = count;
  const seen = new Set();
  for (const [key, was] of Object.entries(before)) {
    const m = /^p_(\d+)\.(.+)$/.exec(key);
    const afterKey = m ? `p_${(projectGuid[m[1]] ?? "missing").replaceAll("-", "")}.${m[2]}` : key;
    seen.add(afterKey);
    const now = renamed[afterKey];
    if (now === undefined) {
      problems.push(`${key}: the table is gone (${afterKey})`);
      continue;
    }
    const rule = changes[key];
    if (rule) {
      if (rule.after !== undefined && now !== rule.after) problems.push(`${key}: ${now} rows, expected ${rule.after} (${rule.why})`);
      if (rule.delta !== undefined && now !== was + rule.delta) problems.push(`${key}: ${now} rows, expected ${was + rule.delta} (${rule.why})`);
    } else if (open[key]) {
      if (now < was) problems.push(`${key}: ${now} rows, were ${was}; rows may be added (${open[key]}), never lost`);
    } else if (now !== was) {
      problems.push(`${key}: ${now} rows, were ${was}`);
    }
  }
  return problems;
}

export function formatSeconds(seconds) {
  if (seconds < 90) return `${seconds.toFixed(1)} s`;
  return `${Math.floor(seconds / 60)} min ${Math.round(seconds % 60)} s`;
}

/** The report as Markdown, for the job summary. */
export function renderReport(report) {
  const lines = [];
  lines.push("### GUID switch rehearsal");
  lines.push("");
  lines.push(`Size: ${JSON.stringify(report.size)}. Rows in the database before the switch: ${report.rows ?? "n/a"}.`);
  lines.push("");
  lines.push("| Step | Time | Result |");
  lines.push("| --- | ---: | --- |");
  for (const s of report.steps) lines.push(`| ${s.name} | ${formatSeconds(s.seconds)} | ${s.ok ? "ok" : `FAILED: ${s.error}`} |`);
  if (report.switchSteps?.length) {
    lines.push("");
    lines.push("The switch command, step by step (time since the step before):");
    lines.push("");
    lines.push("| Switch step | Units | Time |");
    lines.push("| --- | ---: | ---: |");
    for (const s of report.switchSteps) lines.push(`| ${s.name} | ${s.units} | ${formatSeconds(s.seconds)} |`);
    const total = report.switchSteps.reduce((sum, s) => sum + s.seconds, 0);
    lines.push(`| total | | ${formatSeconds(total)} |`);
  }
  lines.push("");
  lines.push("| Check | Result |");
  lines.push("| --- | --- |");
  for (const c of report.checks) lines.push(`| ${c.name} | ${c.ok ? "ok" : `FAILED: ${c.detail}`} |`);
  if (report.notes?.length) {
    lines.push("");
    for (const n of report.notes) lines.push(`- ${n}`);
  }
  lines.push("");
  return lines.join("\n");
}

/** The first agent-state migration of the GUID release: it gives empty project columns the type uuid. */
export const AGENT_GUID_MIGRATION = 20;

const AGENT_MIGRATIONS = fileURLToPath(new URL("../../services/elitea-main/migrations/agentstate/", import.meta.url));

/** The agent-state files of the release before the GUIDs, in their order. */
export function oldAgentStateFiles(names) {
  return names.filter((name) => /^\d{4}_.+\.sql$/.test(name) && Number(name.slice(0, 4)) < AGENT_GUID_MIGRATION).sort();
}

// ---------------------------------------------------------------------------
// The run

function run(command, args, options = {}) {
  const started = Date.now();
  const result = spawnSync(command, args, { encoding: "utf8", maxBuffer: 1 << 30, ...options });
  return { status: result.status, stdout: result.stdout ?? "", stderr: result.stderr ?? "", started, error: result.error };
}

/** `single` runs a file as one transaction, as the migrate command does (some files lock a table). */
function psql(url, { sql, file, single }) {
  const args = ["-X", "-q", "-At", "-v", "ON_ERROR_STOP=1", ...(single ? ["--single-transaction"] : []), url];
  if (file) args.push("-f", file);
  else args.push("-c", sql);
  const r = run("psql", args);
  if (r.status !== 0) throw new Error(`psql failed: ${(r.stderr || String(r.error)).trim().split("\n").slice(0, 4).join(" | ")}`);
  return r.stdout.trim();
}

const COUNTS_SQL = `
SELECT coalesce(json_object_agg(n.nspname || '.' || c.relname,
       (xpath('/row/c/text()', query_to_xml(format('select count(*) as c from %I.%I', n.nspname, c.relname), false, true, '')))[1]::text::bigint), '{}'::json)
  FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE c.relkind IN ('r', 'p') AND NOT c.relispartition
   AND n.nspname !~ '^(pg_|information_schema$|elitea_switch$)'`;

const COLUMNS_SQL = `
SELECT md5(string_agg(table_schema || '.' || table_name || '.' || column_name || ':' || data_type || ':' || is_nullable, ',' ORDER BY table_schema, table_name, ordinal_position))
  FROM information_schema.columns WHERE table_schema !~ '^(pg_|information_schema$|elitea_switch$)'`;

function fingerprint(url) {
  const counts = JSON.parse(psql(url, { sql: COUNTS_SQL }));
  const columns = psql(url, { sql: COLUMNS_SQL });
  return { counts, columns, rows: Object.values(counts).reduce((a, b) => a + Number(b), 0) };
}

/** The rows of one table kind over every project schema p_<number>. */
export function tenantTotal(counts, table) {
  return Object.entries(counts)
    .filter(([key]) => new RegExp(`^p_\\d+\\.${table}$`).test(key))
    .reduce((sum, [, n]) => sum + Number(n), 0);
}

export async function main(env = process.env) {
  const admin = env.GUID_SWITCH_ADMIN_URL || "postgres://postgres:postgres@localhost:5432/postgres";
  const migrate = env.ELITEA_MIGRATE || "elitea-migrate";
  const out = path.resolve(env.GUID_SWITCH_OUT || "guid-switch-rehearsal");
  const size = normalize(env.GUID_SWITCH_SIZE ? JSON.parse(env.GUID_SWITCH_SIZE) : {});
  const parallel = env.GUID_SWITCH_PARALLEL || "8";
  fs.rmSync(out, { recursive: true, force: true });
  fs.mkdirSync(out, { recursive: true });

  const names = { prep: "gsw_prep", snap: "gsw_snap", agent: "gsw_agent", agentSnap: "gsw_agent_snap", fresh: "gsw_fresh" };
  const url = (key) => withDatabase(admin, names[key]);
  const report = { size, steps: [], checks: [], switchSteps: [], notes: [] };
  const check = (name, ok, detail = "") => report.checks.push({ name, ok: Boolean(ok), detail });
  let failed = false;
  const step = (name, fn) => {
    if (failed) return;
    const started = Date.now();
    try {
      fn();
      report.steps.push({ name, seconds: (Date.now() - started) / 1000, ok: true });
    } catch (error) {
      failed = true;
      report.steps.push({ name, seconds: (Date.now() - started) / 1000, ok: false, error: error.message });
    }
  };
  const migrateEnv = (extra = {}) => ({ ...env, DATABASE_URL: url("prep"), AGENTSTATE_DATABASE_URL: url("agent"), ...extra });
  const mustRun = (args, options = {}, ok = [0]) => {
    const { env: extra, ...rest } = options;
    const r = run(migrate, args, { env: migrateEnv(extra), ...rest });
    if (!ok.includes(r.status)) {
      throw new Error(`elitea-migrate ${args.join(" ")} ended with ${r.status}: ${(r.stderr || r.stdout).trim().split("\n").slice(-4).join(" | ").slice(0, 600)}`);
    }
    return r;
  };

  let before;
  let kinds;
  let kindsBefore;
  let mapping;
  let projectGuid;

  step("create databases", () => {
    for (const key of Object.keys(names)) psql(admin, { sql: `DROP DATABASE IF EXISTS ${names[key]} WITH (FORCE)` });
    for (const key of ["prep", "agent", "fresh"]) psql(admin, { sql: `CREATE DATABASE ${names[key]}` });
  });

  step("preparation schema (shared history, projects, tenant history)", () => {
    mustRun([]);
    psql(url("prep"), { sql: projectsSql(size) });
    mustRun(["-all-tenants"]);
  });

  // The agent-state history of this tree makes GUID columns on an empty database.
  // An older release has numbers there and rows in them, so the tables are made
  // again from the files before that migration, and the record says the same.
  step("agent-state schema of the older release", () => {
    mustRun(["-agentstate"]);
    psql(url("agent"), {
      sql: `ALTER TABLE elitea_runtime.schema_migrations SET SCHEMA public; DROP SCHEMA elitea_runtime CASCADE; DELETE FROM public.schema_migrations WHERE version >= ${AGENT_GUID_MIGRATION}`,
    });
    for (const name of oldAgentStateFiles(fs.readdirSync(AGENT_MIGRATIONS))) psql(url("agent"), { file: path.join(AGENT_MIGRATIONS, name), single: true });
    psql(url("agent"), { sql: "ALTER TABLE public.schema_migrations SET SCHEMA elitea_runtime" });
  });

  step("test data", () => {
    const seed = path.join(out, "seed.sql");
    fs.writeFileSync(seed, seedSql(size));
    psql(url("prep"), { file: seed });
    psql(url("agent"), { sql: agentStateSql(size) });
    fs.rmSync(seed);
  });

  step("GUIDs of the objects are complete (preparation release)", () => {
    mustRun(["-guid-status"]);
    before = fingerprint(url("prep"));
    report.rows = before.rows;
    kinds = readKindTable();
    kindsBefore = parseBefore(psql(url("prep"), { sql: beforeSql(kinds) }));
    const want = expectedCounts(size);
    check("the seed wrote the rows it should", before.counts["centry.project"] === want.projects && before.counts["elitea_marketplace.listings"] === want.listings, `projects ${before.counts["centry.project"]}, listings ${before.counts["elitea_marketplace.listings"]}`);
  });

  step("snapshot (copy of the database)", () => {
    psql(admin, { sql: `CREATE DATABASE ${names.snap} TEMPLATE ${names.prep}` });
    psql(admin, { sql: `CREATE DATABASE ${names.agentSnap} TEMPLATE ${names.agent}` });
  });

  // As in the upgrade: the history of this release first, then the switch.
  step("agent-state history of this release", () => {
    mustRun(["-agentstate"]);
    const kept = psql(url("agent"), { sql: "SELECT count(*) || ' ' || min(pg_typeof(project_id)::text) FROM elitea_runtime.sandbox_jobs" });
    check("the history keeps the sandbox receipts, with their numbers", kept === `${size.projects} integer`, kept);
  });

  const switchFlags = ["-no-budget-counters", "-public-project", "1"];

  step("check before the switch", () => {
    // The check ends 0 when only the work of the confirmed run is left, and 3 with
    // the list "blocking" when an operator must act first. -streams-empty because
    // the rehearsal has no command stream.
    const r = mustRun(["switch", "-check", "-streams-empty", ...switchFlags], {}, [0]);
    const result = JSON.parse(r.stdout);
    const unknownKeys = Object.keys(result).filter((k) => !KNOWN_CHECK_KEYS.includes(k) && result[k] != null && !(Array.isArray(result[k]) && result[k].length === 0));
    check("the check ends 0 and says ready", result.ready === true && (result.blocking ?? []).length === 0, (result.blocking ?? []).slice(0, 3).join("; "));
    check("the check knows every key it reports", unknownKeys.length === 0, `the check reports ${unknownKeys.join(", ")}, which this job does not know`);
    check("the public project fits the data", result.public_project && result.public_project.versions_without_twin === 0, JSON.stringify(result.public_project));
    report.notes.push(`The check listed ${result.check.deferred?.length ?? 0} columns that the confirmed run converts with its own steps; they do not stop it (exit ${r.status}).`);
  });

  step("the switch", () => {
    const file = path.join(out, "guid-mapping.csv");
    const startMs = Date.now();
    const r = mustRun(["switch", "-confirm-switch", "-parallel", parallel, "-streams-empty", ...switchFlags, "-mapping-file", file]);
    report.switchSteps = parseStepLog(r.stderr, startMs);
    fs.writeFileSync(path.join(out, "switch.log"), r.stderr);
    fs.writeFileSync(path.join(out, "switch.out"), r.stdout);
    check("the command says that the switch is finished", /The switch is finished/.test(r.stdout), r.stdout.slice(0, 200));
    check("the command ran every step of the plan", report.switchSteps.length >= 15, `${report.switchSteps.length} steps logged`);
    mapping = { file };
  });

  step("checks of the converted database", () => {
    const bytes = fs.readFileSync(mapping.file);
    const rows = parseMapping(bytes.toString("utf8"));
    const want = expectedCounts(size);
    // The rows of every kind in kindTable, read before the switch: the mapping must hold exactly these.
    const counts = Object.fromEntries(activeKinds(kinds).filter((k) => k.inMap && !k.parent && kindsBefore[k.name]?.tables > 0).map((k) => [k.name, kindsBefore[k.name].rows]));
    const problems = mappingProblems(rows, fs.readFileSync(`${mapping.file}.sha256`, "utf8"), bytes, counts, [...activeKinds(kinds).filter((k) => k.inMap && !k.parent).map((k) => k.name), ...EXTRA_MAP_KINDS]);
    check("the file of old numbers is sound (SHA-256, GUID form, no GUID twice, rows of every kind)", problems.length === 0, problems.slice(0, 3).join("; "));
    // The same check for every kind of kindTable, from the table itself: a kind that is added there is checked here.
    const kindAfter = parseAfter(psql(url("prep"), { sql: afterSql(kinds) }));
    const found = kindProblems(kinds, { before: kindsBefore, after: kindAfter, mapping: mappingFromRows(rows), requireRows: true, rowChanges: KIND_ROW_CHANGES });
    check("every kind of kindTable was seeded, kept its rows, has uuid ids and no nil GUID, keeps its number in seq where it should, and has all its rows in the mapping", found.problems.length === 0, found.problems.slice(0, 4).join("; "));
    report.notes.push(`Kinds: ${kindSummary(kinds, kindsBefore, found.notChecked)}.`);
    projectGuid = Object.fromEntries(rows.filter((r) => r.kind === "project").map((r) => [String(r.old), r.guid]));
    const after = fingerprint(url("prep"));
    const rowProblems = rowCountProblems(before.counts, after.counts, projectGuid);
    check("no table lost rows, and the few that change are the expected ones", rowProblems.length === 0, rowProblems.slice(0, 4).join("; "));
    check("the schema of every project has the name of its GUID", (() => {
      const left = psql(url("prep"), { sql: `SELECT count(*) FILTER (WHERE nspname ~ '^p_[0-9]+$') || ',' || count(*) FILTER (WHERE nspname ~ '^p_[0-9a-f]{32}$') FROM pg_namespace` }).split(",");
      return Number(left[0]) === 0 && Number(left[1]) === want.projects;
    })(), "a schema p_<number> is left, or a schema is missing");
    const q = (sql) => psql(url("prep"), { sql });
    const guidOf = (kind, project, old) => rows.find((r) => r.kind === kind && r.project === project && r.old === old)?.guid;
    // A participant of a chat names its agent and project inside JSON.
    const p2 = projectGuid["2"].replaceAll("-", "");
    const meta = JSON.parse(q(`SELECT entity_meta FROM p_${p2}.chat_participants WHERE entity_name = 'application' ORDER BY seq LIMIT 1`));
    check("the JSON of a participant holds the GUIDs of its agent and project", meta.id === guidOf("agent", 2, 1) && meta.project_id === projectGuid["2"], JSON.stringify(meta));
    // The same agent number in two projects is two GUIDs.
    check("agent 1 of project 2 and agent 1 of project 3 are two objects", guidOf("agent", 2, 1) && guidOf("agent", 2, 1) !== guidOf("agent", 3, 1), "the file has no such agents or one GUID");
    // The marketplace listing points at the GUID of the agent of its source project.
    const listing = q(`SELECT entity_id || ' ' || source_project_id || ' ' || source_entity_id FROM elitea_marketplace.listings ORDER BY created_at, entity_id LIMIT 1`);
    check("a Marketplace listing holds GUIDs", listing.split(" ").every((v) => UUID_V4.test(v)), listing);
    // A trigger has a GUID for its id and the old number in seq; it points at the GUID of its agent.
    const trigger = q(`SELECT id::text || ' ' || seq::text || ' ' || application_id::text FROM p_${p2}.pipeline_triggers ORDER BY seq LIMIT 1`).split(" ");
    check("a pipeline trigger has a GUID, keeps its old number in seq, and its agent is a GUID", UUID_V4.test(trigger[0]) && trigger[0] === guidOf("pipeline_trigger", 2, Number(trigger[1])) && trigger[2] === guidOf("agent", 2, 1), trigger.join(" "));
    // A legal hold has a GUID for its id and the old number in seq; the GUID of its project is beside the project number.
    const hold = q(`SELECT id::text || ' ' || seq::text || ' ' || project_id::text || ' ' || project_guid::text FROM elitea_runtime.legal_holds WHERE scope = 'project' ORDER BY seq LIMIT 1`).split(" ");
    check("a legal hold has a GUID, keeps its old number in seq, and has the GUID of its project beside the project number", UUID_V4.test(hold[0]) && hold[0] === guidOf("legal_hold", 0, Number(hold[1])) && hold[3] === projectGuid[hold[2]], hold.join(" "));
    // Open and paused runs end with the reason of the upgrade; ended runs keep their state.
    const runs = q(`SELECT string_agg(DISTINCT state || '/' || desired_state || '/' || coalesce(cancel_reason, ''), ' ' ORDER BY state || '/' || desired_state || '/' || coalesce(cancel_reason, '')) FROM elitea_runtime.execution_jobs`);
    check("open and paused runs ended with the reason of the upgrade", runs === "RUNNING/CANCELLED/platform_upgrade SUCCEEDED/RUNNING/", runs);
    // Webhooks and the vault name the project by its GUID.
    check("an outbound webhook names its project by GUID", UUID_V4.test(q(`SELECT project_id FROM public.webhooks LIMIT 1`)), "");
    check("the vault rows are named after the GUID of the project", q(`SELECT count(*) FROM centry.secrets_key WHERE id ~ '^project-[0-9]+$'`) === "0", "a vault row is still named after a number");
    check("the agent worker's sessions are gone", psql(url("agent"), { sql: `SELECT count(*) FROM elitea_runtime.agent_sessions` }) === "0", "");
    check("the sandbox receipts are kept and name their project by GUID", (() => {
      const receipts = psql(url("agent"), { sql: `SELECT string_agg(tenant_id, ',' ORDER BY job_key) FROM elitea_runtime.sandbox_jobs WHERE tenant_id = project_id::text` });
      return receipts === Array.from({ length: size.projects }, (_, i) => projectGuid[String(i + 1)]).join(",");
    })(), "a receipt is missing or names another project");
    check("the helper tables are gone and the record of the run stays", q(`SELECT (to_regclass('elitea_switch.guid_map') IS NULL) AND (to_regclass('elitea_switch.run') IS NOT NULL)`) === "t", "");
  });

  step("comparison with a fresh install", () => {
    const freshEnv = { ...env, DATABASE_URL: url("fresh") };
    for (const args of [[], ["-all-tenants"]]) {
      const r = run(migrate, args, { env: freshEnv });
      if (r.status !== 0) throw new Error(`the fresh install failed: ${r.stderr.trim().split("\n").slice(-2).join(" | ")}`);
    }
    const r = mustRun(["switch", "-compare-url", url("fresh")], {}, [0, 4]);
    const lines = r.stdout.split("\n").filter(Boolean);
    const unknown = unknownDifferences(lines);
    check("the converted catalog equals a fresh install, except the tracked differences", unknown.length === 0, unknown.slice(0, 3).join("; "));
    const known = lines.length - unknown.length;
    if (known > 0) report.notes.push(`${known} tracked differences from a fresh install (see KNOWN_DIFFERENCES in guid-switch-rehearsal.mjs).`);
  });

  step("a second run changes nothing", () => {
    const after = fingerprint(url("prep"));
    const r = mustRun(["switch", "-confirm-switch", "-parallel", parallel, "-streams-empty", ...switchFlags, "-mapping-file", path.join(out, "second.csv")]);
    const again = fingerprint(url("prep"));
    check("a second confirmed run is a no-op", /finished/.test(r.stdout) && again.columns === after.columns && JSON.stringify(again.counts) === JSON.stringify(after.counts), r.stdout.slice(0, 160));
    const c = mustRun(["switch", "-check", ...switchFlags], {}, [0]);
    check("the check of a finished database says finished", JSON.parse(c.stdout).check.finished === true, "");
    fs.rmSync(path.join(out, "second.csv"), { force: true });
  });

  step("the migrate command on the converted database", () => {
    const before2 = fingerprint(url("prep"));
    const plain = run(migrate, [], { env: migrateEnv() });
    const tenants = run(migrate, ["-all-tenants"], { env: migrateEnv() });
    const passes = plain.status === 0 && tenants.status === 0;
    report.notes.push(`elitea-migrate on the converted database: no flag ends ${plain.status}, -all-tenants ends ${tenants.status}.`);
    check(`elitea-migrate and -all-tenants ${MIGRATE_ON_CONVERTED} on the converted database, as the runbook says (MIGRATE_ON_CONVERTED)`, passes === (MIGRATE_ON_CONVERTED === "passes"), (tenants.stderr || tenants.stdout || plain.stderr).trim().split("\n").slice(-2).join(" | ").slice(0, 300));
    const after2 = fingerprint(url("prep"));
    check("the migrate command changed no row and no column of the converted database", after2.columns === before2.columns && JSON.stringify(after2.counts) === JSON.stringify(before2.counts), "");
  });

  step("restore (back to the snapshot)", () => {
    psql(admin, { sql: `DROP DATABASE ${names.prep} WITH (FORCE)` });
    psql(admin, { sql: `DROP DATABASE ${names.agent} WITH (FORCE)` });
    psql(admin, { sql: `CREATE DATABASE ${names.prep} TEMPLATE ${names.snap}` });
    psql(admin, { sql: `CREATE DATABASE ${names.agent} TEMPLATE ${names.agentSnap}` });
    const restored = fingerprint(url("prep"));
    check("the restored database has the rows and the columns of before", restored.columns === before.columns && JSON.stringify(restored.counts) === JSON.stringify(before.counts), "the counts or the columns differ from the snapshot");
    check("the restored database has numbers again (schema p_1, no switch record)", psql(url("prep"), { sql: `SELECT (to_regnamespace('p_1') IS NOT NULL) AND (to_regnamespace('elitea_switch') IS NULL)` }) === "t", "");
    mustRun(["-guid-status"]);
    const c = mustRun(["switch", "-check", "-streams-empty", ...switchFlags], {}, [0]);
    const result = JSON.parse(c.stdout);
    check("the check on the restored database is as before the switch", result.started === false && (result.check.problems ?? []).length === 0, `started ${result.started}`);
  });

  psql(admin, { sql: `DROP DATABASE IF EXISTS ${names.snap} WITH (FORCE)` });
  psql(admin, { sql: `DROP DATABASE IF EXISTS ${names.agentSnap} WITH (FORCE)` });
  psql(admin, { sql: `DROP DATABASE IF EXISTS ${names.fresh} WITH (FORCE)` });

  const ok = !failed && report.checks.every((c) => c.ok);
  const markdown = renderReport(report);
  fs.writeFileSync(path.join(out, "report.json"), JSON.stringify(report, null, 2));
  fs.writeFileSync(path.join(out, "report.md"), markdown);
  process.stdout.write(`${markdown}\n`);
  if (env.GITHUB_STEP_SUMMARY) fs.appendFileSync(env.GITHUB_STEP_SUMMARY, `${markdown}\n`);
  return ok;
}

if (process.argv[1] && fileURLToPath(import.meta.url) === process.argv[1]) {
  main().then(
    (ok) => process.exit(ok ? 0 : 1),
    (error) => {
      process.stderr.write(`${error.stack || error.message}\n`);
      process.exit(1);
    },
  );
}
