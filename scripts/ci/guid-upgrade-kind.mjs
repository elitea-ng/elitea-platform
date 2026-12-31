#!/usr/bin/env node
// One leg of the GUID upgrade on kind (ADR-0068, Amendment 2, story 27).
//
//   node scripts/ci/guid-upgrade-kind.mjs --from 8.1.0 --case upgrade|failing-check|killed-job
//
// It installs the OLD release of the chart with its own kind stack, seeds data,
// and runs ONE `helm upgrade` to THIS tree's chart, with the documented
// --timeout. Then it asserts the result from outside: the log of the job, the
// databases, the schemas, the mapping table, the stored objects, the pods.
//
//   upgrade        the plain upgrade, and a second one that finds nothing to do
//   failing-check  two faults, one after the other. A stored secret that does
//                  not open is refused by step A1 BEFORE the stop (exit 3): the
//                  platform is never fenced, no copy is made. Then a fault that
//                  only the copy can show (a table of a later migration exists
//                  in a wrong form) fails the window after the copy: the old
//                  servers run again on the original database, the copy is gone,
//                  the old release image starts on it again, and the retry after
//                  the fix finishes
//   killed-job     the upgrade pod is killed in two phases of the window: the
//                  next instance resumes and finishes
//
// What this proves only on a real cluster, and was never run where it was
// written: the fence by RBAC, the database copy and the swap on a real server,
// the hook order of Helm, the sidecar, and the old release's own images. The
// pure parts are in guid-upgrade-lib.mjs and tested there.
//
// The images. The workflow has pulled or built THIS commit's five images and
// tagged them `ghcr.io/elitea-ng/<name>:kind-guid`. This script pulls the
// release's published images and tags them `:kind`, which is the tag the old
// release's own deploy/kind/values-kind.yaml and kind-stack.sh expect.

import { mkdirSync, readFileSync, writeFileSync, existsSync } from "node:fs";
import { join, resolve } from "node:path";

import { checkHiddenProject } from "./guid-hidden-project.mjs";
import { checkKindsAfter, reportSeed, seedOldRelease } from "./guid-upgrade-kinds.mjs";

import {
  CASES,
  KIND_IMAGE_TAGS,
  RELEASES,
  Report,
  WINDOW_STEPS,
  background,
  chooseChart,
  gitTag,
  imageTag,
  inOrder,
  killPlan,
  logHas,
  must,
  parseArgs,
  parseJsonLog,
  parseWindowTable,
  windowTableProblems,
  podExitCode,
  randomGuid,
  redact,
  retagValues,
  retry,
  sameAnswer,
  sh,
  sleep,
  stepsStarted,
  stream,
  waitUntil,
} from "./guid-upgrade-lib.mjs";

const args = parseArgs(process.argv.slice(2));
const FROM = args.from ?? "8.1.0";
const CASE = args.case ?? "upgrade";
if (!(FROM in RELEASES)) throw new Error(`--from ${FROM} is not a release the matrix knows (${Object.keys(RELEASES).join(", ")})`);
if (!CASES.includes(CASE)) throw new Error(`--case ${CASE} is not one of ${CASES.join(", ")}`);

const REPO = resolve(new URL("../../", import.meta.url).pathname);
const OUT = resolve(process.env.GUID_UPGRADE_OUT ?? join(process.env.RUNNER_TEMP ?? "/tmp", `guid-upgrade-kind-${FROM}-${CASE}`));
const LOGS = join(OUT, "logs");
const OLD_DIR = join(OUT, "old-tree");
const CLUSTER = process.env.KIND_CLUSTER ?? "elitea-kind";
const NS = "elitea";
const RELEASE = "elitea";
const CTX = `kind-${CLUSTER}`;
const NEW_TAG = process.env.GUID_UPGRADE_NEW_TAG ?? "kind-guid";
// What the documented command carries: a value that fits the window of a seeded
// kind database with room to spare. The log of A2 prints the real estimate.
const TIMEOUT = process.env.GUID_UPGRADE_HELM_TIMEOUT ?? "75m";
const IMAGES = ["elitea-main", "elitea-subapp-host", "elitea-deepwiki-engine-native", "elitea-inventory-engine", "elitea-vector"];
const REGISTRY = "ghcr.io/elitea-ng";
// The fixtures of deploy/kind/seed.sql and kind-stack.sh. They are public test
// values of a throw-away cluster, not secrets.
const PAT_UUID = "4b1d0000-0000-4000-8000-00000000d0c5";
const PAT_SECRET = "kind-verify-fixture-secret-00001";
const PROJECT = 1;
const BUCKET = "wiki-artifacts";
const WIKI_ID = "acme--e2e-generated--main";

mkdirSync(LOGS, { recursive: true });

const kc = (a, o) => sh("kubectl", ["--context", CTX, ...a], o);
const kn = (a, o) => kc(["-n", NS, ...a], o);

/* ── the database ──────────────────────────────────────────────────────── */

