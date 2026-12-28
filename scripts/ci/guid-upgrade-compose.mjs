#!/usr/bin/env node
// The compose leg of the GUID upgrade (ADR-0068, Amendment 2, story 27).
//
//   node scripts/ci/guid-upgrade-compose.mjs --from 8.1.0
//
// It brings up the standalone stack of the OLD release with that release's own
// published images and its own deploy/ files, seeds it, then brings up THIS
// tree's stack over the same volumes with `up` (the documented command) and
// checks the result: the job `elitea-upgrade` ended with 0, `elitea-upgrade-open`
// ended with 0, the old database is kept, every project schema is named by a
// GUID, every long-running service is up, and a second `up` changes nothing.
//
// The images. The workflow has pulled this commit's stack images with the
// pull-stack-images action: they are `ghcr.io/elitea-ng/<name>:standalone`. This
// script keeps them as `:new`, pulls the release's published images of the same
// names, and tags those `:standalone` for the first `up`. The images no release
// publishes (the mocks, the end-to-end model and the inventory engine's `:local`
// tag) stay this commit's: they take no part in the upgrade. Before the second
// `up` the new images become `:standalone` again.
//
// What only a real runner proves, and was never run where this was written: the
// container fence through the socket, the order of `depends_on` with a one-shot
// that stays exited, a stopped writer that compose does not start again, and the
// release images.

import { createHash } from "node:crypto";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";

import { checkHiddenProject } from "./guid-hidden-project.mjs";
import { checkKindsAfter, reportSeed, seedOldRelease } from "./guid-upgrade-kinds.mjs";
import {
  RELEASES,
  Report,
  carryOverGenerated,
  WINDOW_STEPS,
  gitTag,
  imageTag,
  inOrder,
  logHas,
  must,
  parseArgs,
  parseJsonLog,
  parseWindowTable,
  redact,
  retry,
  sh,
  stepsStarted,
  stream,
  waitUntil,
} from "./guid-upgrade-lib.mjs";

const args = parseArgs(process.argv.slice(2));
const FROM = args.from ?? "8.1.0";
if (!(FROM in RELEASES)) throw new Error(`--from ${FROM} is not a release the matrix knows (${Object.keys(RELEASES).join(", ")})`);

const REPO = resolve(new URL("../../", import.meta.url).pathname);
const OUT = resolve(process.env.GUID_UPGRADE_OUT ?? join(process.env.RUNNER_TEMP ?? "/tmp", `guid-upgrade-compose-${FROM}`));
const OLD_DIR = join(OUT, "old-tree");
const PROJECT = process.env.STANDALONE_PROJECT ?? "elitea-upgrade-ci";
const REGISTRY = "ghcr.io/elitea-ng";
// The images a release publishes (.github/workflows/publish.yml) and the compose tag each one has.
const PUBLISHED = [
  ["elitea-main", "standalone"],
  ["elitea-scheduler", "standalone"],
  ["elitea-subapp-host", "standalone"],
  ["elitea-web", "standalone"],
  ["elitea-llm-gateway", "standalone"],
  ["elitea-worker-rust", "standalone"],
  ["elitea-vector", "standalone"],
  ["elitea-doc-extractor", "standalone"],
  ["elitea-deepwiki-engine-native", "standalone"],
  ["elitea-inventory-engine", "local"],
];

mkdirSync(OUT, { recursive: true });

/** The SHA-256 of a file, empty when there is none. */
const fileHash = (path) => (existsSync(path) ? createHash("sha256").update(readFileSync(path)).digest("hex") : "");

const env = { STANDALONE_PROJECT: PROJECT, E2E_STACK: "compose" };
const stack = (tree, verb, extra = []) => stream("bash", [join(tree, "deploy/scripts/standalone-stack.sh"), verb, ...extra], { cwd: tree, env });

function fetchOldTree() {
  const tag = gitTag(FROM);
  must("git", ["fetch", "--no-tags", "--depth=1", "origin", `refs/tags/${tag}:refs/tags/${tag}`], { cwd: REPO });
  mkdirSync(OLD_DIR, { recursive: true });
  const piped = sh("sh", ["-c", `git archive ${JSON.stringify(tag)} | tar -x -C ${JSON.stringify(OLD_DIR)}`], { cwd: REPO });
  if (piped.code !== 0) throw new Error(`could not unpack ${tag}: ${piped.err.slice(-300)}`);
}

/** Keeps this commit's image as `<name>:new`, and puts the release's image under the compose tag. */
async function swapToOldImages() {
  for (const [name, tag] of PUBLISHED) {
    const compose = `${REGISTRY}/${name}:${tag}`;
    if (sh("docker", ["image", "inspect", compose], { quiet: true }).code !== 0) throw new Error(`${compose} is not in the engine: the workflow pulls this commit's stack images before this script runs`);
    must("docker", ["tag", compose, `${REGISTRY}/${name}:new`]);
    const remote = `${REGISTRY}/${name}:${imageTag(FROM)}`;
    await retry(() => must("docker", ["pull", "-q", remote]), { tries: 4, delayMs: 10_000 });
    must("docker", ["tag", remote, compose]);
  }
}

