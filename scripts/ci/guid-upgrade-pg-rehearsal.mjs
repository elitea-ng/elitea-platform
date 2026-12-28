#!/usr/bin/env node
// The whole upgrade to GUIDs on one PostgreSQL server, with the real command
// `elitea-migrate upgrade` (ADR-0068, Amendment 2). It needs no cluster, no
// container and no object store, so it runs on a laptop and in the unit jobs.
//
// What it does, in this order:
//   1. makes a database of an older release (the binary of that release, with the
//      seed of guid-switch-seed.mjs), and takes its fingerprint;
//   2. upgrade, with a check that fails: the command ends 6, and the original
//      database is as it was (fingerprint, name, connections allowed, no copy);
//   3. upgrade, with a check that stops the job in the middle (the job process is
//      killed with SIGKILL while the new server's check runs), then upgrade again:
//      the second instance resumes and finishes, ends 0;
//   4. checks of the converted database: the old database is kept under its new
//      name and is the same as before, the schemas carry GUIDs, no number is left;
//   5. "upgrade open", a second "upgrade" that finds nothing to do, "mapping-export",
//      "cleanup" before the keep time;
//   6. a fresh install: an empty database is migrated and converted in place.
//
// The older database also holds content that costs a person time and money to
// make again: a wiki of DeepWiki, a graph of Inventory with the answers of the
// model, and the state of the Inventory refresh. It is read before the upgrade,
// after a returned upgrade (nothing changed), and after the conversion (the same
// content, with GUIDs for the numbers), also after the GUID migrations of the two
// engines have run on the converted database, which must change nothing.
//
// The check of the new server is a stand-in script that sits beside the
// elitea-migrate copy, where the command looks for `elitea-main`. With
// GUID_UPGRADE_MAIN_BIN set to a real elitea-main it is the real binary, and the
// result is reported as it is.
//
// The fence is the one of the native script, with a state directory that holds
// no service: nothing runs on this machine that could write.
//
//   GUID_UPGRADE_ADMIN_URL   postgres://user@host:port/postgres, a superuser (default: the CI service)
//   ELITEA_MIGRATE           the built elitea-migrate of this tree
//   ELITEA_MIGRATE_OLD       the elitea-migrate of the older release (default: ELITEA_MIGRATE)
//   GUID_UPGRADE_MAIN_BIN    the real elitea-main, to try its selfcheck on the converted database
//   GUID_UPGRADE_OUT         folder for the report and the logs (default: ./guid-upgrade-rehearsal)
//   GUID_SWITCH_SIZE         JSON, as for the switch rehearsal