let postgresPod = "";
function sql(db, text) {
  postgresPod ||= must("kubectl", ["--context", CTX, "-n", NS, "get", "pod", "-l", "app=postgres", "-o", "jsonpath={.items[0].metadata.name}"]).trim();
  const r = kn(["exec", "-i", postgresPod, "--", "psql", "-v", "ON_ERROR_STOP=1", "-U", "elitea", "-d", db, "-tA"], { input: text });
  if (r.code !== 0) throw new Error(`psql in ${db} ended with ${r.code}: ${redact(r.err).slice(-400)}`);
  return r.out.trim();
}

/** What the seed of every kind wrote in the old release (seedOldRelease); null until the leg has seeded. */
let kindSeed = null;

/** What the original database looks like, so that a return can be compared with it. */
function signature() {
  return {
    databases: sql("postgres", "SELECT datname || ':' || datallowconn FROM pg_database WHERE NOT datistemplate ORDER BY 1").split("\n"),
    projects: sql("elitea", "SELECT count(*) FROM centry.project"),
    schemas: sql("elitea", "SELECT string_agg(nspname, ',' ORDER BY nspname) FROM pg_namespace WHERE nspname ~ '^p_'"),
    tables: sql("elitea", "SELECT count(*) FROM information_schema.tables WHERE table_schema NOT IN ('pg_catalog', 'information_schema')"),
    tools: sql("elitea", "SELECT count(*) FROM p_1.elitea_tools"),
  };
}

/* ── the cluster ───────────────────────────────────────────────────────── */

function deployments() {
  const r = kn(["get", "deploy", "-l", `app.kubernetes.io/instance=${RELEASE}`, "-o", "json"]);
  const out = {};
  for (const d of JSON.parse(r.out || '{"items":[]}').items) out[d.metadata.name] = { replicas: d.spec.replicas ?? null, ready: d.status?.readyReplicas ?? 0 };
  return out;
}

/** The KEDA objects of the release that still hold the pause the fence put on (none when the CRD is absent or no object exists). */
function pausedScaledObjects() {
  const r = kn(["get", "scaledobjects.keda.sh", "-l", `app.kubernetes.io/instance=${RELEASE}`, "-o", "json"]);
  return JSON.parse(r.out || '{"items":[]}').items
    .filter((o) => Object.hasOwn(o.metadata?.annotations ?? {}, "autoscaling.keda.sh/paused-replicas"))
    .map((o) => o.metadata.name);
}

/**
 * The pods that should serve and do not. A pod of a Job that has not failed is
 * left out: it is never "ready" for long, and the watchdog CronJob starts one
 * every five minutes, so a single look can meet it in its first second.
 */
function notReadyPods() {
  const r = kn(["get", "pods", "-o", "json"]);
  return JSON.parse(r.out || '{"items":[]}').items
    .filter((p) => p.status?.phase !== "Succeeded")
    .filter((p) => p.status?.phase === "Failed" || !(p.metadata.ownerReferences ?? []).some((o) => o.kind === "Job"))
    .filter((p) => !(p.status?.conditions ?? []).some((c) => c.type === "Ready" && c.status === "True"))
    .map((p) => p.metadata.name);
}

/** Follows the pods of the upgrade (every component) into files, so that a pod Helm deletes still has its log. */
function startCollector() {
  const files = new Map(); // pod -> {component, file, created}
  const followers = [];
  let stopped = false;
  const loop = (async () => {
    while (!stopped) {
      const r = kn(["get", "pods", "-l", "app.kubernetes.io/name=elitea-upgrade", "-o", "json"], { quiet: true });
      try {
        for (const p of JSON.parse(r.out || '{"items":[]}').items) {
          const name = p.metadata.name;
          if (files.has(name) || !["Running", "Succeeded", "Failed"].includes(p.status?.phase)) continue;
          const component = p.metadata.labels?.["app.kubernetes.io/component"] ?? "upgrade";
          const file = join(LOGS, `${component}-${name}.log`);
          files.set(name, { component, file, created: p.metadata.creationTimestamp });
          followers.push(background("kubectl", ["--context", CTX, "-n", NS, "logs", "-f", "-c", "elitea-upgrade", name], file).done);
        }
      } catch {
        // the API answered nothing usable: the next round tries again
      }
      await sleep(1500);
    }
  })();
  const readAll = (component) =>
    [...files.values()]
      .filter((f) => f.component === component)
      .sort((a, b) => String(a.created).localeCompare(String(b.created)))
      .map((f) => (existsSync(f.file) ? readFileSync(f.file, "utf8") : ""))
      .join("\n");
  return {
    files,
    readAll,
    /** The log of the newest pod of a component. */
    last: (component) => {
      const all = [...files.values()].filter((f) => f.component === component).sort((a, b) => String(a.created).localeCompare(String(b.created)));
      const f = all[all.length - 1];
      return f && existsSync(f.file) ? readFileSync(f.file, "utf8") : "";
    },
    /** The log of one pod, by name. */
    read: (name) => (files.get(name) && existsSync(files.get(name).file) ? readFileSync(files.get(name).file, "utf8") : ""),
    async finish() {
      stopped = true;
      await loop;
      await Promise.race([Promise.allSettled(followers), sleep(20_000)]);
    },
  };
}

