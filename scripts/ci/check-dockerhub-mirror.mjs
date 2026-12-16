#!/usr/bin/env node
// CI pulls nothing from Docker Hub directly (#4000).
//
// Docker Hub throttles anonymous pulls per source address, and GitHub-hosted
// runners share addresses: on 2026-12-16 every anonymous pull on them failed
// with "429 too many failed login attempts" before a line of the change under
// test ran. CI pulls docker.io images through mirror.gcr.io instead, Google's
// public pull-through cache of Docker Hub (same manifests, so a pinned digest
// is the same image). Each way CI pulls an image takes the mirror its own way,
// and this check holds every one of them (docs/contributing/ci.md#docker-hub):
//
//   1. `services:` and `container:` images, and `uses: docker://` steps, are
//      pulled before any step runs, so they NAME the mirror:
//      `mirror.gcr.io/library/postgres:18`, never `postgres:18`.
//   2. Every docker/setup-buildx-action builder gets the mirror in its
//      `buildkitd-config-inline` ([registry."docker.io"] mirrors). That covers
//      every Containerfile FROM and its `# syntax=` frontend in a buildx build,
//      which is why the Containerfiles keep their plain Docker Hub names (the
//      release builds, Dependabot and check-rust-toolchain read those).
//   3. A job that pulls through the Docker daemon — docker pull/run/build,
//      docker compose, kind, a docker/* build action, a local action or a repo
//      script that does any of these, or a COMPOSE_BIN/CONTAINER_BIN/
//      KIND_ENGINE of docker — runs ./.github/actions/dockerhub-mirror
//      (unconditionally) before its first such step. That action points the
//      daemon at the mirror, which also covers the compose files and scripts
//      CI starts.
//   4. helm/kind-action names its node image through the mirror (kind pulls
//      it through the daemon, but by a default the action hides).
//
// The eng-runner pool has no Docker daemon (check-runner-routing.mjs refuses
// docker steps on routed jobs), so rule 3 never fires there; the mirror action
// does nothing on it.
//
// Usage: node scripts/ci/check-dockerhub-mirror.mjs [repo root]

import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { loadYaml, isEntrypoint } from "./ci-compat.mjs";
import { poolEmptyImage } from "./check-runner-routing.mjs";

const SELF = fileURLToPath(import.meta.url);
const ROOT = path.resolve(path.dirname(SELF), "..", "..");

export const MIRROR = "mirror.gcr.io";
export const MIRROR_ACTION = "./.github/actions/dockerhub-mirror";
/** Below the 50 workflows, 34 daemon jobs and 8 buildx builders counted when this was written: a reader that stops seeing them fails. */
export const MINIMUM_WORKFLOWS = 40;
export const MINIMUM_DAEMON_JOBS = 20;
export const MINIMUM_BUILDX_STEPS = 8;

const DOCKER_HUB_HOSTS = new Set(["docker.io", "index.docker.io", "registry-1.docker.io"]);