import { spawn, spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { MAPPING_SQL, afterSql, beforeSql, kindProblems, kindSummary, parseAfter, parseBefore, parseMapping } from "./guid-kind-check.mjs";
import { readKindTable } from "./guid-kinds.mjs";
import { agentStateSql, expectedCounts, normalize, projectsSql, seedSql } from "./guid-switch-seed.mjs";
import { FACTS, GUID_SQL, IDS, contentSql, engineGuidMigration, engineHistory, expectedAfter, factDifferences, idProblems, readFacts } from "./guid-upgrade-content.mjs";

const ROOT = fileURLToPath(new URL("../../", import.meta.url));

export const EXIT = Object.freeze({ ok: 0, failed: 1, usage: 2, refused: 3, returned: 6, held: 7 });

/** The shell script that stands in for `elitea-main selfcheck`. Its mode is read from a file. */
export const STUB = `#!/bin/sh
# stand-in for "elitea-main selfcheck" in the rehearsal
[ "$1" = selfcheck ] || exit 2
mode=$(cat "$GUP_STUB_DIR/mode")
case "$mode" in
  pass) echo '{"check":"stub","ok":true}'; exit 0 ;;
  fail) echo '{"check":"stub","ok":false,"detail":"the rehearsal made this check fail"}'; exit 1 ;;
  hang) touch "$GUP_STUB_DIR/started"; sleep 600 ;;
esac
exit 2
`;

export function withDatabase(url, name) {
  const u = new URL(url);
  u.pathname = `/${name}`;
  return u.toString();
}

/** The log lines (JSON) of a command's standard output, parsed; other lines are kept as text. */
export function logLines(stdout) {
  return stdout
    .split("\n")
    .filter(Boolean)
    .map((line) => {
      try {
        return JSON.parse(line);
      } catch {
        return { msg: line };
      }
    });
}

/** Names of the steps that the window table of a log mentions, in order of appearance. */
export function messages(stdout) {
  return logLines(stdout).map((l) => l.msg ?? "");
}

const COUNTS_SQL = `
SELECT coalesce(json_object_agg(n.nspname || '.' || c.relname,
       (xpath('/row/c/text()', query_to_xml(format('select count(*) as c from %I.%I', n.nspname, c.relname), false, true, '')))[1]::text::bigint), '{}'::json)
  FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
 WHERE c.relkind IN ('r', 'p') AND NOT c.relispartition
   AND n.nspname !~ '^(pg_|information_schema$)'`;

const COLUMNS_SQL = `
SELECT md5(string_agg(table_schema || '.' || table_name || '.' || column_name || ':' || data_type || ':' || is_nullable, ',' ORDER BY table_schema, table_name, ordinal_position))
  FROM information_schema.columns WHERE table_schema !~ '^(pg_|information_schema$)'`;

function run(command, args, options = {}) {
  const result = spawnSync(command, args, { encoding: "utf8", maxBuffer: 1 << 30, ...options });
  return { status: result.status, stdout: result.stdout ?? "", stderr: result.stderr ?? "", error: result.error };
}

/** `single` runs a file as one transaction, as the migrate Job of an engine does (some files lock a table). */
function psql(url, { sql, file, single }) {
  const args = ["-X", "-q", "-At", "-v", "ON_ERROR_STOP=1", ...(single ? ["--single-transaction"] : []), url];
  if (file) args.push("-f", file);
  else args.push("-c", sql);
  const r = run("psql", args);
  if (r.status !== 0) throw new Error(`psql failed: ${(r.stderr || String(r.error)).trim().split("\n").slice(0, 4).join(" | ")}`);
  return r.stdout.trim();
}

function fingerprint(url) {
  const counts = JSON.parse(psql(url, { sql: COUNTS_SQL }));
  const columns = psql(url, { sql: COLUMNS_SQL });
  return { counts, columns, rows: Object.values(counts).reduce((a, b) => a + Number(b), 0) };
}

/** The tables whose row count differs between two fingerprints, as "table: before -> after". */
export function countDifferences(a, b) {
  const out = [];
  for (const key of new Set([...Object.keys(a), ...Object.keys(b)])) {
    if (a[key] !== b[key]) out.push(`${key}: ${a[key] ?? "missing"} -> ${b[key] ?? "missing"}`);
  }
  return out.sort();
}

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

export async function main(env = process.env) {
  const admin = env.GUID_UPGRADE_ADMIN_URL || "postgres://postgres:postgres@localhost:5432/postgres";
  const migrate = env.ELITEA_MIGRATE || "elitea-migrate";
  const migrateOld = env.ELITEA_MIGRATE_OLD || migrate;
  const out = path.resolve(env.GUID_UPGRADE_OUT || "guid-upgrade-rehearsal");
  const size = normalize(env.GUID_SWITCH_SIZE ? JSON.parse(env.GUID_SWITCH_SIZE) : { projects: 6, agents: 3, chats: 3, messages: 3, listings: 4 });
  fs.rmSync(out, { recursive: true, force: true });
  const work = path.join(out, "work");
  for (const d of ["bin", "stub", path.join("state", "run"), path.join("state", "exit")]) fs.mkdirSync(path.join(work, d), { recursive: true });
  // The job looks for elitea-main beside itself: a copy of the binary in its own folder.
  const jobBinary = path.join(work, "bin", "elitea-migrate");
  fs.copyFileSync(migrate, jobBinary);
  fs.chmodSync(jobBinary, 0o755);
  const mainBinary = path.join(work, "bin", "elitea-main");
  fs.writeFileSync(mainBinary, STUB, { mode: 0o755 });
  const stubDir = path.join(work, "stub");
  const setStub = (mode) => fs.writeFileSync(path.join(stubDir, "mode"), mode);

  const names = { app: "gup_app", agent: "gup_agent", freshApp: "gup_fresh", freshAgent: "gup_fresh_agent" };
  const url = (key) => withDatabase(admin, names[key]);
  const report = { size, steps: [], checks: [], notes: [], runs: [] };
  const check = (name, ok, detail = "") => report.checks.push({ name, ok: Boolean(ok), detail });
  let failed = false;
  const step = async (name, fn) => {
    if (failed) return;
    const started = Date.now();
    try {
      await fn();
      report.steps.push({ name, seconds: (Date.now() - started) / 1000, ok: true });
    } catch (error) {
      failed = true;
      report.steps.push({ name, seconds: (Date.now() - started) / 1000, ok: false, error: error.message });
    }
  };

  const upgradeEnv = (dbs) => ({
    PATH: env.PATH,
    HOME: env.HOME,
    DATABASE_URL: url(dbs.app),
    AGENTSTATE_DATABASE_URL: url(dbs.agent),
    ELITEA_UPGRADE_ADMIN_DATABASE_URL: admin,
    ELITEA_UPGRADE_NATIVE_STATE_DIR: path.join(work, "state"),
    ELITEA_ARTIFACTS_ENABLED: "false",
    // The seed has open runs. The window does not wait for them (the real wait is
    // 10 minutes): the conversion ends them on the copy.
    ELITEA_UPGRADE_DRAIN_RUNS_SECONDS: "0",
    GUP_STUB_DIR: stubDir,
  });
  const upgradeOld = (args, dbs) => run(migrateOld, args, { env: { ...upgradeEnv(dbs) } });
  const upgrade = (args, dbs = { app: "app", agent: "agent" }) => run(jobBinary, args, { env: upgradeEnv(dbs) });
  const logRun = (label, r) => {
    fs.writeFileSync(path.join(out, `${label}.log`), r.stdout + (r.stderr ? `\n--- stderr\n${r.stderr}` : ""));
    report.runs.push({ label, status: r.status });
  };

  const databases = () => psql(admin, { sql: `SELECT string_agg(datname || ':' || datallowconn, ' ' ORDER BY datname) FROM pg_database WHERE datname LIKE 'gup\\_%'` });
  const dbExists = (name) => psql(admin, { sql: `SELECT count(*) FROM pg_database WHERE datname = '${name}'` }) === "1";
  const allowsConnections = (name) => psql(admin, { sql: `SELECT datallowconn FROM pg_database WHERE datname = '${name}'` }) === "t";
  const dropAll = () => {
    for (const n of [...Object.values(names), "elitea_upgrade", ...Object.values(names).map((n) => `elitea_upgrade_${n}`)]) psql(admin, { sql: `DROP DATABASE IF EXISTS ${n} WITH (FORCE)` });
    for (const suffix of ["_guid_new", "_pre_guid"]) for (const n of Object.values(names)) psql(admin, { sql: `DROP DATABASE IF EXISTS ${n}${suffix} WITH (FORCE)` });
  };

  let before;
  let beforeAgent;
  let contentBefore;
  let kindsBefore;
  const kinds = readKindTable();
  const readContent = (questions) => readFacts((sql) => psql(url("app"), { sql }), questions);

  await step("database of the older release", () => {
    dropAll();
    for (const key of ["app", "agent"]) psql(admin, { sql: `CREATE DATABASE ${names[key]}` });
    const dbs = { app: "app", agent: "agent" };
    const must = (args) => {
      const r = upgradeOld(args, dbs);
      if (r.status !== 0) throw new Error(`the older release's elitea-migrate ${args.join(" ")} ended ${r.status}: ${(r.stderr || r.stdout).trim().split("\n").slice(-3).join(" | ").slice(0, 500)}`);
    };
    must([]);
    psql(url("app"), { sql: projectsSql(size) });
    must(["-all-tenants"]);
    must(["-agentstate"]);
    const seed = path.join(out, "seed.sql");
    fs.writeFileSync(seed, seedSql(size));
    psql(url("app"), { file: seed });
    psql(url("agent"), { sql: agentStateSql(size) });
    fs.rmSync(seed);
    // The tables of the two engines, from the migrations of the older release, and their content.
    for (const engine of ["deepwiki", "inventory"]) for (const file of engineHistory(ROOT, engine)) psql(url("app"), { file, single: true });
    const content = path.join(out, "content.sql");
    fs.writeFileSync(content, contentSql());
    psql(url("app"), { file: content });
    fs.rmSync(content);
    contentBefore = readContent(FACTS);
    check("the content (a wiki, a graph, the refresh state) is in the older database", Object.values(contentBefore).every((v) => v !== ""), JSON.stringify(contentBefore));
    before = fingerprint(url("app"));
    beforeAgent = fingerprint(url("agent"));
    kindsBefore = parseBefore(psql(url("app"), { sql: beforeSql(kinds) }));
    const want = expectedCounts(size);
    check("the seed wrote the rows it should", before.counts["centry.project"] === want.projects, `projects ${before.counts["centry.project"]}`);
    check("the older database has numbers (schema p_1) and no GUID tables", psql(url("app"), { sql: `SELECT (to_regnamespace('p_1') IS NOT NULL) AND (to_regnamespace('elitea_switch') IS NULL)` }) === "t", "");
    report.notes.push(`The older database: ${before.rows} rows; migration head ${psql(url("app"), { sql: "SELECT max(version) FROM elitea_runtime.schema_migrations WHERE target_kind = 'shared'" })}.`);
  });

  await step("upgrade with a failing check returns the platform", () => {
    setStub("fail");
    const r = upgrade(["upgrade"]);
    logRun("upgrade-failing-check", r);
    check("the command ends 6 (returned to the old state)", r.status === EXIT.returned, `exit ${r.status}: ${(r.stderr || r.stdout).trim().split("\n").slice(-2).join(" | ").slice(0, 400)}`);
    check("the original database has its name and allows connections", dbExists(names.app) && allowsConnections(names.app), databases());
    check("no copy and no old-name database is left", !dbExists(`${names.app}_guid_new`) && !dbExists(`${names.app}_pre_guid`) && !dbExists(`${names.agent}_guid_new`), databases());
    const after = fingerprint(url("app"));
    check("the original is as it was (every table, every row count, every column)", after.columns === before.columns && JSON.stringify(after.counts) === JSON.stringify(before.counts), "the fingerprint changed");
    const afterAgent = fingerprint(url("agent"));
    check("the agent-state database is as it was", afterAgent.columns === beforeAgent.columns && JSON.stringify(afterAgent.counts) === JSON.stringify(beforeAgent.counts), "the fingerprint changed");
    check("the maintenance setting is back to what it was", psql(url("app"), { sql: `SELECT count(*) FROM centry.platform_config WHERE section = 'maintenance' AND key = 'maintenance_enabled' AND value::text = 'true'` }) === "0", "maintenance is still on");
    const contentReturned = factDifferences(contentBefore, readContent(FACTS));
    check("the wiki, the graph and the refresh state are as they were after the return", contentReturned.length === 0, contentReturned.join("; "));
  });

  await step("a job that is killed in the middle is resumed by the next one", async () => {
    setStub("hang");
    fs.rmSync(path.join(stubDir, "started"), { force: true });
    const child = spawn(jobBinary, ["upgrade"], { env: upgradeEnv({ app: "app", agent: "agent" }), detached: true, stdio: ["ignore", fs.openSync(path.join(out, "upgrade-killed.log"), "w"), "ignore"] });
    const exited = new Promise((resolve) => child.on("exit", (code, signal) => resolve({ code, signal })));
    const deadline = Date.now() + 240000;
    while (!fs.existsSync(path.join(stubDir, "started")) && Date.now() < deadline) {
      await sleep(500);
    }
    const reached = fs.existsSync(path.join(stubDir, "started"));
    check("the job reached the check of the new server (the copy is converted)", reached, "the check never started");
    if (!reached) {
      process.kill(-child.pid, "SIGKILL");
      throw new Error("the job did not reach the check");
    }
    // The job and the check are killed together, as a node that dies takes its pods.
    process.kill(-child.pid, "SIGKILL");
    const ended = await exited;
    check("the job died by SIGKILL", ended.signal === "SIGKILL", JSON.stringify(ended));
    check("the copy exists and the original refuses connections while nobody works", dbExists(`${names.app}_guid_new`) && !allowsConnections(names.app), databases());
    report.runs.push({ label: "upgrade-killed", status: `signal ${ended.signal}` });

    setStub("pass");
    const r = upgrade(["upgrade"]);
    logRun("upgrade-resumed", r);
    check("the second instance finishes (exit 0)", r.status === EXIT.ok, `exit ${r.status}: ${(r.stderr || r.stdout).trim().split("\n").slice(-3).join(" | ").slice(0, 600)}`);
    check("it said that it resumed a run", /resum/i.test(r.stdout), "no line about a resumed run");
  });

  await step("the converted database", () => {
    const want = expectedCounts(size);
    check("the original is kept under its new name, refuses connections and is as it was", dbExists(`${names.app}_pre_guid`) && !allowsConnections(`${names.app}_pre_guid`), databases());
    check("the live database has the old name and allows connections", dbExists(names.app) && allowsConnections(names.app), databases());
    // The old database is read through its template-copied twin: connections are refused to it by design.
    const q = (sql) => psql(url("app"), { sql });
    check("every project schema has the name of its GUID, and no number is left", Number(q(`SELECT count(*) FROM pg_namespace WHERE nspname ~ '^p_[0-9]+$'`)) === 0 && Number(q(`SELECT count(*) FROM pg_namespace WHERE nspname ~ '^p_[0-9a-f]{32}$'`)) === want.projects, "");
    check("the mapping of old numbers is a table", q(`SELECT to_regclass('elitea_audit.guid_number_map') IS NOT NULL`) === "t", "");
    // Every kind of kindTable: seeded, the same rows, uuid ids, no nil GUID, the old number in seq where it is kept, all rows in the mapping table.
    const found = kindProblems(kinds, { before: kindsBefore, after: parseAfter(q(afterSql(kinds))), mapping: parseMapping(q(MAPPING_SQL)), requireRows: true });
    check("every kind of kindTable was seeded, kept its rows, has uuid ids and no nil GUID, keeps its number in seq where it should, and has all its rows in the mapping table", found.problems.length === 0, found.problems.slice(0, 4).join("; "));
    report.notes.push(`Kinds: ${kindSummary(kinds, kindsBefore, found.notChecked)}.`);
    check("the finished marker of the conversion is there", q(`SELECT count(*) > 0 FROM elitea_switch.progress WHERE step = 'cleanup'`) === "t", "");
    const projects = Number(q(`SELECT count(*) FROM centry.project`));
    check("no project was lost", projects === want.projects, `${projects} projects, want ${want.projects}`);
    // The pre step leaves the platform in maintenance: the new servers are not started yet.
    check("the platform is still in maintenance until the open step", q(`SELECT count(*) FROM centry.platform_config WHERE section = 'maintenance' AND key = 'maintenance_enabled' AND value::text = 'true'`) === "1", "");
    // The old database, with its connections allowed for the moment of the proof.
    psql(admin, { sql: `ALTER DATABASE ${names.app}_pre_guid WITH ALLOW_CONNECTIONS true` });
    const pre = fingerprint(withDatabase(admin, `${names.app}_pre_guid`));
    psql(admin, { sql: `ALTER DATABASE ${names.app}_pre_guid WITH ALLOW_CONNECTIONS false` });
    // The one change that the job makes to the original before it guards it: the maintenance row.
    const changed = countDifferences(before.counts, pre.counts);
    // The wiki, the graph and the refresh state: kept, with the GUID of each number.
    const guids = {};
    for (const [name, sql] of Object.entries(GUID_SQL)) guids[name] = q(sql);
    check("the mapping names the project and the two toolkits of the content", Object.values(guids).every((g) => /^[0-9a-f-]{36}$/.test(g)), JSON.stringify(guids));
    const contentAfter = readContent(FACTS);
    const contentChanged = factDifferences(expectedAfter(contentBefore), contentAfter);
    check("the wiki, the graph, the answers of the model and the refresh state are kept (only the types of the ids change)", contentChanged.length === 0, contentChanged.join("; "));
    const wrongIds = idProblems(readContent(IDS), guids);
    check("their ids are the GUIDs of the project and the toolkits the numbers named", wrongIds.length === 0, wrongIds.join("; "));
    // The migrate Jobs of the engines run on the converted database, before the new servers.
    for (const engine of ["deepwiki", "inventory"]) psql(url("app"), { file: engineGuidMigration(ROOT, engine), single: true });
    const contentGuarded = factDifferences(contentAfter, readContent(FACTS));
    check("the GUID migrations of the engines change nothing on the converted database", contentGuarded.length === 0 && idProblems(readContent(IDS), guids).length === 0, contentGuarded.join("; "));
    check("the old database is the one from before (every column; the only row added is the maintenance setting)", pre.columns === before.columns && changed.length === 1 && changed[0] === "centry.platform_config: " + before.counts["centry.platform_config"] + " -> " + (Number(before.counts["centry.platform_config"]) + 1), changed.join("; ") || "the columns differ");
  });

  await step("open, a second upgrade, the export and the clean-up before the keep time", () => {
    const opened = upgrade(["upgrade", "open"]);
    logRun("open", opened);
    check("open ends 0", opened.status === EXIT.ok, `exit ${opened.status}: ${(opened.stderr || opened.stdout).trim().split("\n").slice(-2).join(" | ").slice(0, 400)}`);
    check("open puts the maintenance setting back to what it was", psql(url("app"), { sql: `SELECT count(*) FROM centry.platform_config WHERE section = 'maintenance' AND key = 'maintenance_enabled'` }) === "0", "the maintenance setting is still there");
    const live = fingerprint(url("app"));
    const again = upgrade(["upgrade"]);
    logRun("upgrade-again", again);
    const after = fingerprint(url("app"));
    check("a second upgrade of the converted deployment ends 0 and changes nothing", again.status === EXIT.ok && after.columns === live.columns && JSON.stringify(after.counts) === JSON.stringify(live.counts), `exit ${again.status}: ${(again.stderr || again.stdout).trim().split("\n").slice(-2).join(" | ").slice(0, 400)}`);
    const exported = upgrade(["upgrade", "mapping-export"]);
    check("mapping-export prints the mapping (a header and one line for each project at least)", exported.status === EXIT.ok && exported.stdout.split("\n").filter(Boolean).length > expectedCounts(size).projects, `exit ${exported.status}, ${exported.stdout.split("\n").length} lines`);
    const cleaned = upgrade(["upgrade", "cleanup"]);
    check("cleanup before the keep time ends 0 and keeps the old database", cleaned.status === EXIT.ok && dbExists(`${names.app}_pre_guid`), `exit ${cleaned.status}`);
  });

  await step("a fresh install is migrated and converted in place", () => {
    for (const key of ["freshApp", "freshAgent"]) psql(admin, { sql: `CREATE DATABASE ${names[key]}` });
    setStub("fail"); // a fresh install runs no check: a failing one must not matter
    const r = upgrade(["upgrade"], { app: "freshApp", agent: "freshAgent" });
    logRun("upgrade-fresh", r);
    check("the fresh install ends 0, with no window", r.status === EXIT.ok, `exit ${r.status}: ${(r.stderr || r.stdout).trim().split("\n").slice(-3).join(" | ").slice(0, 600)}`);
    check("it made no copy and no old-name database", !dbExists(`${names.freshApp}_guid_new`) && !dbExists(`${names.freshApp}_pre_guid`), databases());
    check("the fresh database is converted (finished marker, no number schema)", psql(url("freshApp"), { sql: `SELECT count(*) > 0 FROM elitea_switch.progress WHERE step = 'cleanup'` }) === "t", "");
  });

  if (env.GUID_UPGRADE_MAIN_BIN && !failed) {
    await step("the real selfcheck of elitea-main on the converted database (information)", () => {
      const r = run(env.GUID_UPGRADE_MAIN_BIN, ["selfcheck"], {
        env: {
          PATH: env.PATH,
          DATABASE_URL: url("app"),
          ELITEA_ARTIFACTS_ENABLED: "false",
          ELITEA_RUNTIME_ENABLED: "false",
          OTEL_SDK_DISABLED: "true",
          ...(env.GUID_UPGRADE_MAIN_ENV ? JSON.parse(env.GUID_UPGRADE_MAIN_ENV) : {}),
        },
      });
      fs.writeFileSync(path.join(out, "selfcheck-real.log"), `${r.stdout}\n--- stderr\n${r.stderr}`);
      report.notes.push(`The real selfcheck on the converted database ended ${r.status}: ${r.stdout.trim().split("\n").slice(-3).join(" | ").slice(0, 600)}`);
    });
  }

  if (env.GUID_UPGRADE_KEEP !== "1") {
    try {
      dropAll();
    } catch (error) {
      report.notes.push(`The clean-up of the databases failed: ${error.message}`);
    }
  }

  const ok = !failed && report.checks.every((c) => c.ok);
  const lines = ["# GUID upgrade rehearsal on one PostgreSQL server", "", "| Step | Time | Result |", "| --- | ---: | --- |"];
  for (const s of report.steps) lines.push(`| ${s.name} | ${s.seconds.toFixed(1)} s | ${s.ok ? "ok" : `FAILED: ${s.error}`} |`);
  lines.push("", "| Check | Result |", "| --- | --- |");
  for (const c of report.checks) lines.push(`| ${c.name} | ${c.ok ? "ok" : `FAILED: ${c.detail}`} |`);
  if (report.notes.length) lines.push("", ...report.notes.map((n) => `- ${n}`));
  const markdown = `${lines.join("\n")}\n`;
  fs.writeFileSync(path.join(out, "report.json"), JSON.stringify(report, null, 2));
  fs.writeFileSync(path.join(out, "report.md"), markdown);
  process.stdout.write(markdown);
  if (env.GITHUB_STEP_SUMMARY) fs.appendFileSync(env.GITHUB_STEP_SUMMARY, markdown);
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