/** The newest pod of a component that has not ended, or null. */
function livePod(component) {
  const r = kn(["get", "pods", "-l", `app.kubernetes.io/name=elitea-upgrade,app.kubernetes.io/component=${component}`, "-o", "json"], { quiet: true });
  const pods = JSON.parse(r.out || '{"items":[]}').items.filter((p) => !p.metadata.deletionTimestamp && !["Succeeded", "Failed"].includes(p.status?.phase));
  pods.sort((a, b) => String(b.metadata.creationTimestamp).localeCompare(String(a.metadata.creationTimestamp)));
  return pods[0] ?? null;
}

/* ── the API ───────────────────────────────────────────────────────────── */

let minted = "";

/** The token as it was given out before the upgrade. Its text holds the old number, and it must keep working. */
function mintToken() {
  if (minted) return minted;
  // Before 8.0.0 the kind stack seeds this token in the legacy format, with no secret hash. The hash that 8.0.0 seeds
  // makes it an elitea_pat_ token, which every release since migration 0369 accepts.
  sql("elitea", `UPDATE public.auth_core__token SET secret_hash = sha256('${PAT_SECRET}'::bytea) WHERE uuid = '${PAT_UUID}' AND secret_hash IS NULL`);
  const id = sql("elitea", `SELECT id FROM public.auth_core__token WHERE uuid = '${PAT_UUID}' AND secret_hash IS NOT NULL`);
  if (!id) throw new Error("the seeded token row is missing");
  minted = `elitea_pat_${id}_${Buffer.from(PAT_SECRET).toString("base64url")}`;
  return minted;
}

