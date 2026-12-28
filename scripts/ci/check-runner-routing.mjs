#!/usr/bin/env node
// Only our own jobs can be routed to the self-hosted pool, and only jobs that can run there.
//
// `eng-runner` is the org's ARC runner scale set (deploy/ci-runners/README.md). It runs the job directly in
// the runner pod (image: deploy/ci-runners/image/, which adds build-essential, cmake, zstd, gh, helm, yq,
// shellcheck and the service binaries, and no toolchains): no Docker daemon (so no `container:`, no docker, podman or
// kind), and no root (no sudo, no apt). The repository is public. A job may reach the pool only
// through ROUTED_RUNS_ON below, which sends it there only when ALL of these hold:
//
//   * the repository variable ENG_RUNNER is `on` (unset by default: the kill switch);
//   * the repository is elitea-ng/elitea-platform (a fork's own push or schedule stays hosted);
//   * the actor, and the actor of a re-run, is not Dependabot;
//   * the event is one of an allowlist, each an `==` arm (never an "everything but X" condition, which
//     pull_request_target, workflow_run and issue_comment would pass): pull_request whose head repository IS
//     this repository and whose author is not Dependabot, push, schedule or workflow_dispatch. These are
//     the events the job-started hook accepts (deploy/ci-runners/job-started.sh).
//
// The runs on main that WRITE the caches (schedule, workflow_dispatch) run on the pool too: the Go and npm
// caches use the same `~/` paths on both kinds of runner (main-write-cache), and one writer per key still
// holds. merge_group stays hosted: its payload does not say who wrote the queued change, so a Dependabot bump
// could reach the pool through it.
//
// Everything else runs on ubuntu-latest (ROUTED_RUNS_ON_2404: on ubuntu-24.04). This is routing, not security: a fork's pull request runs the fork's
// own YAML. The guards for that are the runner group's repository list, fork-run approval, and the job-started
// hook (deploy/ci-runners/job-started.sh).
//
// This check fails when:
//   * a job's runs-on can resolve to eng-runner (a literal, a matrix value, an expression naming ENG_RUNNER)
//     and is not exactly ROUTED_RUNS_ON, or runs-on is an expression this check cannot see through;
//   * a routed job has `container:`, or a step (its own, or one inside a local composite action it uses)
//     runs docker, podman, buildah, kind, sudo, apt, systemctl or `playwright install`, or uses a docker/* or
//     kind action or a Docker container action — unless the step's `if:` starts with HOSTED_ONLY;
//   * a routed job has `services:` where an image is not poolEmptyImage(<image>) (empty on the pool, so
//     GitHub creates no container there), or does not run NATIVE_SERVICES_ACTION once, unconditionally,
//     after ENV_ACTION, with inputs that match the block (the same servers, versions, ports, credentials
//     and settings, as processes), `storage` set exactly when the hosted storage-test compose step runs,
//     and NATIVE_SERVICES_LOGS_ACTION on `failure()` after it;
//   * a routed job is in a workflow that can start on any event other than pull_request, schedule,
//     workflow_dispatch (and workflow_call from such a caller): pull_request_target and workflow_run are
//     refused outright;
//   * a routed job runs node/npm/npx, go, cargo/rustc/rustup, or python/pip without a step that installs it
//     (the image has none of them; its python3 is Ubuntu's, whose pip refuses to install: PEP 668);
//   * a routed job does not run ENV_ACTION unconditionally, straight after its checkout and before any other
//     action: outside /home/runner/_work the pod has a 10 GiB ephemeral-storage limit, and a job that writes
//     its Go, npm or XDG caches or /tmp there past it is evicted;
//   * it finds fewer workflows or routed jobs than its floors: "found nothing, therefore clean" is how a
//     guard stops guarding.

import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { loadYaml, isEntrypoint } from "./ci-compat.mjs";

const SELF = fileURLToPath(import.meta.url);
const ROOT = path.resolve(path.dirname(SELF), "..", "..");