function swapToNewImages() {
  for (const [name, tag] of PUBLISHED) must("docker", ["tag", `${REGISTRY}/${name}:new`, `${REGISTRY}/${name}:${tag}`]);
}

const containers = (service, all = true) =>
  must("docker", ["ps", ...(all ? ["-a"] : []), "--filter", `label=com.docker.compose.project=${PROJECT}`, "--filter", `label=com.docker.compose.service=${service}`, "--format", "{{.ID}}"]).split("\n").filter(Boolean);

const exitCodeOf = (service) => {
  const id = containers(service)[0];
  if (!id) return null;
  const out = must("docker", ["inspect", "-f", "{{.State.Status}} {{.State.ExitCode}}", id]).trim().split(" ");
  return out[0] === "exited" ? Number(out[1]) : null;
};

const logOf = (service) => {
  const id = containers(service)[0];
  if (!id) return "";
  const r = sh("docker", ["logs", id], { quiet: true });
  return redact(r.out + r.err);
};

function sql(db, text) {
  const id = containers("postgres", false)[0];
  if (!id) throw new Error("the postgres container is not running");
  const r = sh("docker", ["exec", "-i", id, "psql", "-v", "ON_ERROR_STOP=1", "-U", "elitea", "-d", db, "-tA"], { input: text });
  if (r.code !== 0) throw new Error(`psql in ${db} ended with ${r.code}: ${redact(r.err).slice(-400)}`);
  return r.out.trim();
}

/** The services that are meant to run and are not: a stopped writer that compose did not start again would be here. */
function notRunning() {
  const rows = must("docker", ["ps", "-a", "--filter", `label=com.docker.compose.project=${PROJECT}`, "--format", '{{.Label "com.docker.compose.service"}}|{{.State}}|{{.Status}}|{{.Label "com.docker.compose.oneoff"}}']).split("\n").filter(Boolean);
  return rows
    .map((r) => r.split("|"))
    .filter(([, state, status]) => !(state === "running" && !/unhealthy|starting/.test(status)) && !(state === "exited" && /Exited \(0\)/.test(status)))
    .map(([service, state, status]) => `${service}: ${status || state}`);
}

