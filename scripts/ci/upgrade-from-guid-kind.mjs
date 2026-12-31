#!/usr/bin/env node
// One leg of the upgrade to 10.0.0 from a release that already has GUIDs, on kind (epic 4671).
//
//   node scripts/ci/upgrade-from-guid-kind.mjs --from 9.0.1
//
// It installs the OLD release with its own kind stack, makes data through the API of that release (agent, pipeline,
// chat, files, a schedule, a webhook, two personal tokens) and the rows that the rename tests need, then runs ONE
// `helm upgrade` to THIS tree's chart. The ids are GUIDs already, so the conversion must find the database converted:
// only the ordinary migrations run, nothing is fenced, copied or swapped, and the platform is not out longer than a
// rolling update. A downgrade is not supported and is not tested.
//
// The 8.x legs are scripts/ci/guid-upgrade-kind.mjs; they seed numbers and assert the conversion, and are not
// touched. The images are the release's published ones (`ghcr.io/elitea-ng/<name>:<version>`, tagged `:kind` for its
// own stack) and this commit's five, tagged `:kind-guid` by the workflow. No `latest`.
//
// What the leg could not make, and why, is named in NOT_PREPARED of upgrade-from-guid-lib.mjs and in the report.

import { renameAddressChecks, renameBefore, renameDatabaseChecks } from "./upgrade-from-guid-rename.mjs";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";

import { KIND_IMAGE_TAGS, Report, chooseChart, background, gitTag, imageTag, logHas, must, parseArgs, parseJsonLog, redact, retagValues, retry, sh, sleep, stream, waitUntil } from "./guid-upgrade-lib.mjs";
import {
  CONVERSION_DATABASES, GUID_RELEASES, HEADS_SQL, ID_TABLES_SQL, NOT_PREPARED, convertedPathProblems, headProblems, idProblems, idsSql, isGuidRelease, outages, parseHeads, parseIds, patBearer, PAT_SECRET,
  restartCounts, restartsSince, treeHeads,
} from "./upgrade-from-guid-lib.mjs";
import { COUNTS_SQL, MARKERS_SQL, accountProblems, checkHiddenProject, newAccountsSql, parseCounts, parseMarkers } from "./guid-hidden-project.mjs";
import { accepted, counts, ran, deliver, preparedCounts, seedGuidRelease, wikiKeys } from "./upgrade-from-guid-seed.mjs";

const args = parseArgs(process.argv.slice(2));
const FROM = args.from ?? "9.0.1";
if (!isGuidRelease(FROM)) throw new Error(`--from ${FROM} is not a release with GUIDs (${Object.keys(GUID_RELEASES).join(", ")}); the 8.x releases use guid-upgrade-kind.mjs`);

const REPO = resolve(new URL("../../", import.meta.url).pathname);
const OUT = resolve(process.env.GUID_UPGRADE_OUT ?? join(process.env.RUNNER_TEMP ?? "/tmp", `upgrade-from-guid-kind-${FROM}`));
const LOGS = join(OUT, "logs");
const OLD_DIR = join(OUT, "old-tree");
const CLUSTER = process.env.KIND_CLUSTER ?? "elitea-kind";
const NS = "elitea";
const RELEASE = "elitea";
const CTX = `kind-${CLUSTER}`;
const NEW_TAG = process.env.GUID_UPGRADE_NEW_TAG ?? "kind-guid";
const TIMEOUT = process.env.GUID_UPGRADE_HELM_TIMEOUT ?? "20m";
const IMAGES = ["elitea-main", "elitea-subapp-host", "elitea-deepwiki-engine-native", "elitea-inventory-engine", "elitea-vector"];
const REGISTRY = "ghcr.io/elitea-ng";
const ORIGIN = "https://elitea.kind.invalid";
const PORT = 18080;
const PAT_UUID = "4b1d0000-0000-4000-8000-00000000d0c5";
// A rolling update of one replica may drop a few seconds. Anything near a maintenance window is a failure.
const MAX_OUTAGE_MS = 90_000;
const SCHEDULE_WAIT_MS = 8 * 60_000;

mkdirSync(LOGS, { recursive: true });

const kc = (a, o) => sh("kubectl", ["--context", CTX, ...a], o);
const kn = (a, o) => kc(["-n", NS, ...a], o);