async function withApi(fn) {
  const port = 18080;
  const pf = background("kubectl", ["--context", CTX, "-n", NS, "port-forward", "svc/elitea-main", `${port}:8080`], join(LOGS, "port-forward.log"));
  try {
    await waitUntil(async () => (await fetch(`http://127.0.0.1:${port}/healthz`).catch(() => null))?.ok, { timeoutMs: 60_000, everyMs: 500, what: "the port-forward to elitea-main" });
    const token = mintToken();
    const api = async (path, init = {}) => {
      const res = await fetch(`http://127.0.0.1:${port}${path}`, { ...init, headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json", ...(init.headers ?? {}) } });
      return { status: res.status, body: await res.text() };
    };
    return await fn(api);
  } finally {
    pf.child.kill();
  }
}

/** A DeepWiki fixture generation: it writes pages into the bucket of project 1, under the old names. */
async function seedGeneration() {
  await withApi(async (api) => {
    const invoke = await retry(
      async () => {
        const r = await api(`/api/v2/deepwiki/tools/${PROJECT}/wikis/generate_wiki/invoke`, {
          method: "POST",
          body: JSON.stringify({
            configuration: { parameters: { repository: "acme/e2e-generated", branch: "main", llm_model: "gpt-4o-mini", code_toolkit: 9010 } },
            parameters: { query: "GO", planner_type: "cluster", exclude_tests: true },
          }),
        });
        if (![200, 202].includes(r.status)) throw new Error(`invoke answered ${r.status}`);
        return JSON.parse(r.body);
      },
      { tries: 4, delayMs: 10_000 },
    );
    const id = invoke.invocation_id;
    if (!id) throw new Error("the invoke answered with no invocation_id");
    await waitUntil(
      async () => {
        const r = await api(`/api/v2/deepwiki/invocations/${PROJECT}/wikis/generate_wiki/${id}`);
        const status = JSON.parse(r.body || "{}").status;
        if (["Failed", "Stopped", "Error"].includes(status)) throw new Error(`the generation settled as ${status}`);
        return status === "Completed";
      },
      { timeoutMs: 240_000, everyMs: 2_000, what: "the seeded generation to complete" },
    );
  });
}

async function wikiKeys(project) {
  return withApi(async (api) => {
    const r = await api(`/api/v2/artifacts/objects/${project}/${BUCKET}?prefix=${encodeURIComponent(`${WIKI_ID}/`)}&limit=200`);
    let keys = [];
    try {
      const b = JSON.parse(r.body);
      keys = (b.items ?? b.objects ?? []).map((o) => o.key ?? "");
    } catch {
      // not JSON: no keys
    }
    return { status: r.status, keys, body: r.body };
  });
}

/* ── the bucket ────────────────────────────────────────────────────────── */

function listBucket() {
  kn(["delete", "job", "guid-upgrade-ls", "--ignore-not-found"]);
  const made = must("kubectl", [
    "--context", CTX, "-n", NS, "create", "job", "guid-upgrade-ls", "--image=rustfs/rc:latest", "--dry-run=client", "-o", "json", "--",
    "sh", "-c", "rc alias set rustfs http://rustfs:9000 elitea elitea-dev-secret >/dev/null && rc ls --recursive rustfs/elitea-artifacts",
  ]);
  const job = JSON.parse(made);
  job.spec.template.spec.containers[0].imagePullPolicy = "IfNotPresent";
  job.spec.backoffLimit = 2;
  must("kubectl", ["--context", CTX, "-n", NS, "apply", "-f", "-"], { input: JSON.stringify(job) });
  must("kubectl", ["--context", CTX, "-n", NS, "wait", "--for=condition=complete", "--timeout=180s", "job/guid-upgrade-ls"]);
  return kn(["logs", "job/guid-upgrade-ls"]).out;
}

/* ── the old release ───────────────────────────────────────────────────── */

function fetchOldTree() {
  const tag = gitTag(FROM);
  must("git", ["fetch", "--no-tags", "--depth=1", "origin", `refs/tags/${tag}:refs/tags/${tag}`], { cwd: REPO });
  mkdirSync(OLD_DIR, { recursive: true });
  // git archive writes a tar to stdout, so it goes through a shell pipe.
  const piped = sh("sh", ["-c", `git archive ${JSON.stringify(tag)} | tar -x -C ${JSON.stringify(OLD_DIR)}`], { cwd: REPO });
  if (piped.code !== 0) throw new Error(`could not unpack ${tag}: ${piped.err.slice(-300)}`);
}

async function pullOldImages() {
  for (const name of IMAGES) {
    const remote = `${REGISTRY}/${name}:${imageTag(FROM)}`;
    await retry(() => must("docker", ["pull", "-q", remote]), { tries: 4, delayMs: 10_000 });
    must("docker", ["tag", remote, `${REGISTRY}/${name}:kind`]);
  }
}

/** The five images of this commit are in the engine under :kind-guid; load them into the node beside the old ones. */
function loadNewImages() {
  for (const name of IMAGES) {
    const image = `${REGISTRY}/${name}:${NEW_TAG}`;
    if (sh("docker", ["image", "inspect", image], { quiet: true }).code !== 0) throw new Error(`${image} is not in the engine: the workflow tags this commit's images ${NEW_TAG} before this script runs`);
    const loaded = sh("kind", ["load", "docker-image", image, "--name", CLUSTER]);
    if (loaded.code !== 0) {
      // The single-platform fallback of deploy/kind/kind-stack.sh.
      const archive = join(OUT, `${name}.tar`);
      must("docker", ["save", "-o", archive, image]);
      must("sh", ["-c", `docker exec --privileged -i ${CLUSTER}-control-plane ctr --namespace=k8s.io images import --digests --snapshotter=overlayfs - < ${JSON.stringify(archive)}`]);
    }
  }
}

function writeNewValues() {
  const text = readFileSync(join(REPO, "deploy/kind/values-kind.yaml"), "utf8");
  const file = join(OUT, "values-kind-guid.yaml");
  writeFileSync(file, retagValues(text, NEW_TAG, KIND_IMAGE_TAGS));
  return file;
}

/* ── the upgrade ───────────────────────────────────────────────────────── */

let chartDir = "deploy/helm/elitea"; // chooseChart() may replace it by the packed copy

function helmUpgrade(values, extra, logName) {
  return background(
    "helm",
    ["--kube-context", CTX, "upgrade", RELEASE, chartDir, "-n", NS, "-f", values, "--timeout", TIMEOUT, ...extra],
    join(LOGS, `helm-${logName}.log`),
    { cwd: REPO },
  );
}

/** What the converted state must look like. */
async function assertConverted(report, collector, label, before, { onlyLast = false } = {}) {
  // After a failed attempt the earlier pods' logs hold its error lines; the new run is the newest pod's.
  const pre = onlyLast ? collector.last("upgrade") : collector.readAll("upgrade");
  const open = collector.readAll("upgrade-open");
  const preLines = parseJsonLog(pre);
  const openLines = parseJsonLog(open);
  const startLines = parseJsonLog(collector.readAll("upgrade-start"));
  const at = (name) => `${label}: ${name}`;

  report.check(at("the steps of the window ran in order"), inOrder(stepsStarted(preLines), WINDOW_STEPS), `saw ${stepsStarted(preLines).join(", ") || "none"}`);
  report.check(at("the estimate was logged with the --timeout that fits"), preLines.some((l) => l.msg === "estimate of the window" && l.helm_timeout), "");
  report.check(at("the pre step finished by itself"), logHas(preLines, "the pre step is finished: the names are swapped"), "");
  report.check(at("the stored files were given their GUID names"), logHas(preLines, "stored objects: every object has its name with the project GUID"), "");
  report.check(at("the object pass ended"), logHas(preLines, "guid copies: pass ended"), "");
  report.check(at("the vector keys were stamped"), logHas(preLines, "vector guids: pass ended"), "");
  // A pod that is killed in time to say so logs its stop as an error; the next instance resumes.
  const errors = preLines.filter((l) => l.level === "ERROR" && !String(l.err ?? "").includes("stopped by a signal"));
  report.check(at("no line of the pre step is an error"), errors.length === 0, errors.map((l) => l.msg).slice(0, 3).join("; "));
  // The servers start in the order of the sync (issue 4982): wave 0 brings up the servers of that wave
  // and the open step ends the run. The wave of the worker follows when the release has a worker.
  const startedWaves = startLines.filter((l) => l.msg === "start step").map((l) => l.wave);
  report.check(at("the start step of wave 0 ran and its servers were ready"),
    startedWaves.includes(0) && logHas(startLines, "the servers of this wave are ready"), `waves seen: ${startedWaves.join(", ") || "none"}`);
  report.check(at("the start steps ran in order"), startedWaves.every((w, i) => i === 0 || startedWaves[i - 1] <= w), startedWaves.join(", "));
  report.check(at("the open step ended with the platform open"), logHas(openLines, "the platform is open on the converted database"), "");
  const table = parseWindowTable(open);
  const problems = windowTableProblems(table.rows, { kills: CASE === "killed-job" });
  report.check(at("the window table has a row for every step and each is ok"), table.rows.length >= 12 && problems.length === 0, `${table.rows.length} rows; not ok: ${problems.map((r) => `${r.label} ${r.outcome}`).join(", ") || "none"}`);
  report.check(at("the window table has its totals"), Boolean(table.totals["steps of the window together"]), "");
  if (table.rows.length) console.log(`window of ${label}:\n${table.rows.map((r) => `  ${r.label.padEnd(34)} ${r.time.padStart(10)} ${r.share.padStart(5)}`).join("\n")}`);

  const dbs = sql("postgres", "SELECT datname || ':' || datallowconn FROM pg_database WHERE NOT datistemplate ORDER BY 1").split("\n");
  report.check(at("the new database is open and the old one is kept and closed"), dbs.includes("elitea:true") && dbs.includes("elitea_pre_guid:false"), dbs.join(" "));
  report.check(at("no copy is left under its working name"), !dbs.some((d) => d.startsWith("elitea_guid_new")), "");
  report.check(at("the state database exists"), dbs.some((d) => d.startsWith("elitea_upgrade_elitea:")), "");

  const numbered = sql("elitea", "SELECT count(*) FROM pg_namespace WHERE nspname ~ '^p_[0-9]+$'");
  const guided = sql("elitea", "SELECT count(*) FROM pg_namespace WHERE nspname ~ '^p_[0-9a-f]{32}$'");
  report.check(at("no project schema is named by a number, and one is named by a GUID"), numbered === "0" && Number(guided) >= 1, `numbered ${numbered}, GUID ${guided}`);
  const rows = Number(sql("elitea", "SELECT count(*) FROM elitea_audit.guid_number_map"));
  report.check(at("the mapping table holds the old numbers"), rows > 0, `${rows} rows`);
  const guid = sql("elitea", `SELECT guid::text FROM elitea_audit.guid_number_map WHERE kind = 'project' AND old_number = ${PROJECT} LIMIT 1`);
  report.check(at("project 1 has its GUID in the mapping"), /^[0-9a-f-]{36}$/.test(guid), guid);

  await waitUntil(() => notReadyPods().length === 0, { timeoutMs: 600_000, everyMs: 5_000, what: "every pod to be ready" }).then(
    () => report.pass(at("every pod is ready")),
    (e) => report.fail(at("every pod is ready"), `${e.message}; not ready: ${notReadyPods().join(", ")}`),
  );
  const paused = pausedScaledObjects();
  report.check(at("the KEDA objects are put back: none is still paused"), paused.length === 0, paused.join(", "));
  const d = deployments();
  const down = Object.entries(d).filter(([, v]) => v.replicas === 0).map(([k]) => k);
  report.check(at("no Deployment of the release is left at zero replicas"), down.length === 0, down.join(", "));

  // The first start of the new release makes the hidden project of the admin assistant: exactly one
  // project and one schema more than before (when the leg read them), the marker ready, and every old
  // project still there by its GUID. Waited for before the kinds are counted.
  await checkHiddenProject(sql, report, {
    before: before ? { projects: Number(before.projects), schemas: before.schemas.split(",").length } : null,
    label, wait: (fn) => waitUntil(fn, { timeoutMs: 300_000, everyMs: 5_000, what: "the hidden project to be ready" }),
  });

  // Every kind of object that the old release could hold: its rows, uuid ids, seq and the mapping table.
  if (kindSeed) checkKindsAfter(sql, kindSeed, report, { label });

  const bucket = listBucket();
  const compact = guid.replace(/-/g, "");
  const named = bucket.split("\n").filter((l) => l.includes(guid) || (compact && l.includes(compact)));
  report.check(at("stored files are reachable by the GUID of their project"), named.length > 0, `${named.length} objects`);

  return guid;
}

async function assertContract(report, guid, label, seededKeys) {
  const byGuid = await wikiKeys(guid);
  report.check(`${label}: the objects of project 1 are listed by its GUID`, byGuid.status === 200 && byGuid.keys.length >= seededKeys.length, `${byGuid.status}, ${byGuid.keys.length} keys, ${seededKeys.length} before the upgrade`);
  const byNumber = await wikiKeys(PROJECT);
  const unknown = await wikiKeys(randomGuid());
  report.check(`${label}: an old number gets the answer of a GUID that does not exist`, sameAnswer({ status: byNumber.status, body: byNumber.body }, { status: unknown.status, body: unknown.body }), `${byNumber.status} against ${unknown.status}`);
  await withApi(async (api) => {
    const old = await api(`/api/v2/pipeline_trigger/${PROJECT}/does-not-exist`, { method: "POST", body: "{}" });
    const unknown = await api(`/api/v2/pipeline_trigger/${randomGuid()}/does-not-exist`, { method: "POST", body: "{}" });
    report.check(`${label}: the old trigger address gets the answer of an unknown one`, old.status === 401 && sameAnswer(old, unknown), `${old.status} ${old.body} against ${unknown.status} ${unknown.body}`);
  });
}

/** After a return: the original database and the old servers are as they were. */
async function assertReturned(report, collector, before, sigBefore, label, why = /does not open/) {
  const sigAfter = signature();
  report.check(`${label}: the original database is unchanged`, JSON.stringify(sigAfter) === JSON.stringify({ ...sigBefore, databases: sigAfter.databases }), `before ${JSON.stringify(sigBefore).slice(0, 120)}`);
  const wanted = sigBefore.databases.filter((d) => !d.startsWith("elitea_upgrade_"));
  const got = sigAfter.databases.filter((d) => !d.startsWith("elitea_upgrade_"));
  report.check(`${label}: the same databases, all open, and no copy is left`, JSON.stringify(got) === JSON.stringify(wanted), `now ${got.join(" ")}`);

  await waitUntil(
    () => Object.entries(before).every(([name, v]) => (v.replicas ?? 1) === 0 || (deployments()[name]?.replicas ?? 1) === v.replicas),
    { timeoutMs: 300_000, everyMs: 5_000, what: "the replica counts to come back" },
  ).then(
    () => report.pass(`${label}: every Deployment has its old number of replicas again`),
    (e) => report.fail(`${label}: every Deployment has its old number of replicas again`, e.message),
  );
  await waitUntil(() => notReadyPods().filter((p) => !p.includes("upgrade")).length === 0, { timeoutMs: 600_000, everyMs: 5_000, what: "the old servers to be ready" }).then(
    () => report.pass(`${label}: the old servers are ready`),
    (e) => report.fail(`${label}: the old servers are ready`, e.message),
  );

  const failed = livePod("upgrade") ?? null;
  const pods = JSON.parse(kn(["get", "pods", "-l", "app.kubernetes.io/name=elitea-upgrade,app.kubernetes.io/component=upgrade", "-o", "json"]).out || '{"items":[]}').items;
  const codes = pods.map((p) => podExitCode(p)).filter((c) => c !== null);
  report.check(`${label}: the upgrade job refused or returned (exit 3 or 6)`, codes.some((c) => c === 3 || c === 6), `exit codes ${codes.join(", ") || "none"}${failed ? " (a pod is still live)" : ""}`);
  const lines = parseJsonLog(collector.readAll("upgrade"));
  report.check(`${label}: the log says why`, lines.some((l) => why.test(`${l.msg} ${l.err ?? ""}`)), "");

  // The old release image must start on the original: this is what catches a migration that reached it.
  kn(["rollout", "restart", "deploy/elitea-main"]);
  const rolled = sh("kubectl", ["--context", CTX, "-n", NS, "rollout", "status", "deploy/elitea-main", "--timeout=600s"]);
  report.check(`${label}: the old release image starts again on the original database`, rolled.code === 0, redact(rolled.err || rolled.out).slice(-200));
  const keys = await wikiKeys(PROJECT).catch((e) => ({ status: 0, keys: [], body: String(e) }));
  report.check(`${label}: the old API still lists the files of project 1 by its number`, keys.status === 200 && keys.keys.length > 0, `${keys.status}, ${keys.keys.length} keys`);
}

/* ── the cases ─────────────────────────────────────────────────────────── */

async function runUpgrade(report, collector, values, sigBefore) {
  const seeded = await wikiKeys(PROJECT);
  report.check("seed: the old release holds files of project 1", seeded.keys.length > 0, `${seeded.keys.length} keys`);
  const helm = helmUpgrade(values, [], "upgrade");
  const code = await helm.done;
  report.check("helm upgrade ended with 0", code === 0, `exit ${code}; see helm-upgrade.log`);
  const guid = await assertConverted(report, collector, "upgrade", sigBefore);
  await assertContract(report, guid, "upgrade", seeded.keys);

  // The steady state: a converted deployment takes the next upgrade in seconds, with no window and no right.
  const startsBefore = parseJsonLog(collector.readAll("upgrade")).filter((l) => l.msg === "step starts").length;
  const again = helmUpgrade(values, [], "second");
  const second = await again.done;
  report.check("a second helm upgrade ended with 0", second === 0, `exit ${second}`);
  const secondLog = parseJsonLog(collector.readAll("upgrade"));
  report.check("the second upgrade found the database converted and fenced nothing", logHas(secondLog, "the database is converted already") && secondLog.filter((l) => l.msg === "step starts").length === startsBefore, "");
  const pods = notReadyPods();
  report.check("the platform kept running through the second upgrade", pods.length === 0, pods.join(", "));
}

// Fault one: a sealed secret that does not open. Step A1 reads it in the running
// database and refuses BEFORE anything is stopped (exit 3).
const BROKEN_ROW = "ci-guid-upgrade-secret-that-does-not-open--0001".slice(0, 43);
function breakASecret() {
  sql(
    "elitea",
    `INSERT INTO elitea_auth.mcp_oauth_clients (id, project_id, actor_id, client_id, token_endpoint, encrypted_credentials)
     VALUES ('${BROKEN_ROW}', 1, 1, 'ci', 'https://idp.invalid/token', decode(repeat('00', 40), 'hex'))`,
  );
}
function mendTheSecret() {
  sql("elitea", `DELETE FROM elitea_auth.mcp_oauth_clients WHERE id = '${BROKEN_ROW}'`);
}

// Fault two: what the live check cannot know. A table that migration 0408 of the
// copy must create exists in the original in a wrong form (no column the
// migration's index names), so the migration of the copy fails INSIDE the window,
// after the platform is fenced and the copy exists. It is an ordinary failure of
// the work step: nothing in the product is switched for it.
function breakAMigration() {
  sql("elitea", "CREATE SCHEMA IF NOT EXISTS elitea_storage; CREATE TABLE IF NOT EXISTS elitea_storage.guid_copies (wrong_form integer)");
}
function mendTheMigration() {
  sql("elitea", "DROP TABLE IF EXISTS elitea_storage.guid_copies");
}

/** Samples the replica counts every few seconds until stop(); returns the samples that differ from before. */
function watchReplicas(before) {
  const differing = [];
  let running = true;
  const loop = (async () => {
    while (running) {
      try {
        const now = deployments();
        for (const [name, v] of Object.entries(before)) {
          if ((now[name]?.replicas ?? 1) !== (v.replicas ?? 1)) differing.push(`${name}: ${now[name]?.replicas} instead of ${v.replicas}`);
        }
      } catch { /* a read that fails says nothing */ }
      await sleep(3000);
    }
  })();
  return async () => {
    running = false;
    await loop;
    return differing;
  };
}

async function runFailingCheck(report, collector, values, before) {
  // a) A broken stored secret: refused before the stop.
  breakASecret();
  const sigBroken = signature();
  const stopWatching = watchReplicas(before);
  const first = helmUpgrade(values, [], "refused");
  const code = await first.done;
  report.check("helm upgrade failed, as the refusal must make it", code !== 0, `exit ${code}`);
  await sleep(5000);
  const differing = await stopWatching();
  const refusedLog = parseJsonLog(collector.readAll("upgrade"));
  const pods = JSON.parse(kn(["get", "pods", "-l", "app.kubernetes.io/name=elitea-upgrade,app.kubernetes.io/component=upgrade", "-o", "json"]).out || '{"items":[]}').items;
  report.check("refused: the upgrade job ended with exit 3", pods.map((p) => podExitCode(p)).includes(3), `exit codes ${pods.map((p) => podExitCode(p)).join(", ")}`);
  report.check("refused: the log names the table and the row, never a value", refusedLog.some((l) => /mcp_oauth_clients/.test(`${l.msg} ${l.err ?? ""}`) && new RegExp(BROKEN_ROW).test(`${l.msg} ${l.err ?? ""}`)), "");
  report.check("refused: the platform was never put in maintenance", !logHas(refusedLog, "maintenance is on"), "");
  report.check(
    "refused: nothing was fenced and no copy was made",
    !logHas(refusedLog, "the copy is complete") && !refusedLog.some((l) => l.msg === "step starts" && ["maintenance", "fence-1", "settle", "fence-2", "copy", "work"].includes(l.step)),
    "",
  );
  report.check("refused: the replicas never changed", differing.length === 0, differing.slice(0, 3).join("; "));
  const afterRefusal = signature();
  report.check("refused: the original database is unchanged and no copy exists", JSON.stringify(afterRefusal) === JSON.stringify({ ...sigBroken, databases: afterRefusal.databases }) && !afterRefusal.databases.some((d) => d.startsWith("elitea_v2_guid_new") || d.startsWith("elitea_guid_new")), "");
  const api = await wikiKeys(PROJECT).catch((e) => ({ status: 0, keys: [], body: String(e) }));
  report.check("refused: the old API answered all the time and lists the files of project 1", api.status === 200 && api.keys.length > 0, `${api.status}, ${api.keys.length} keys`);

  // b) The secret is mended; a fault that only the copy shows fails the window.
  mendTheSecret();
  breakAMigration();
  const sigWrong = signature();
  const second = helmUpgrade(values, [], "failing");
  const secondCode = await second.done;
  report.check("helm upgrade failed, as the failing work step must make it", secondCode !== 0, `exit ${secondCode}`);
  await sleep(5000);
  const lines = parseJsonLog(collector.readAll("upgrade"));
  report.check("the window was entered: the platform was fenced and a copy was made", logHas(lines, "the copy is complete"), "");
  report.check("the upgrade went back by itself", logHas(lines, "the platform is back in the old state"), "");
  await assertReturned(report, collector, before, sigWrong, "failing work step", /guid_copies|migration/);

  // c) The fix: the table is removed. The same command finishes.
  mendTheMigration();
  const retryRun = helmUpgrade(values, [], "retry");
  const retryCode = await retryRun.done;
  report.check("the retry after the fix ended with 0", retryCode === 0, `exit ${retryCode}`);
  const guid = await assertConverted(report, collector, "retry", null, { onlyLast: true });
  await assertContract(report, guid, "retry", ["seeded"]);
}

async function runKilled(report, collector, values, sigBefore) {
  const plan = killPlan("killed-job");
  // backoffLimit 1 is the chart default and allows one kill; two kills need more.
  const helm = helmUpgrade(values, ["--set", "main.migrations.backoffLimit=5"], "killed");
  let killed = 0;
  let last = "";
  for (const [i, k] of plan.entries()) {
    try {
      const pod = await waitUntil(
        () => {
          const p = livePod("upgrade");
          if (!p || p.metadata.name === last) return null;
          return stepsStarted(parseJsonLog(collector.read(p.metadata.name))).includes(k.at) ? p : null;
        },
        { timeoutMs: 1_800_000, everyMs: 250, what: `the upgrade pod to start the step ${k.at}` },
      );
      await sleep(k.afterMs);
      // A kill of a pod that has already ended tests nothing.
      const phase = kn(["get", "pod", pod.metadata.name, "-o", "jsonpath={.status.phase}"], { quiet: true }).out.trim();
      if (phase !== "Running") throw new Error(`${pod.metadata.name} was ${phase || "gone"} before the kill`);
      const r = kn(["delete", "pod", pod.metadata.name, "--grace-period=0", "--force"]);
      last = pod.metadata.name;
      if (r.code === 0) killed += 1;
      console.log(`killed ${pod.metadata.name} at ${k.at} (${i + 1} of ${plan.length})`);
    } catch (e) {
      report.fail(`the pod was killed at ${k.at}`, e.message);
    }
  }
  report.check("the upgrade pod was killed in both phases", killed === plan.length, `${killed} of ${plan.length}`);
  const code = await helm.done;
  report.check("helm upgrade ended with 0 after the kills", code === 0, `exit ${code}`);
  const names = [...collector.files.entries()].filter(([, f]) => f.component === "upgrade").map(([n]) => n);
  report.check("a new instance took over after each kill", names.length >= plan.length + 1, `${names.length} upgrade pods`);
  const lines = parseJsonLog(collector.readAll("upgrade"));
  report.check("an instance resumed the run from its record", logHas(lines, "resume a run"), "");
  report.check("the platform was never swapped back by a kill", !logHas(lines, "the platform is back in the old state"), "");
  const guid = await assertConverted(report, collector, "after kills", sigBefore);
  await assertContract(report, guid, "after kills", ["seeded"]);
}

/* ── the leg ───────────────────────────────────────────────────────────── */

async function leg(report, collector) {
  console.log(`== the old release ${FROM}`);
  fetchOldTree();
  await pullOldImages();
  const up = stream("bash", [join(OLD_DIR, "deploy/kind/kind-stack.sh"), "up"], { cwd: OLD_DIR, env: { KIND_ENGINE: "docker", KIND_CLUSTER: CLUSTER } });
  if (up !== 0) throw new Error(`the old release's kind-stack.sh up ended with ${up}`);
  await seedGeneration();
  // A row of every kind that this release can hold, in its first two project schemas (tolerant: what the release lacks is skipped and reported).
  kindSeed = seedOldRelease(sql);
  reportSeed(report, kindSeed, FROM);

  console.log("== this commit's images and chart");
  loadNewImages();
  must("bash", [join(REPO, "deploy/helm/elitea/build-deps.sh")], { quiet: true });
  chartDir = chooseChart(REPO, OUT);
  const values = writeNewValues();
  const before = deployments();
  const sigBefore = signature();
  report.check("seed: the old release runs and has its Deployments", Object.keys(before).length >= 3, Object.keys(before).join(", "));

  if (CASE === "upgrade") await runUpgrade(report, collector, values, sigBefore);
  else if (CASE === "failing-check") await runFailingCheck(report, collector, values, before);
  else await runKilled(report, collector, values, sigBefore);
}

function diagnostics() {
  const lines = [];
  for (const cmd of [["get", "pods", "-o", "wide"], ["get", "jobs"], ["get", "events", "--sort-by=.lastTimestamp"]]) lines.push(`$ kubectl ${cmd.join(" ")}`, kn(cmd, { quiet: true }).out);
  for (const p of JSON.parse(kn(["get", "pods", "-o", "json"], { quiet: true }).out || '{"items":[]}').items) {
    lines.push(`== ${p.metadata.name}`, redact(kn(["logs", "--all-containers", "--tail=80", p.metadata.name], { quiet: true }).out));
  }
  writeFileSync(join(OUT, "diagnostics.txt"), lines.join("\n"));
}

async function main() {
  const report = new Report(`kind: from ${FROM}, ${CASE}`);
  const collector = startCollector();
  try {
    await leg(report, collector);
  } catch (e) {
    report.fail("the leg ran to its end", redact(e.message));
  } finally {
    await collector.finish();
    try {
      diagnostics();
    } catch {
      // the cluster may be gone
    }
    writeFileSync(join(OUT, "report.md"), report.markdown());
    report.publish();
  }
  console.log(report.markdown());
  process.exit(report.failed.length ? 1 : 0);
}

await main();