async function leg(report) {
  console.log(`== the old release ${FROM}`);
  fetchOldTree();
  await swapToOldImages();
  if (stack(OLD_DIR, "certs") !== 0) throw new Error("certs of the old release failed");
  if (stack(OLD_DIR, "up") !== 0) throw new Error("up of the old release failed");
  if (stack(OLD_DIR, "seed") !== 0) throw new Error("seed of the old release failed");

  // A row of every kind that this release can hold, in its first two project schemas (tolerant: what the release lacks is skipped and reported).
  const kindSeed = seedOldRelease(sql);
  reportSeed(report, kindSeed, FROM);

  const before = {
    databases: sql("postgres", "SELECT datname || ':' || datallowconn FROM pg_database WHERE NOT datistemplate ORDER BY 1").split("\n"),
    projects: sql("elitea", "SELECT count(*) FROM centry.project"),
    schemas: Number(sql("elitea", "SELECT count(*) FROM pg_namespace WHERE nspname ~ '^p_[0-9]+$'")),
  };
  report.check("seed: the old release has projects and numbered schemas", Number(before.projects) > 0 && Number(sql("elitea", "SELECT count(*) FROM pg_namespace WHERE nspname ~ '^p_[0-9]+$'")) > 0, `${before.projects} projects`);
  report.check("seed: the old release did not run the upgrade job", containers("elitea-upgrade").length === 0, "");

  // A person keeps their checkout and pulls the new release into it, so the files the stack generated
  // (certificates, signing secrets, the vault master key) are still there. This harness starts the new
  // release in a second tree, so it carries them over; it must not make new ones, and the new secrets
  // would not open the vault of the old database. `certs` then adds only what the new release needs.
  console.log("== this commit: the old deployment's generated files");
  const carried = carryOverGenerated(OLD_DIR, REPO);
  report.check("the generated files of the old deployment are carried over", carried.includes("deploy/certs") && carried.includes("deploy/.stack-secrets"), carried.join(", ") || "none");
  const caBefore = fileHash(join(REPO, "deploy/certs/ca.crt"));
  if (stack(REPO, "certs") !== 0) throw new Error("certs of this commit failed");
  report.check("certs of this commit kept the certificate authority of the old deployment", caBefore !== "" && caBefore === fileHash(join(REPO, "deploy/certs/ca.crt")), "");

  console.log("== this commit: up");
  swapToNewImages();
  const code = stack(REPO, "up");
  report.check("up of this commit ended with 0", code === 0, `exit ${code}`);

  const upgradeExit = exitCodeOf("elitea-upgrade");
  const openExit = exitCodeOf("elitea-upgrade-open");
  report.check("the job elitea-upgrade ended with 0", upgradeExit === 0, `exit ${upgradeExit}`);
  report.check("the job elitea-upgrade-open ended with 0", openExit === 0, `exit ${openExit}`);

  const pre = parseJsonLog(logOf("elitea-upgrade"));
  const open = logOf("elitea-upgrade-open");
  const openLines = parseJsonLog(open);
  report.check("the steps of the window ran in order", inOrder(stepsStarted(pre), WINDOW_STEPS), `saw ${stepsStarted(pre).join(", ") || "none"}`);
  report.check("the pre step finished by itself", logHas(pre, "the pre step is finished: the names are swapped"), "");
  report.check("the stored files were given their GUID names", logHas(pre, "stored objects: every object has its name with the project GUID"), "");
  report.check("no line of the pre step is an error", !pre.some((l) => l.level === "ERROR"), pre.filter((l) => l.level === "ERROR").map((l) => l.msg).slice(0, 3).join("; "));
  report.check("the open step ended with the platform open", logHas(openLines, "the platform is open on the converted database"), "");
  const table = parseWindowTable(open);
  report.check("the window table has a row for every step and each is ok", table.rows.length >= 12 && table.rows.every((r) => r.outcome === "ok"), `${table.rows.length} rows; not ok: ${table.rows.filter((r) => r.outcome !== "ok").map((r) => r.label).join(", ") || "none"}`);
  if (table.rows.length) console.log(table.rows.map((r) => `  ${r.label.padEnd(34)} ${r.time.padStart(10)} ${r.share.padStart(5)}`).join("\n"));

  const dbs = sql("postgres", "SELECT datname || ':' || datallowconn FROM pg_database WHERE NOT datistemplate ORDER BY 1").split("\n");
  report.check("the new database is open and the old one is kept and closed", dbs.includes("elitea:true") && dbs.includes("elitea_pre_guid:false"), dbs.join(" "));
  report.check("the agent-state database was swapped as well", dbs.includes("agentstate:true") && dbs.includes("agentstate_pre_guid:false"), dbs.join(" "));
  report.check("no copy is left under its working name", !dbs.some((d) => d.includes("_guid_new")), "");
  report.check("no project schema is named by a number, and one is named by a GUID", sql("elitea", "SELECT count(*) FROM pg_namespace WHERE nspname ~ '^p_[0-9]+$'") === "0" && Number(sql("elitea", "SELECT count(*) FROM pg_namespace WHERE nspname ~ '^p_[0-9a-f]{32}$'")) >= 1, "");
  report.check("the mapping table holds the old numbers", Number(sql("elitea", "SELECT count(*) FROM elitea_audit.guid_number_map")) > 0, "");
  // The first start of the new release makes the hidden project of the admin assistant: exactly one
  // project and one schema more, and no old project lost. Waited for before the kinds are counted.
  await checkHiddenProject(sql, report, {
    before: { projects: Number(before.projects), schemas: before.schemas }, label: "upgrade",
    wait: (fn) => waitUntil(fn, { timeoutMs: 300_000, everyMs: 5_000, what: "the hidden project to be ready" }),
  });
  checkKindsAfter(sql, kindSeed, report, { label: "upgrade" });

  const down = await waitUntil(() => (notRunning().length === 0 ? [] : null), { timeoutMs: 300_000, everyMs: 5_000, what: "every service to run" }).catch(() => notRunning());
  report.check("every service runs again, every one-shot ended with 0", down.length === 0, down.join("; "));

  // The steady state: the same command again, on a converted deployment.
  const startsBefore = pre.filter((l) => l.msg === "step starts").length;
  const again = stack(REPO, "up");
  report.check("a second up ended with 0", again === 0, `exit ${again}`);
  const after = parseJsonLog(logOf("elitea-upgrade"));
  report.check("the second up found the database converted and fenced nothing", after.filter((l) => l.msg === "step starts").length === startsBefore || logHas(after, "the database is converted already"), "");
  report.check("the second up left every service running", notRunning().length === 0, notRunning().join("; "));
}

async function main() {
  const report = new Report(`compose: from ${FROM}`);
  try {
    await leg(report);
  } catch (e) {
    report.fail("the leg ran to its end", redact(e.message));
  } finally {
    try {
      const lines = [];
      for (const s of ["elitea-upgrade", "elitea-upgrade-open", "elitea-main", "postgres"]) lines.push(`== ${s}`, logOf(s).split("\n").slice(-200).join("\n"));
      lines.push("== ps", must("docker", ["ps", "-a", "--filter", `label=com.docker.compose.project=${PROJECT}`, "--format", "{{.Names}}\t{{.Status}}"]));
      writeFileSync(join(OUT, "diagnostics.txt"), lines.join("\n"));
    } catch {
      // the engine may be gone
    }
    writeFileSync(join(OUT, "report.md"), report.markdown());
    report.publish();
  }
  console.log(report.markdown());
  process.exit(report.failed.length ? 1 : 0);
}

await main();