export const RUNNER = "eng-runner";
/** The ONE routing condition, as a bare expression (without `${{ }}`). */
export const REPOSITORY = "elitea-ng/elitea-platform";
export const ROUTING_CONDITION =
  "vars.ENG_RUNNER == 'on'" +
  ` && github.repository == '${REPOSITORY}'` +
  " && github.actor != 'dependabot[bot]' && github.triggering_actor != 'dependabot[bot]'" +
  " && ((github.event_name == 'pull_request'" +
  " && github.event.pull_request.head.repo.full_name == github.repository" +
  " && github.event.pull_request.user.login != 'dependabot[bot]')" +
  " || github.event_name == 'push' || github.event_name == 'schedule' || github.event_name == 'workflow_dispatch')";
/** The events ROUTING_CONDITION names, each as an `==` arm: the allowlist, never a negation. */
export const ROUTED_EVENTS = ["pull_request", "push", "schedule", "workflow_dispatch"];
/** The only runs-on a job may use to reach the pool. */
export const ROUTED_RUNS_ON = `\${{ (${ROUTING_CONDITION}) && 'eng-runner' || 'ubuntu-latest' }}`;
/** The same condition for a job whose output needs the glibc of Ubuntu 24.04, wherever it runs (the Linux desktop package). */
export const ROUTED_RUNS_ON_2404 = `\${{ (${ROUTING_CONDITION}) && 'eng-runner' || 'ubuntu-24.04' }}`;
/** A step whose `if:` starts with this runs on GitHub-hosted runners only. */
export const HOSTED_ONLY = "runner.environment == 'github-hosted'";
/** Events a workflow with a routed job may start on. */
export const ALLOWED_EVENTS = new Set([...ROUTED_EVENTS, "workflow_call"]);
/**
 * The action every routed job runs straight after its checkout: it points the Go, npm and XDG caches at the
 * hosted paths, which the pod mounts from the work volume, and TMPDIR at it. The pod's ephemeral-storage limit is 10 GiB outside /home/runner/_work,
 * and a job over it is evicted.
 */