let postgresPod = "";
function sql(db, text) {
  postgresPod ||= must("kubectl", ["--context", CTX, "-n", NS, "get", "pod", "-l", "app=postgres", "-o", "jsonpath={.items[0].metadata.name}"]).trim();
  const r = kn(["exec", "-i", postgresPod, "--", "psql", "-v", "ON_ERROR_STOP=1", "-U", "elitea", "-d", db, "-tA"], { input: text });
  if (r.code !== 0) throw new Error(`psql in ${db} ended with ${r.code}: ${redact(r.err).slice(-400)}`);
  return r.out.trim();
}

const pods = () => JSON.parse(kn(["get", "pods", "-o", "json"], { quiet: true }).out || '{"items":[]}').items;
const readyPods = () => pods().filter((p) => p.status?.phase !== "Succeeded").filter((p) => (p.status?.conditions ?? []).some((c) => c.type === "Ready" && c.status === "True"));
const unreadyPods = () => pods().filter((p) => p.status?.phase !== "Succeeded").filter((p) => !(p.status?.conditions ?? []).some((c) => c.type === "Ready" && c.status === "True")).map((p) => p.metadata.name);

/** Follows the pods of the upgrade job into files, so that a pod Helm deletes still has its log. */
function startCollector() {
  const files = new Map();
  const followers = [];
  let stopped = false;
  const loop = (async () => {
    while (!stopped) {
      try {
        const r = kn(["get", "pods", "-l", "app.kubernetes.io/name=elitea-upgrade", "-o", "json"], { quiet: true });
        for (const p of JSON.parse(r.out || '{"items":[]}').items) {
          const name = p.metadata.name;
          if (files.has(name) || !["Running", "Succeeded", "Failed"].includes(p.status?.phase)) continue;
          const file = join(LOGS, `upgrade-${name}.log`);
          files.set(name, file);
          followers.push(background("kubectl", ["--context", CTX, "-n", NS, "logs", "-f", "-c", "elitea-upgrade", name], file).done);
        }
      } catch {
        // the API answered nothing usable: the next round tries again
      }
      await sleep(1500);
    }
  })();
  return {
    text: () => [...files.values()].map((f) => (existsSync(f) ? readFileSync(f, "utf8") : "")).join("\n"),
    async finish() {
      stopped = true;
      await loop;
      await Promise.race([Promise.allSettled(followers), sleep(20_000)]);
    },
  };
}

/** The API of elitea-main through a port-forward, with the bearer given. The forward lives for the length of `fn`. */
async function withApi(bearer, fn) {
  const pf = background("kubectl", ["--context", CTX, "-n", NS, "port-forward", "svc/elitea-main", `${PORT}:8080`], join(LOGS, "port-forward.log"));
  try {
    await waitUntil(async () => (await fetch(`http://127.0.0.1:${PORT}/healthz`).catch(() => null))?.ok, { timeoutMs: 60_000, everyMs: 500, what: "the port-forward to elitea-main" });
    const api = async (path, init = {}) => {
      const res = await fetch(`http://127.0.0.1:${PORT}${path}`, { ...init, headers: { Authorization: `Bearer ${bearer}`, "Content-Type": "application/json", ...(init.headers ?? {}) } });
      return { status: res.status, body: await res.text() };
    };
    return await fn(api, `http://127.0.0.1:${PORT}`);
  } finally {
    pf.child.kill();
  }
}

/**
 * Samples the health of elitea-main through the API server's service proxy, once a second. It does not hang on one pod, as a
 * port-forward would, so a rolling update shows as what it is.
 */
function startSampler() {
  const samples = [];
  let stopped = false;
  const loop = (async () => {
    while (!stopped) {
      const r = kn(["get", "--raw", `/api/v1/namespaces/${NS}/services/elitea-main:8080/proxy/healthz`], { quiet: true });
      samples.push({ at: Date.now(), ok: r.code === 0 });
      await sleep(1000);
    }
  })();
  return { samples, async stop() { stopped = true; await loop; } };
}