/** The registry an image reference pulls from: its first path component when that names a host, else Docker Hub. */
export function registryOf(reference) {
  const ref = String(reference).trim().replace(/^docker:\/\//, "");
  const slash = ref.indexOf("/");
  if (slash < 0) return "docker.io";
  const first = ref.slice(0, slash);
  return first.includes(".") || first.includes(":") || first === "localhost" ? first : "docker.io";
}

/**
 * True for an image reference that pulls from Docker Hub without the mirror. Expressions, a reference that
 * starts with a variable and empty strings are not references; a variable later on (a tag, a digest) is.
 */
export function isBareDockerHub(reference) {
  const ref = String(reference ?? "").trim();
  if (ref === "" || ref.startsWith("$") || ref.includes("${{") || /\s/.test(ref)) return false;
  return DOCKER_HUB_HOSTS.has(registryOf(ref));
}

const POOL_EMPTY = new RegExp(`^${poolEmptyImage("\u0000").replace(/[.*+?^${}()|[\]\\]/g, "\\$&").replace("\u0000", "([^']+)")}$`);

/** The literal image a `services:`/`container:` image names: itself, or the image inside the pool-empty expression. */
export function imageLiteral(value) {
  const text = String(value ?? "").trim();
  const pool = POOL_EMPTY.exec(text);
  if (pool) return { image: pool[1] };
  if (text.includes("${{")) return { opaque: text };
  return { image: text };
}

const BUILDKIT_MIRROR = /\[registry\."docker\.io"\][^[]*?\bmirrors\s*=\s*\[[^\]]*"mirror\.gcr\.io"/;
export const BUILDKITD_CONFIG_INLINE = '[registry."docker.io"]\n  mirrors = ["mirror.gcr.io"]\n';

const stripComments = (run) => String(run ?? "").split("\n").map((l) => l.replace(/(^|\s)#.*$/, ""));

// Commands that make the Docker daemon pull. `docker login`, `docker buildx
// imagetools`, `bake --print` and friends pull nothing.
const DAEMON_RUN = [
  /(?:^|[\s;&|(`$"'])docker\s+(?:pull|run|create|build|compose|image\s+pull|container\s+(?:run|create))\b/,
  /(?:^|[\s;&|(`$"'])docker-compose\s/,
  /\bkind\s+(?:create|load)\b/,
];
// A buildx build pulls through the daemon only on the default (docker-driver)
// builder: after docker/setup-buildx-action it runs on that builder, which
// rule 2 covers.
const BUILDX_RUN = /(?:^|[\s;&|(`$"'])docker\s+buildx\s+(?:build|bake)\b(?!.*--print\b)/;
const BUILDX_USES = [/^docker\/build-push-action@/, /^docker\/bake-action@/];
// Inside a shell script: the same, and the engine variables CI sets to docker.
const DAEMON_SHELL = [...DAEMON_RUN, BUILDX_RUN, /\$\{?(?:COMPOSE_BIN|CONTAINER_BIN|ENGINE)\b/];
// Inside a node, Python or TypeScript script, whose messages quote command
// lines freely: only an argv that starts "docker", "run" (spawnSync("docker",
// ["run", ...]), ['docker', 'compose', ...]) or a container-CLI variable that
// defaults to docker (otel-collector-mtls.mjs, #4000).
const DAEMON_PROGRAM = [
  /["'`]docker["'`]\s*,\s*\[?\s*["'`](?:pull|run|create|build|compose)["'`]/,
  /\b\w*CONTAINER_(?:CLI|BIN)\b.*["'`]docker["'`]/,
];
const DAEMON_ENV = /^(?:COMPOSE_BIN|CONTAINER_BIN|KIND_ENGINE)$/;
const SCRIPT_PATH = /((?:[\w.-]+\/)*[\w.-]+\.(?:sh|bash|mjs|js|ts|py))\b/g;
// A script RUN by another (not one it merely names, as a path list or a test fixture does).
const INVOCATION = /(?:^|[;&|(]|\bthen\b|\bdo\b|\belse\b)\s*(?:(?:bash|sh|source|exec|node|python3?|tsx|\.)\s+.*?|["']?[^\s="']*)\.(?:sh|bash|mjs|js|ts|py)\b/;
// Only a shell script is followed into the scripts it runs; a node, Python or
// TypeScript script is read for its own docker use (its imports and messages
// name other files without running them).
const SHELL = /\.(?:sh|bash)$/;
// node's unit tests of CI scripts hold docker command lines as fixtures, never as commands.
const NODE_TEST = /\.test\.(?:mjs|js|ts)$/;

/** Repo scripts that pull through the daemon, themselves or through a script they run. Memoised per root. */
function scriptPulls(root, file, memo, stack = new Set()) {
  if (memo.has(file)) return memo.get(file);
  if (NODE_TEST.test(file)) return false;
  if (stack.has(file)) return false;
  stack.add(file);
  let pulls = false;
  let text = null;
  try {
    text = fs.readFileSync(path.join(root, file), "utf8");
  } catch {
    text = null;
  }
  if (text !== null) {
    const lines = stripComments(text).map((l) => (SHELL.test(file) ? l : l.replace(/^\s*\/\/.*$/, "")));
    const patterns = SHELL.test(file) ? DAEMON_SHELL : DAEMON_PROGRAM;
    pulls = lines.some((l) => patterns.some((p) => p.test(l)));
    if (!pulls && SHELL.test(file)) {
      const invoked = lines.filter((l) => INVOCATION.test(l)).join("\n");
      for (const ref of referencedScripts(root, invoked, path.dirname(file))) {
        if (scriptPulls(root, ref, memo, stack)) {
          pulls = true;
          break;
        }
      }
    }
  }
  stack.delete(file);
  memo.set(file, pulls);
  return pulls;
}

/** The repo scripts a run block or script names, as repo-relative paths that exist. */
function referencedScripts(root, text, base = ".") {
  const out = new Set();
  for (const m of String(text).matchAll(SCRIPT_PATH)) {
    for (const candidate of [m[1], path.join(base, m[1])]) {
      const rel = path.normalize(candidate);
      if (!rel.startsWith("..") && fs.existsSync(path.join(root, rel)) && fs.statSync(path.join(root, rel)).isFile()) {
        out.add(rel);
        break;
      }
    }
  }
  return [...out];
}

const usesOf = (step) => String(step?.uses ?? "").trim();
const isMirrorStep = (step) => usesOf(step).replace(/\/$/, "") === MIRROR_ACTION;
const isBuildxSetup = (step) => /^docker\/setup-buildx-action@/.test(usesOf(step));
const envPulls = (env) => Object.entries(env ?? {}).some(([k, v]) => DAEMON_ENV.test(k) && /\bdocker\b/.test(String(v)));

/**
 * Why a step pulls through the daemon, or null. `state.buildx` is whether a
 * buildx builder was set up earlier in the job; local composite actions are
 * read step by step with the same state.
 */
export function daemonReason(step, ctx, state = { buildx: false }, seen = new Set()) {
  const uses = usesOf(step);
  if (/^helm\/kind-action@/.test(uses)) return "uses helm/kind-action";
  if (!state.buildx && BUILDX_USES.some((p) => p.test(uses))) return `uses ${uses.split("@")[0]} on the default (docker-driver) builder`;
  const lines = stripComments(step?.run);
  const hit = lines.find((l) => DAEMON_RUN.some((p) => p.test(l)) || (!state.buildx && BUILDX_RUN.test(l)));
  if (hit) return `runs \`${hit.trim()}\``;
  if (envPulls(step?.env)) return "sets a docker COMPOSE_BIN/CONTAINER_BIN/KIND_ENGINE";
  const base = step?.["working-directory"] ?? ".";
  for (const script of referencedScripts(ctx.root, lines.join("\n"), base)) {
    if (scriptPulls(ctx.root, script, ctx.memo)) return `runs ${script}, which pulls through the daemon`;
  }
  if (uses.startsWith("./")) {
    const name = uses.replace(/^\.\//, "").replace(/\/$/, "");
    const action = ctx.actions[name];
    if (action?.runs?.using === "composite" && !seen.has(name)) {
      seen.add(name);
      const inner = { ...state };
      for (const s of action.runs.steps ?? []) {
        if (isMirrorStep(s)) return null;
        const why = daemonReason(s, ctx, inner, seen);
        if (why) return `uses ${uses}, which ${why}`;
        if (isBuildxSetup(s)) inner.buildx = true;
      }
    }
  }
  return null;
}

function buildxProblems(where, steps) {
  const problems = [];
  let count = 0;
  steps.forEach((step, i) => {
    if (!/^docker\/setup-buildx-action@/.test(usesOf(step))) return;
    count += 1;
    const inline = String(step.with?.["buildkitd-config-inline"] ?? "");
    if (!BUILDKIT_MIRROR.test(inline)) {
      problems.push(`${where}: step ${i + 1} (docker/setup-buildx-action) builds without the Docker Hub mirror: give it \`buildkitd-config-inline\` with ${JSON.stringify(BUILDKITD_CONFIG_INLINE)}, so its FROM and # syntax= pulls go through ${MIRROR}`);
    }
  });
  return { problems, count };
}

function imageProblems(where, label, value) {
  const { image, opaque } = imageLiteral(value);
  if (opaque) return [`${where}: ${label} image ${JSON.stringify(opaque)} is an expression this check cannot see through; name the image, or use check-runner-routing.mjs poolEmptyImage(<image>)`];
  return isBareDockerHub(image) ? [`${where}: ${label} image ${image} pulls from Docker Hub before any step runs; name it through the mirror: ${mirrored(image)}`] : [];
}

/** The mirror spelling of a Docker Hub reference: official images live under library/. */
export function mirrored(reference) {
  let ref = String(reference).trim().replace(/^docker:\/\//, "");
  const first = ref.split("/")[0];
  if (DOCKER_HUB_HOSTS.has(first)) ref = ref.slice(first.length + 1);
  return `${MIRROR}/${ref.includes("/") ? ref : `library/${ref}`}`;
}

/**
 * @param {{root: string, workflows: Record<string, any>, actions: Record<string, any>}} model
 * @returns {{errors: string[], daemonJobs: string[], buildxSteps: number}}
 */
export function check({ root, workflows, actions }) {
  const errors = [];
  const daemonJobs = [];
  let buildxSteps = 0;
  const ctx = { root, actions, memo: new Map() };

  for (const [name, action] of Object.entries(actions)) {
    const steps = action?.runs?.steps ?? [];
    const { problems, count } = buildxProblems(name, steps);
    errors.push(...problems);
    buildxSteps += count;
    steps.forEach((step, i) => {
      if (usesOf(step).startsWith("docker://")) errors.push(...imageProblems(`${name} step ${i + 1}`, "docker://", usesOf(step).slice(9)));
    });
  }

  for (const [file, workflow] of Object.entries(workflows)) {
    for (const [id, job] of Object.entries(workflow?.jobs ?? {})) {
      if (typeof job?.uses === "string") continue;
      const where = `${file} ${id}`;
      for (const [svc, spec] of Object.entries(job.services ?? {})) {
        errors.push(...imageProblems(where, `service ${svc}`, typeof spec === "string" ? spec : spec?.image));
      }
      if (job.container !== undefined) {
        errors.push(...imageProblems(where, "container", typeof job.container === "string" ? job.container : job.container?.image));
      }
      const steps = job.steps ?? [];
      const { problems, count } = buildxProblems(where, steps);
      errors.push(...problems);
      buildxSteps += count;

      steps.forEach((step, i) => {
        const uses = usesOf(step);
        if (uses.startsWith("docker://")) errors.push(...imageProblems(`${where} step ${i + 1}`, "docker://", uses.slice(9)));
        if (/^helm\/kind-action@/.test(uses) && !String(step.with?.node_image ?? "").startsWith(`${MIRROR}/`)) {
          errors.push(`${where}: step ${i + 1} (helm/kind-action) pulls kind's default node image from Docker Hub; set \`node_image: ${MIRROR}/kindest/node:<version>@sha256:<digest>\``);
        }
      });

      // A job-level docker COMPOSE_BIN/CONTAINER_BIN/KIND_ENGINE reaches every step that runs something.
      const jobPulls = envPulls(job.env);
      const reason = (s, state) =>
        daemonReason(s, ctx, state) ?? (jobPulls && !isMirrorStep(s) && (s.run !== undefined || usesOf(s).startsWith("./")) ? "runs with the job's docker COMPOSE_BIN/CONTAINER_BIN/KIND_ENGINE" : null);
      const state = { buildx: false };
      let first = -1;
      let firstWhy = null;
      for (const [i, s] of steps.entries()) {
        firstWhy = reason(s, state);
        if (firstWhy !== null) {
          first = i;
          break;
        }
        if (isBuildxSetup(s)) state.buildx = true;
      }
      if (first < 0) continue;
      daemonJobs.push(where);
      const mirrorAt = steps.findIndex(isMirrorStep);
      const why = `step ${first + 1} (${steps[first].name ?? (usesOf(steps[first]) || "unnamed")}) ${firstWhy}`;
      if (mirrorAt < 0) {
        errors.push(`${where}: ${why}, but the job never runs ${MIRROR_ACTION}; add it before that step so the Docker daemon pulls docker.io through ${MIRROR}`);
      } else if (mirrorAt > first) {
        errors.push(`${where}: ${why} before step ${mirrorAt + 1} runs ${MIRROR_ACTION}; move the mirror step up`);
      } else if (steps[mirrorAt].if !== undefined) {
        errors.push(`${where}: step ${mirrorAt + 1} (${MIRROR_ACTION}) must run unconditionally (it does nothing where there is no daemon)`);
      }
    }
  }
  return { errors, daemonJobs, buildxSteps };
}

/**
 * The eng-runner pool's own images: the pod spec the cluster pulls (no mirror of ours applies there) and the
 * runner image's FROMs. None may come from Docker Hub.
 */
export const POOL_FILES = ["deploy/ci-runners/values-eng-runner.yaml", "deploy/ci-runners/image/Containerfile"];

export function poolProblems(root, files = POOL_FILES) {
  const problems = [];
  for (const file of files) {
    let text;
    try {
      text = fs.readFileSync(path.join(root, file), "utf8");
    } catch {
      problems.push(`${file}: missing; check-dockerhub-mirror.mjs POOL_FILES names the eng-runner pool's image sources`);
      continue;
    }
    const stages = new Set(["scratch"]);
    stripComments(text).forEach((line, i) => {
      const from = /^\s*FROM\s+(?:--\S+\s+)*(\S+)(?:\s+AS\s+(\S+))?/i.exec(line);
      const m = from ?? /^\s*(?:-\s+)?image:\s*["']?([^"'\s]+)/.exec(line);
      if (from?.[2]) stages.add(from[2].toLowerCase());
      if (m && !(from && stages.has(m[1].toLowerCase())) && isBareDockerHub(m[1])) {
        problems.push(`${file}:${i + 1}: ${m[1]} comes from Docker Hub; the eng-runner pool's images come from ghcr.io or mcr.microsoft.com`);
      }
    });
  }
  return problems;
}

export function load(root = ROOT) {
  const read = (dir, filter) => (fs.existsSync(dir) ? fs.readdirSync(dir).filter(filter).sort() : []);
  const wfDir = path.join(root, ".github", "workflows");
  const workflows = {};
  for (const name of read(wfDir, (n) => /\.ya?ml$/.test(n))) {
    workflows[name] = loadYaml(fs.readFileSync(path.join(wfDir, name), "utf8")) ?? {};
  }
  const actions = {};
  const acDir = path.join(root, ".github", "actions");
  for (const name of read(acDir, () => true)) {
    for (const file of ["action.yml", "action.yaml"]) {
      const p = path.join(acDir, name, file);
      if (fs.existsSync(p)) actions[`.github/actions/${name}`] = loadYaml(fs.readFileSync(p, "utf8")) ?? {};
    }
  }
  return { root, workflows, actions };
}

export function main({ root = ROOT, out = console.log, err = console.error, minimumWorkflows = MINIMUM_WORKFLOWS, minimumDaemonJobs = MINIMUM_DAEMON_JOBS, minimumBuildx = MINIMUM_BUILDX_STEPS } = {}) {
  const model = load(root);
  const count = Object.keys(model.workflows).length;
  const { errors, daemonJobs, buildxSteps } = check(model);
  errors.push(...poolProblems(root));
  if (count < minimumWorkflows) errors.push(`read ${count} workflow(s), expected at least ${minimumWorkflows} — the reader stopped finding them`);
  if (daemonJobs.length < minimumDaemonJobs) errors.push(`found ${daemonJobs.length} job(s) that pull through the Docker daemon, expected at least ${minimumDaemonJobs} — this check stopped recognising them`);
  if (buildxSteps < minimumBuildx) errors.push(`found ${buildxSteps} docker/setup-buildx-action step(s), expected at least ${minimumBuildx} — this check stopped recognising them`);
  if (errors.length) {
    for (const e of errors) err(`::error::${e}`);
    return 1;
  }
  out(`Docker Hub goes through ${MIRROR}: ${daemonJobs.length} daemon job(s) run ${MIRROR_ACTION}, ${buildxSteps} buildx builder(s) carry the mirror, ${count} workflow(s) read`);
  return 0;
}

if (isEntrypoint(import.meta.url)) process.exit(main({ root: process.argv[2] ? path.resolve(process.argv[2]) : ROOT }));