export const ENV_ACTION = "./.github/actions/eng-runner-env";
const isEnvStep = (s) => String(s.uses ?? "").replace(/\/$/, "") === ENV_ACTION;
/** A routed job whose steps run one of these must install it: the pool's image has none of them. */
const TOOLCHAINS = [
  [/(?:^|[\s;&|(`$])(?:node|npm|npx)\s/, (s) => /^actions\/setup-node@/.test(String(s.uses ?? "")) || (isEnvStep(s) && String(s.with?.node) === "true"), "node", `${ENV_ACTION} with \`node: "true"\``],
  [/(?:^|[\s;&|(`$])go\s+(?:build|env|generate|install|list|mod|run|test|tool|vet|work)\b/, (s) => /^actions\/setup-go@/.test(String(s.uses ?? "")), "go", "actions/setup-go"],
  // Hosted runners ship rustup; the image does not. assert-rust-toolchain.sh installs the pinned toolchain
  // through rustup, so it counts as a use.
  [/(?:^|[\s;&|(`$])(?:cargo|rustc|rustup)\s|assert-rust-toolchain\.sh/, (s) => isEnvStep(s) && String(s.with?.rust) === "true", "rust", `${ENV_ACTION} with \`rust: "true"\``],
  // A bare `python` or `pip` exists on hosted runners only, and the image's python3 refuses `pip install`.
  [/(?:^|[\s;&|(`$])(?:python|pip3?)\s|(?:^|[\s;&|(`$])python3\s+-m\s+pip\s+install\b/, (s) => /^actions\/setup-python@/.test(String(s.uses ?? "")), "python", "actions/setup-python"],
];
export const MINIMUM_WORKFLOWS = 40;
// Below the 46 routed today with slack, so un-routing a job or two is not a guard change; far above the 35
// before the services jobs moved, so losing the condition's recognition still fails.
export const MINIMUM_ROUTED_JOBS = 40;

// What cannot run in the pod. Read per line of a step's `run:`, comments dropped.
const FORBIDDEN_RUN = [
  [/(?:^|[\s;&|(`$])docker(?:-compose)?\s/, "docker (no daemon)"],
  [/\bpodman\b/, "podman"],
  [/\bbuildah\b/, "buildah"],
  [/\bkind\s+(?:create|delete|load|get|export|build)\b/, "kind"],
  [/\bsudo\b/, "sudo (no root)"],
  [/\bapt(?:-get)?\s+(?:install|update|upgrade|remove|purge)\b/, "apt (no root)"],
  [/\bdpkg\s+-i\b/, "dpkg (no root)"],
  [/\bsystemctl\b/, "systemctl"],
  [/\brunsc\b/, "gVisor"],
  // The image bakes the browsers read-only at PLAYWRIGHT_BROWSERS_PATH, with their system libraries.
  [/\bplaywright\s+install\b/, "playwright install (the image bakes the browsers, read-only)"],
];
const FORBIDDEN_USES = [
  [/^docker\//, "a docker/* action (no daemon)"],
  [/^docker:\/\//, "a container action (no daemon)"],
  [/^helm\/kind-action\b/, "kind"],
];

/** The composite action that runs a routed job's services as processes on the pool. */
export const NATIVE_SERVICES_ACTION = "./.github/actions/native-services";
/** Its companion: the job's last step, `if: failure()`, uploads the services' logs. */
export const NATIVE_SERVICES_LOGS_ACTION = "./.github/actions/native-services-logs";
const isNativeStep = (s) => String(s.uses ?? "").replace(/\/$/, "") === NATIVE_SERVICES_ACTION;
/**
 * The only image a routed job's service may name: empty on the pool (GitHub does not create a service whose
 * image is empty), the image everywhere else. The condition is ROUTING_CONDITION, textually, so the two
 * cannot disagree about where the job runs.
 */
export const poolEmptyImage = (image) => "${{ !(" + ROUTING_CONDITION + `) && '${image}' || '' }}`;
const POOL_EMPTY = new RegExp(`^${poolEmptyImage("\u0000").replace(/[.*+?^${}()|[\]\\]/g, "\\$&").replace("\u0000", "([^']+)")}$`);

/** host:container (or ip:host:container) → { host, container }. */
const portMap = (ports) =>
  (ports ?? []).map((p) => {
    const parts = String(p).split(":");
    return { container: parts.at(-1).replace(/\/(tcp|udp)$/, ""), host: parts.length > 1 ? parts.at(-2) : parts.at(-1) };
  });

// Per kind of service: how to recognise its image, and what the action's inputs must say about it. A Docker
// Hub image is named through mirror.gcr.io (check-dockerhub-mirror.mjs), so the official ones carry
// `mirror.gcr.io/library/` and the others `mirror.gcr.io/`; the bare names still read the same.
const SERVICE_KINDS = [
  {
    kind: "postgres",
    image: /^(?:mirror\.gcr\.io\/library\/)?postgres:(\d+)/,
    expect(svc, version) {
      const out = [["postgres-version", version]];
      const p = portMap(svc.ports).find((m) => m.container === "5432");
      out.push(["postgres-port", p?.host ?? "5432"]);
      out.push(["postgres-user", svc.env?.POSTGRES_USER ?? "postgres"]);
      out.push(["postgres-password", svc.env?.POSTGRES_PASSWORD ?? "postgres"]);
      out.push(["postgres-db", svc.env?.POSTGRES_DB ?? svc.env?.POSTGRES_USER ?? "postgres"]);
      return out;
    },
    // Every server setting the container gets, the process must get too.
    // Every server setting the container gets, the process must get too, the same: as whole `-c name=value`
    // words, so `=512` and `=5120` differ.
    extra(svc, input) {
      const settings = (text) => [...String(text).matchAll(/(?:^|\s)-c\s+(\S+)/g)].map((m) => m[1]);
      const args = new Set(settings(input("postgres-args")));
      return settings(svc.command ?? "").filter((s) => !args.has(s)).map((s) => `the services block passes \`-c ${s}\`, postgres-args does not`);
    },
  },
  {
    kind: "nats",
    image: /^(?:mirror\.gcr\.io\/library\/)?nats:(\d+\.\d+\.\d+)/,
    expect(svc, version) {
      const ports = portMap(svc.ports);
      return [
        ["nats-version", version],
        ["nats-port", ports.find((m) => m.container === "4222")?.host ?? "4222"],
        ["nats-monitor-port", ports.find((m) => m.container === "8222")?.host ?? "8222"],
      ];
    },
    extra(svc, input) {
      const js = /(?:^|\s)(?:-js|--jetstream)\b/;
      return js.test(String(svc.command ?? "")) === js.test(input("nats-args")) ? [] : ["JetStream (-js) is on in one of the services block and nats-args only"];
    },
  },
  {
    kind: "qdrant",
    image: /^(?:mirror\.gcr\.io\/)?qdrant\/qdrant:(v[\d.]+)/,
    expect(svc, version) {
      const ports = portMap(svc.ports);
      return [
        ["qdrant-version", version],
        ["qdrant-http-port", ports.find((m) => m.container === "6333")?.host ?? "6333"],
        ["qdrant-grpc-port", ports.find((m) => m.container === "6334")?.host ?? "6334"],
      ];
    },
  },
  {
    kind: "openbao",
    image: /^(?:[\w.-]+\/)?openbao\/openbao:([\d.]+)/,
    expect(svc, version) {
      const token = /-dev-root-token-id=(\S+)/.exec(String(svc.command ?? ""))?.[1];
      const tls = (svc.volumes ?? []).map(String).find((v) => /:\/tls$/.test(v));
      const out = [
        ["openbao-version", version],
        ["openbao-port", portMap(svc.ports).find((m) => m.container === "8200")?.host ?? "8200"],
      ];
      if (token) out.push(["openbao-root-token", token]);
      if (tls) out.push(["openbao-tls-cert-dir", tls.replace(/:\/tls$/, "")]);
      return out;
    },
  },
];

/** The problems with a routed job's `services:`: each must be pool-empty and run by the action instead. */
function servicesProblems(job, steps, envAt, actions) {
  if (job.services === undefined) {
    return steps.some(isNativeStep) ? [`runs ${NATIVE_SERVICES_ACTION} but has no \`services:\` block (the hosted run would have none)`] : [];
  }
  const problems = [];
  const natives = steps.map((s, i) => [s, i]).filter(([s]) => isNativeStep(s));
  if (natives.length !== 1) {
    problems.push(`has \`services:\`, so it must run ${NATIVE_SERVICES_ACTION} exactly once (found ${natives.length}): the pool has no Docker daemon`);
    return problems;
  }
  const [native, at] = natives[0];
  if (native.if !== undefined) problems.push(`${NATIVE_SERVICES_ACTION} must run unconditionally (it is a no-op on hosted runners)`);
  if (envAt >= 0 && at < envAt) problems.push(`${NATIVE_SERVICES_ACTION} runs before ${ENV_ACTION}; move it after`);
  // Inside the action failure() sees only its own steps: a server that dies during the tests needs the job's
  // own failure() step to keep its log.
  const logsAt = steps.findIndex((s) => String(s.uses ?? "").replace(/\/$/, "") === NATIVE_SERVICES_LOGS_ACTION);
  if (logsAt < 0 || logsAt < at || !/\bfailure\(\)/.test(String(steps[logsAt].if ?? ""))) {
    problems.push(`runs ${NATIVE_SERVICES_ACTION}, so its last step must be ${NATIVE_SERVICES_LOGS_ACTION} with \`if: failure()\` (a service that dies mid-job would take its log with the pod)`);
  }
  const defaults = Object.fromEntries(Object.entries(actions[NATIVE_SERVICES_ACTION.replace(/^\.\//, "")]?.inputs ?? {}).map(([k, v]) => [k, v?.default]));
  const input = (name) => String(native.with?.[name] ?? defaults[name] ?? "");
  const started = new Set();
  for (const [id, svc] of Object.entries(job.services ?? {})) {
    const m = POOL_EMPTY.exec(String(svc?.image ?? ""));
    if (!m) {
      problems.push(`service ${id}: its image must be scripts/ci/check-runner-routing.mjs poolEmptyImage(<image>) — \`\${{ !(<ROUTING_CONDITION>) && '<image>' || '' }}\` — so GitHub creates no container on the pool; got ${JSON.stringify(svc?.image)}`);
      continue;
    }
    const image = m[1];
    const kind = SERVICE_KINDS.find((k) => k.image.test(image));
    if (!kind) {
      problems.push(`service ${id}: ${image} has no counterpart in ${NATIVE_SERVICES_ACTION} (postgres, nats, qdrant, openbao)`);
      continue;
    }
    if (started.has(kind.kind)) problems.push(`service ${id}: a second ${kind.kind}; ${NATIVE_SERVICES_ACTION} starts one`);
    started.add(kind.kind);
    if (input(kind.kind) !== "true") problems.push(`service ${id} (${image}): ${NATIVE_SERVICES_ACTION} needs \`${kind.kind}: "true"\``);
    const version = kind.image.exec(image)[1];
    for (const [name, want] of kind.expect(svc, version)) {
      if (input(name) !== String(want)) problems.push(`service ${id} (${image}): ${NATIVE_SERVICES_ACTION} ${name} is ${JSON.stringify(input(name))}, the services block's is ${JSON.stringify(String(want))}`);
    }
    for (const p of kind.extra?.(svc, input) ?? []) problems.push(`service ${id} (${image}): ${p}`);
  }
  for (const k of SERVICE_KINDS) {
    if (input(k.kind) === "true" && !started.has(k.kind)) problems.push(`${NATIVE_SERVICES_ACTION} starts ${k.kind}, which the services block does not run`);
  }
  problems.push(...storageProblems(steps, input));
  return problems;
}

/**
 * The storage emulators are not a `services:` entry but a hosted-only compose step: `storage` must start them
 * exactly when that step does. The step's `if:` after HOSTED_ONLY (`&& matrix.storage`, or nothing) must be
 * the condition `storage` carries: "true" for none, `${{ <cond> && 'true' || 'false' }}` for one.
 */
function storageProblems(steps, input) {
  const up = steps.filter((s) => /docker(?:-|\s+)compose\s+-f\s+\S*docker-compose\.storage-test\.yml\s+up\b/.test(String(s.run ?? "")));
  const storage = input("storage").trim();
  if (!up.length) return storage === "false" || storage === "" ? [] : [`${NATIVE_SERVICES_ACTION} storage is ${JSON.stringify(storage)}, but no step starts deploy/docker-compose.storage-test.yml on the hosted leg`];
  if (up.length > 1) return ["starts deploy/docker-compose.storage-test.yml in more than one step"];
  const cond = strip(up[0].if);
  if (!cond.startsWith(HOSTED_ONLY)) return [`the step that starts deploy/docker-compose.storage-test.yml must be \`if: ${HOSTED_ONLY}\` (…), since ${NATIVE_SERVICES_ACTION} storage starts them on the pool`];
  const rest = cond.slice(HOSTED_ONLY.length).trim().replace(/^&&\s*/, "");
  const want = rest === "" ? "true" : `\${{ ${rest} && 'true' || 'false' }}`;
  return storage === want ? [] : [`${NATIVE_SERVICES_ACTION} storage is ${JSON.stringify(storage)}; the compose step runs when \`${rest || "always"}\`, so it must be ${JSON.stringify(want)}`];
}

const strip = (expression) => String(expression ?? "").trim().replace(/^\$\{\{\s*([\s\S]*?)\s*\}\}$/, "$1").trim();
const triggers = (workflow) => {
  const on = Object.hasOwn(workflow, "true") ? workflow.true : workflow.on;
  if (typeof on === "string") return [on];
  if (Array.isArray(on)) return on.map(String);
  return Object.keys(on ?? {});
};
const mentionsRunner = (value) => JSON.stringify(value ?? null).toLowerCase().includes(RUNNER);

/** How a job's runs-on can resolve: "routed", "hosted" (cannot reach the pool) or a problem. */
export function classifyRunsOn(job) {
  const runsOn = job["runs-on"];
  if (runsOn === ROUTED_RUNS_ON || runsOn === ROUTED_RUNS_ON_2404) return { kind: "routed" };
  if (typeof runsOn === "string" && !runsOn.includes("${{")) {
    return runsOn.toLowerCase().includes(RUNNER) ? { kind: "problem", why: `runs-on names ${RUNNER} without the routing condition` } : { kind: "hosted" };
  }
  if (typeof runsOn !== "string") {
    // A list of labels or a {group, labels} map.
    if (mentionsRunner(runsOn) || /\$\{\{/.test(JSON.stringify(runsOn ?? null))) {
      return { kind: "problem", why: `runs-on ${JSON.stringify(runsOn)} can reach ${RUNNER} without the routing condition` };
    }
    return { kind: "hosted" };
  }
  const expression = strip(runsOn);
  if (/eng[-_]?runner/i.test(expression)) {
    return { kind: "problem", why: `runs-on is not exactly the routing condition (scripts/ci/check-runner-routing.mjs ROUTED_RUNS_ON): ${runsOn}` };
  }
  // A matrix value is visible: every value the matrix can give must be a hosted label.
  if (/^matrix(?:\.[A-Za-z_][\w-]*)+$/.test(expression)) {
    return mentionsRunner(job.strategy?.matrix) ? { kind: "problem", why: `runs-on ${runsOn} takes ${RUNNER} from the matrix without the routing condition` } : { kind: "hosted" };
  }
  return { kind: "problem", why: `runs-on ${runsOn} is an expression this check cannot see through; use a label, a matrix value or ROUTED_RUNS_ON` };
}

/** The problems with one step on the pool, recursing into local composite actions. */
function stepProblems(step, actions, seen = new Set()) {
  if (strip(step.if).startsWith(HOSTED_ONLY)) return [];
  const problems = [];
  const lines = String(step.run ?? "").split("\n").map((l) => l.replace(/(^|\s)#.*$/, ""));
  for (const [pattern, what] of FORBIDDEN_RUN) {
    if (lines.some((l) => pattern.test(l))) problems.push(`runs ${what}`);
  }
  const uses = String(step.uses ?? "");
  for (const [pattern, what] of FORBIDDEN_USES) if (pattern.test(uses)) problems.push(`uses ${what}`);
  if (uses.startsWith("./")) {
    const name = uses.replace(/^\.\//, "").replace(/\/$/, "");
    const action = actions[name];
    if (!action) {
      problems.push(`uses ${uses}, which has no action.yml`);
    } else if (action.runs?.using === "docker") {
      problems.push(`uses ${uses}, a Docker container action (no daemon)`);
    } else if (action.runs?.using === "composite" && !seen.has(name)) {
      seen.add(name);
      for (const inner of action.runs.steps ?? []) {
        for (const p of stepProblems(inner, actions, seen)) problems.push(`${p} (in ${uses}: ${inner.name ?? inner.uses ?? "a step"})`);
      }
    }
  }
  return problems;
}

/** The events a workflow can effectively start on: its own, plus its callers' for workflow_call. */
function effectiveEvents(workflows) {
  const callers = {};
  for (const [file, { parsed }] of Object.entries(workflows)) {
    for (const job of Object.values(parsed.jobs ?? {})) {
      const m = /^\.\/\.github\/workflows\/([^@]+)$/.exec(String(job.uses ?? ""));
      if (m) (callers[m[1]] ??= new Set()).add(file);
    }
  }
  const memo = {};
  const events = (file, stack = new Set()) => {
    if (memo[file]) return memo[file];
    const out = new Set();
    for (const e of triggers(workflows[file]?.parsed ?? {})) if (e !== "workflow_call") out.add(e);
    if (!stack.has(file)) {
      stack.add(file);
      for (const caller of callers[file] ?? []) for (const e of events(caller, stack)) out.add(e);
      stack.delete(file);
    }
    return (memo[file] = out);
  };
  return Object.fromEntries(Object.keys(workflows).map((f) => [f, events(f)]));
}

/**
 * @param {{workflows: Record<string, {parsed: any}>, actions: Record<string, any>}} model
 * @returns {{errors: string[], routed: string[]}}
 */
export function check({ workflows, actions }) {
  const errors = [];
  const routed = [];
  const events = effectiveEvents(workflows);
  for (const [file, { parsed }] of Object.entries(workflows)) {
    for (const [id, job] of Object.entries(parsed.jobs ?? {})) {
      if (typeof job.uses === "string") continue; // a call: its jobs are checked in their own file
      const where = `${file} ${id}`;
      const runsOn = classifyRunsOn(job);
      if (runsOn.kind === "problem") {
        errors.push(`${where}: ${runsOn.why}`);
        continue;
      }
      if (runsOn.kind !== "routed") continue;
      routed.push(where);
      if (job.container !== undefined) errors.push(`${where}: routed to ${RUNNER} but has \`container:\` (the pool has no Docker daemon)`);
      const bad = [...events[file]].filter((e) => !ALLOWED_EVENTS.has(e));
      if (bad.length) errors.push(`${where}: routed to ${RUNNER} in a workflow that can start on ${bad.join(", ")}; only ${[...ALLOWED_EVENTS].join(", ")} may reach the pool`);
      (job.steps ?? []).forEach((step, i) => {
        for (const p of stepProblems(step, actions)) {
          errors.push(`${where}: step ${i + 1} (${step.name ?? step.uses ?? "unnamed"}) ${p}; the pool has no Docker daemon and no root. Keep the job hosted, or give the step \`if: ${HOSTED_ONLY}\``);
        }
      });
      const steps = job.steps ?? [];
      for (const [runs, installs, tool, fix] of TOOLCHAINS) {
        const firstUse = steps.findIndex((s) => !strip(s.if).startsWith(HOSTED_ONLY) && String(s.run ?? "").split("\n").some((l) => runs.test(l.replace(/(^|\s)#.*$/, ""))));
        const firstInstall = steps.findIndex(installs);
        if (firstUse >= 0 && firstInstall < 0) {
          errors.push(`${where}: routed to ${RUNNER} and runs ${tool}, but no step installs it (the pool's image has no ${tool}); add ${fix}`);
        } else if (firstUse >= 0 && firstInstall > firstUse) {
          errors.push(`${where}: step ${firstUse + 1} runs ${tool} before step ${firstInstall + 1} installs it; on ${RUNNER} that is "command not found". Move ${fix} up`);
        }
      }
      // The cache-dir step: present, unconditional, and before every action but the checkout.
      const envAt = steps.findIndex(isEnvStep);
      const firstAction = steps.findIndex((s) => s.uses !== undefined && !/^actions\/checkout@/.test(String(s.uses)) && !isEnvStep(s));
      if (envAt < 0) {
        errors.push(`${where}: routed to ${RUNNER} without ${ENV_ACTION}: outside /home/runner/_work the pod has 10 GiB of ephemeral storage, and the Go, npm and XDG caches would get it evicted. Add it straight after the checkout`);
      } else {
        if (steps[envAt].if !== undefined) errors.push(`${where}: ${ENV_ACTION} must run unconditionally (it is a no-op on hosted runners)`);
        if (firstAction >= 0 && firstAction < envAt) errors.push(`${where}: step ${firstAction + 1} (${steps[firstAction].uses}) runs before ${ENV_ACTION}, so it writes its caches outside the work volume (the image's paths); move ${ENV_ACTION} up, straight after the checkout`);
      }
      for (const p of servicesProblems(job, steps, envAt, actions)) errors.push(`${where}: routed to ${RUNNER}: ${p}`);
    }
  }
  return { errors, routed };
}

export function load(root = ROOT) {
  const read = (dir, filter) => fs.readdirSync(dir).filter(filter).sort();
  const wfDir = path.join(root, ".github", "workflows");
  const workflows = {};
  for (const name of read(wfDir, (n) => /\.ya?ml$/.test(n))) {
    workflows[name] = { parsed: loadYaml(fs.readFileSync(path.join(wfDir, name), "utf8")) ?? {} };
  }
  const actions = {};
  const acDir = path.join(root, ".github", "actions");
  if (fs.existsSync(acDir)) {
    for (const name of read(acDir, () => true)) {
      for (const file of ["action.yml", "action.yaml"]) {
        const p = path.join(acDir, name, file);
        if (fs.existsSync(p)) actions[`.github/actions/${name}`] = loadYaml(fs.readFileSync(p, "utf8")) ?? {};
      }
    }
  }
  return { workflows, actions };
}

export function main({ root = ROOT, out = console.log, err = console.error, minimumWorkflows = MINIMUM_WORKFLOWS, minimumRouted = MINIMUM_ROUTED_JOBS } = {}) {
  const model = load(root);
  const count = Object.keys(model.workflows).length;
  const { errors, routed } = check(model);
  if (count < minimumWorkflows) errors.push(`read ${count} workflow(s), expected at least ${minimumWorkflows} — the reader stopped finding them`);
  if (routed.length < minimumRouted) errors.push(`found ${routed.length} job(s) routed to ${RUNNER}, expected at least ${minimumRouted} — the routing expression changed, or this check stopped recognising it`);
  if (errors.length) {
    for (const e of errors) err(`::error::${e}`);
    return 1;
  }
  out(`runner routing holds: ${routed.length} job(s) routable to ${RUNNER} through the one condition, ${count} workflow(s) read`);
  return 0;
}

if (isEntrypoint(import.meta.url)) process.exit(main());