function fetchOldTree() {
  const tag = gitTag(FROM);
  must("git", ["fetch", "--no-tags", "--depth=1", "origin", `refs/tags/${tag}:refs/tags/${tag}`], { cwd: REPO });
  mkdirSync(OLD_DIR, { recursive: true });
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

function loadNewImages() {
  for (const name of IMAGES) {
    const image = `${REGISTRY}/${name}:${NEW_TAG}`;
    if (sh("docker", ["image", "inspect", image], { quiet: true }).code !== 0) throw new Error(`${image} is not in the engine: the workflow tags this commit's images ${NEW_TAG} before this script runs`);
    if (sh("kind", ["load", "docker-image", image, "--name", CLUSTER]).code !== 0) {
      const archive = join(OUT, `${name}.tar`);
      must("docker", ["save", "-o", archive, image]);
      must("sh", ["-c", `docker exec --privileged -i ${CLUSTER}-control-plane ctr --namespace=k8s.io images import --digests --snapshotter=overlayfs - < ${JSON.stringify(archive)}`]);
    }
  }
}

function writeNewValues() {
  const file = join(OUT, "values-kind-guid.yaml");
  writeFileSync(file, retagValues(readFileSync(join(REPO, "deploy/kind/values-kind.yaml"), "utf8"), NEW_TAG, KIND_IMAGE_TAGS));
  return file;
}

/** The public project id that the old install passed with --set-string; the values file of this tree holds "1". */
function publicProjectId() {
  const r = sh("helm", ["--kube-context", CTX, "get", "values", RELEASE, "-n", NS, "-o", "json"]);
  const id = JSON.parse(r.out || "{}")?.main?.env?.ELITEA_AI_PROJECT_ID;
  if (!id) throw new Error("the old release holds no main.env.ELITEA_AI_PROJECT_ID in its values");
  return id;
}

let chartDir = "deploy/helm/elitea"; // chooseChart() may replace it by the packed copy

function helmUpgrade(values, projectId, name) {
  return background(
    "helm",
    ["--kube-context", CTX, "upgrade", RELEASE, chartDir, "-n", NS, "-f", values, "--set-string", `main.env.ELITEA_AI_PROJECT_ID=${projectId}`, "--timeout", TIMEOUT],
    join(LOGS, `helm-${name}.log`),
    { cwd: REPO },
  );
}

function idSnapshot() {
  const tables = sql("elitea", ID_TABLES_SQL).split("\n").filter(Boolean);
  return parseIds(sql("elitea", idsSql(tables)));
}

const scheduleLastRun = async (api, seeded) => {
  const r = await api(`/api/v2/pipeline_schedules/prompt_lib/${seeded.project}/${seeded.pipeline.versionId}`);
  return { status: r.status, ...JSON.parse(r.body || "{}") };
};

async function leg(report, collector) {
  console.log(`== the old release ${FROM}`);
  fetchOldTree();
  await pullOldImages();
  const up = stream("bash", [join(OLD_DIR, "deploy/kind/kind-stack.sh"), "up"], { cwd: OLD_DIR, env: { KIND_ENGINE: "docker", KIND_CLUSTER: CLUSTER } });
  if (up !== 0) throw new Error(`the old release's kind-stack.sh up ended with ${up}`);

  // The seeded token, as the old release's own verify builds it (lookup_no, not the old number).
  const lookup = sql("elitea", `SELECT lookup_no FROM public.auth_core__token WHERE uuid = '${PAT_UUID}' AND secret_hash IS NOT NULL`);
  if (!lookup) throw new Error("the seeded token row is missing");
  const bearer = patBearer(lookup, PAT_SECRET);

  const seeded = await withApi(bearer, (api) => seedGuidRelease({ sql, api, origin: ORIGIN, report }));
  // On the old release: the webhook takes its secret, the second token works, and the schedule has fired (a schedule that never ran is
  // due on the next tick). The kind stack has no worker, so a delivery answers 503 "could not be started": the secret was accepted, nothing ran.
  const baseline = await withApi(bearer, async (api, base) => {
    const hook = await deliver(base, seeded.webhook);
    report.check(`old release: the webhook accepts its secret (${ran(hook) ? "a run started" : "503: no worker to run it"})`, accepted(hook), `${hook.status} ${hook.body.slice(0, 120)}`);
    const wrong = await deliver(base, { id: seeded.webhook.id, secret: "wrong" });
    report.check("old release: the webhook refuses a wrong secret", wrong.status === 401, `${wrong.status}`);
    const probe = await fetch(`${base}/api/v2/auth/token/`, { headers: { Authorization: `Bearer ${seeded.probeBearer}` } });
    report.check("old release: the second token, with an expiry, works", probe.status === 200, `${probe.status}`);
    const fired = await waitUntil(async () => Boolean((await scheduleLastRun(api, seeded)).last_run), { timeoutMs: 150_000, everyMs: 5_000, what: "the schedule to fire on the old release" }).then(() => true, () => false);
    const now = await scheduleLastRun(api, seeded);
    if (fired) report.pass("old release: the schedule fired once", `last_run ${now.last_run}`);
    else report.skip("the schedule fires on the old release and again on this build", `it did not fire on the old release (last_result ${now.last_result ?? "none"}): the kind stack has no worker, so there is nothing to compare`);
    return now.last_run ?? null;
  });

  const before = {
    counts: counts(sql, seeded),
    projects: parseCounts(sql("elitea", COUNTS_SQL)),
    ids: idSnapshot(),
    map: sql("elitea", "SELECT count(*) FROM elitea_audit.guid_number_map"),
    databases: sql("postgres", "SELECT datname FROM pg_database WHERE NOT datistemplate ORDER BY 1").split("\n"),
    restarts: restartCounts(pods()),
    prep: preparedCounts(sql, seeded.prep),
    rename: renameBefore(sql),
  };
  report.check("seed: no count is missing in the old release", !Object.values(before.counts).includes("missing"), JSON.stringify(before.counts));
  report.check("seed: no database of a conversion exists in the old release", !before.databases.some((d) => CONVERSION_DATABASES.test(d)), before.databases.join(" "));

  console.log("== this commit's images and chart");
  loadNewImages();
  must("bash", [join(REPO, "deploy/helm/elitea/build-deps.sh")], { quiet: true });
  chartDir = chooseChart(REPO, OUT);
  const values = writeNewValues();
  const projectId = publicProjectId();

  const sampler = startSampler();
  const startedAt = Date.now();
  const code = await helmUpgrade(values, projectId, "upgrade").done;
  await waitUntil(() => unreadyPods().length === 0, { timeoutMs: 600_000, everyMs: 5_000, what: "every pod to be ready" }).then(
    () => report.pass("every pod is ready after the upgrade"),
    (e) => report.fail("every pod is ready after the upgrade", `${e.message}; not ready: ${unreadyPods().join(", ")}`),
  );
  await sampler.stop();
  report.check("helm upgrade ended with 0", code === 0, `exit ${code} after ${Math.round((Date.now() - startedAt) / 1000)} s; see helm-upgrade.log`);

  await sleep(10_000);
  const lines = parseJsonLog(collector.text());
  const problems = convertedPathProblems(lines);
  report.check("the job found the database converted and fenced, copied and swapped nothing", problems.length === 0, problems.join("; "));
  report.check("the log has no line of the conversion window", !logHas(lines, "estimate of the window"), "");
  const out = outages(sampler.samples);
  report.check(`the platform was out at most ${MAX_OUTAGE_MS / 1000} s in all`, out.longest <= MAX_OUTAGE_MS, `${out.count} stretches, longest ${Math.round(out.longest / 1000)} s, ${sampler.samples.length} samples`);

  const dbs = sql("postgres", "SELECT datname FROM pg_database WHERE NOT datistemplate ORDER BY 1").split("\n");
  report.check("no database of a conversion was made", !dbs.some((d) => CONVERSION_DATABASES.test(d)), dbs.join(" "));
  // The first start makes the hidden project of the assistant: one project and one schema more, and its accounts.
  await checkHiddenProject(sql, report, {
    before: { projects: before.projects.projects, schemas: before.projects.guidSchemas },
    label: "upgrade", wait: (fn) => waitUntil(fn, { timeoutMs: 300_000, everyMs: 5_000, what: "the hidden project to be ready" }),
  });
  const idsAfter = idSnapshot();
  const accounts = "public.auth_core__user";
  const newAccounts = newAccountsSql(before.ids[accounts], idsAfter[accounts]);
  const accountsProblems = accountProblems(newAccounts ? sql("elitea", newAccounts) : "", parseMarkers(sql("elitea", MARKERS_SQL))[0]?.guid);
  report.check("the only new accounts are the ones of the hidden project", accountsProblems.length === 0, accountsProblems.join("; "));
  const after = counts(sql, seeded);
  // A run that the schedule starts may add a chat in between: that one may grow, nothing else may change
  // (projects and accounts are checked above).
  const { conversations: chatsAfter, projects: _projectsAfter, users: _usersAfter, ...restAfter } = after;
  const { conversations: chatsBefore, projects: _projectsBefore, users: _usersBefore, ...restBefore } = before.counts;
  report.check("the rows that a person counts are unchanged", JSON.stringify(restAfter) === JSON.stringify(restBefore) && Number(chatsAfter) >= Number(chatsBefore), `before ${JSON.stringify(before.counts)} after ${JSON.stringify(after)}`);
  const ids = idProblems(before.ids, idsAfter);
  report.check("every id of every table is unchanged", ids.lost.length === 0 && ids.ids > 0, ids.lost.length ? ids.lost.slice(0, 5).join("; ") : `${ids.tables} tables, ${ids.ids} ids`);
  report.check("the mapping table is unchanged", sql("elitea", "SELECT count(*) FROM elitea_audit.guid_number_map") === before.map, `before ${before.map}`);
  const prep = preparedCounts(sql, seeded.prep);
  report.check("the rows of the rename tests are still there", JSON.stringify(prep) === JSON.stringify(before.prep), JSON.stringify(prep.map((p) => `${p.table}:${p.count}`)));

  renameDatabaseChecks({ sql, report, before: before.rename });

  const heads = headProblems(parseHeads(sql("elitea", HEADS_SQL)), treeHeads(new URL("../../", import.meta.url)));
  report.check("the migrations are at the head of this tree", heads.length === 0, heads.join("; "));

  await withApi(bearer, async (api, base) => {
    await renameAddressChecks({ base, report, token: bearer });
    const seededToken = await api("/api/v2/auth/token/");
    report.check("the seeded token still works and lists itself", seededToken.status === 200 && seededToken.body.includes("kind-verify"), `${seededToken.status}`);
    const probe = await fetch(`${base}/api/v2/auth/token/`, { headers: { Authorization: `Bearer ${seeded.probeBearer}` } });
    report.check("the second token, with an expiry, still works", probe.status === 200, `${probe.status}`);
    const hook = await deliver(base, seeded.webhook);
    report.check(`the webhook still accepts its old secret (${ran(hook) ? "a run started" : "503: no worker to run it"})`, accepted(hook), `${hook.status} ${hook.body.slice(0, 120)}`);
    const wrong = await deliver(base, { id: seeded.webhook.id, secret: "wrong" });
    report.check("the webhook still refuses a wrong secret", wrong.status === 401, `${wrong.status}`);
    const files = await wikiKeys(api, seeded.project);
    report.check("the files are listed by the same project id", files.status === 200 && files.keys.length === seeded.files.length, `${files.keys.length} of ${seeded.files.length}`);
    const chats = await api(`/api/v2/elitea_core/conversations/prompt_lib/${seeded.project}`);
    report.check("the chat is listed", chats.status === 200 && chats.body.includes(seeded.chat), `${chats.status}`);
    const hooks = await api(`/api/v2/projects/${seeded.project}/application_versions/${seeded.agent.versionId}/inbound_webhooks`);
    report.check("the webhook is listed on its version", hooks.status === 200 && hooks.body.includes(seeded.webhook.id), `${hooks.status}`);
    const sched = await scheduleLastRun(api, seeded);
    report.check("the schedule is kept and active", sched.status === 200 && sched.configured === true && sched.active === true && sched.cron === "*/5 * * * *", JSON.stringify({ status: sched.status, cron: sched.cron, active: sched.active }));
    if (!baseline) return; // named as not run above, with its reason
    const advanced = await waitUntil(async () => {
      const now = await scheduleLastRun(api, seeded);
      return now.last_run && Date.parse(now.last_run) > Date.parse(baseline);
    }, { timeoutMs: SCHEDULE_WAIT_MS, everyMs: 10_000, what: "the schedule to fire after the upgrade" }).then(() => true, () => false);
    report.check("the schedule fires again on this build", advanced, `last_run before the upgrade ${baseline}`);
  });

  // A pod that restarts in a loop shows within a few minutes of being ready.
  await sleep(90_000);
  const restarted = restartsSince(pods(), before.restarts);
  report.check("no pod restarted since the upgrade", restarted.length === 0, restarted.map((r) => `${r.key} x${r.restarts} ${r.reason}`).join(", "));
  report.check("every pod is still ready", unreadyPods().length === 0, unreadyPods().join(", "));

  // The steady state: a second upgrade is the same again, in seconds.
  const second = await helmUpgrade(values, projectId, "second").done;
  report.check("a second helm upgrade ended with 0", second === 0, `exit ${second}`);
  report.check("the platform kept running through the second upgrade", unreadyPods().length === 0 && readyPods().length > 0, unreadyPods().join(", "));
  for (const row of NOT_PREPARED) report.skip(`${row.test}: ${row.what}`, row.why);
}

function diagnostics() {
  const lines = [];
  for (const cmd of [["get", "pods", "-o", "wide"], ["get", "jobs"], ["get", "events", "--sort-by=.lastTimestamp"]]) lines.push(`$ kubectl ${cmd.join(" ")}`, kn(cmd, { quiet: true }).out);
  for (const p of pods()) lines.push(`== ${p.metadata.name}`, redact(kn(["logs", "--all-containers", "--tail=80", p.metadata.name], { quiet: true }).out));
  writeFileSync(join(OUT, "diagnostics.txt"), lines.join("\n"));
}

async function main() {
  const report = new Report(`kind: from ${FROM}, upgrade to this build`);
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
