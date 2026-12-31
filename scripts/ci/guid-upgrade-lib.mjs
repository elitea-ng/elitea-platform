// What the real-stack jobs of the GUID upgrade share (ADR-0068, Amendment 2,
// story 27): .github/workflows/ci-guid-upgrade.yml runs scripts/ci/guid-upgrade-kind.mjs
// and scripts/ci/guid-upgrade-compose.mjs, and both read the log of the upgrade
// job through this file.
//
// Two kinds of code live here. The pure functions (the matrix, the log readers,
// the window table, the exit code of a pod, the report) are tested by
// guid-upgrade-lib.test.mjs. The process helpers (sh, retry, waitUntil) are
// small and used by the two scripts; only a real cluster or a real compose
// stack exercises them.
//
// Nothing here prints a secret or a DSN: the callers pass values through the
// environment and the log lines of the job are filtered by `redact`.

import { spawn, spawnSync } from "node:child_process";
import { appendFileSync, createWriteStream, cpSync, existsSync, mkdirSync, rmSync } from "node:fs";
import { dirname, join } from "node:path";

import { packChart } from "./pack-chart.mjs";

/** The releases the upgrade starts from. A tag `v<version>` and an image tag `<version>`. */
export const RELEASES = Object.freeze({
  "7.11.0": { note: "the oldest release that may go to 8.0 directly" },
  "8.0.0": { note: "the first release with the chart" },
  "8.1.0": { note: "the last release before the GUID tables" },
  "9.0.1": { note: "ids are GUIDs already: the upgrade to 10.0.0 has no conversion (scripts/ci/upgrade-from-guid-kind.mjs)" },
});

/**
 * The cases, by what they prove:
 *   upgrade        one upgrade from a seeded old release; every check of the converted state; a second
 *                  upgrade that finds nothing to do
 *   failing-check  a stored secret that does not open is refused before the stop (exit 3, nothing fenced, no copy);
 *                  then a fault only the copy shows fails the window: the old servers run again on the original
 *                  database, the copy is gone, the old release image starts on it, and the retry after the fix finishes
 *   killed-job     the upgrade pod is killed in two phases: the next instance resumes and finishes
 */
export const CASES = Object.freeze(["upgrade", "failing-check", "killed-job"]);

/**
 * The legs of one run, as the matrix of the workflow. A pull request runs the
 * three cases from 8.1.0, the plain upgrade from 8.0.0, and the compose leg.
 * The weekly run and a dispatch add 7.11.0 on kind, and
 * the compose leg from 8.0.0.
 */
export const KIND_SCRIPT = "guid-upgrade-kind.mjs";
/** The script of the leg that starts from a release that already has GUIDs. */
export const GUID_KIND_SCRIPT = "upgrade-from-guid-kind.mjs";

export function matrix(event) {
  const full = event === "schedule" || event === "workflow_dispatch";
  const kind = [
    { from: "8.1.0", case: "upgrade" },
    { from: "8.1.0", case: "failing-check" },
    { from: "8.1.0", case: "killed-job" },
    { from: "8.0.0", case: "upgrade" },
    // A job of its own, in parallel with the others: 9.0.1 to this build in one step (epic 4671).
    { from: "9.0.1", case: "upgrade", script: GUID_KIND_SCRIPT },
  ];
  const compose = [{ from: "8.1.0", case: "upgrade" }];
  if (full) {
    kind.push({ from: "7.11.0", case: "upgrade" });
    compose.push({ from: "8.0.0", case: "upgrade" });
  }
  const name = (platform) => (leg) => ({ ...leg, platform, name: `${platform}: from ${leg.from}, ${leg.case}` });
  return { kind: kind.map((leg) => ({ script: KIND_SCRIPT, ...leg })).map(name("kind")), compose: compose.map(name("compose")) };
}

/** The lines "tag: kind" of deploy/kind/values-kind.yaml: the five images the kind stack builds. */
export const KIND_IMAGE_TAGS = 5;

/** The git tag and the image tag of a release. */
/**
 * What the standalone stack generates inside the checkout and git ignores
 * (`.gitignore`): the certificates (`standalone-stack.sh certs`), the generated
 * signing secrets and vault master key per project (`deploy/.stack-secrets`), and
 * the local vault key ring. A person who upgrades keeps their checkout and pulls
 * the new release into it, so these files are still there; a harness that starts
 * the new release in a second tree must carry them over, not make new ones. New
 * secrets would not open the vault of the old database.
 */
export const GENERATED_PATHS = Object.freeze(["deploy/certs", "deploy/.stack-secrets", "deploy/.vault-keyring"]);

/** Copies the generated files of the old tree into the new one. Returns the paths that were copied. */
export function carryOverGenerated(oldTree, newTree, paths = GENERATED_PATHS) {
  const copied = [];
  for (const rel of paths) {
    const from = join(oldTree, rel);
    if (!existsSync(from)) continue;
    const to = join(newTree, rel);
    // The old deployment's files win: a leftover of an earlier run in the new tree is not the deployment's.
    rmSync(to, { recursive: true, force: true });
    mkdirSync(dirname(to), { recursive: true });
    cpSync(from, to, { recursive: true, preserveTimestamps: true });
    copied.push(rel);
  }
  return copied;
}

export const gitTag = (version) => `v${version}`;
export const imageTag = (version) => version;

/** The pod kills of the killed-job case: the step whose "step starts" line triggers it, and how long to wait after it. */
export function killPlan(caseName) {
  if (caseName !== "killed-job") return [];
  return [
    { at: "copy", afterMs: 0 },
    // The databases of this test convert in four to ten seconds, and the kill
    // itself needs up to a second. One second in is inside the conversion also on
    // a fast machine; a later kill can hit a pod that has just finished.
    { at: "work", afterMs: 1_000 },
  ];
}

/** The steps of a window, in the order the job starts them. */
export const WINDOW_STEPS = Object.freeze(["maintenance", "fence-1", "settle", "fence-2", "copy", "work", "swap", "swapped"]);

const SECRET = /(postgres(?:ql)?:\/\/[^:\s/@]+:)[^@\s]+@/gi;
/** A line with the password of a DSN taken out. */
export function redact(line) {
  return String(line).replace(SECRET, "$1***@");
}

/** The JSON lines of a log. A line that is not JSON is kept as {msg, raw: true}. */
export function parseJsonLog(text) {
  const out = [];
  for (const line of String(text).split("\n")) {
    const trimmed = line.trim();
    if (!trimmed) continue;
    try {
      const value = JSON.parse(trimmed);
      if (value && typeof value === "object") {
        out.push({ ...value, msg: String(value.msg ?? "") });
        continue;
      }
    } catch {
      // not JSON: the window table and plain text
    }
    out.push({ msg: trimmed, raw: true });
  }
  return out;
}

/** Whether a line of the log starts with `prefix`. */
export function logHas(lines, prefix) {
  return lines.some((l) => l.msg.startsWith(prefix));
}

/** The steps that the log says started, in order, and once each. */
export function stepsStarted(lines) {
  const seen = [];
  for (const l of lines) {
    if (l.msg === "step starts" && typeof l.step === "string" && !seen.includes(l.step)) seen.push(l.step);
  }
  return seen;
}

/** Whether `wanted` is a subsequence of `seen`. */
export function inOrder(seen, wanted) {
  let at = 0;
  for (const s of seen) if (s === wanted[at]) at += 1;
  return at === wanted.length;
}

/**
 * The window table that the job prints (internal/upgrade/window.go): a title
 * line, a header, one row per step, and the totals. The columns have the fixed
 * widths of the Go format "%-34s %12s %7s %s".
 */
export function parseWindowTable(text) {
  const rows = [];
  const totals = {};
  let run = "";
  for (const raw of String(text).split("\n")) {
    const line = raw.replace(/\s+$/, "");
    const title = /^Window table of run (\S+)/.exec(line);
    if (title) {
      run = title[1];
      continue;
    }
    if (!run || !line || line.startsWith("step ")) continue;
    const together = /^(steps of the window together|from the first stop to the end)\s+(\S+)$/.exec(line);
    if (together) {
      totals[together[1]] = together[2];
      continue;
    }
    // The columns of "%-34s %12s %7s %s".
    const label = line.slice(0, 34).trim();
    const rest = line.slice(35);
    const time = rest.slice(0, 12).trim();
    const share = rest.slice(13, 20).trim();
    const outcome = rest.slice(21).trim();
    if (label && time && outcome) rows.push({ label, time, share, outcome });
  }
  return { run, rows, totals };
}

/**
 * The rows that say a step did not end well. A step that a kill interrupted is
 * fine only where kills are part of the test, and only when the same step ended
 * with ok in a later instance.
 */
export function windowTableProblems(rows, { kills = false } = {}) {
  return rows.filter((row, i) => {
    if (row.outcome === "ok") return false;
    const finishedLater = rows.slice(i + 1).some((later) => later.label === row.label && later.outcome === "ok");
    return !(kills && row.outcome === "interrupted" && finishedLater);
  });
}

/** The exit code of the container `name` of a pod (kubectl get pod -o json), or null. */
export function podExitCode(pod, name = "elitea-upgrade") {
  const statuses = pod?.status?.containerStatuses ?? [];
  const status = statuses.find((s) => s.name === name);
  const terminated = status?.state?.terminated ?? status?.lastState?.terminated;
  return typeof terminated?.exitCode === "number" ? terminated.exitCode : null;
}

/**
 * The values file of the new image tag: every `tag: kind` becomes the new tag.
 * It refuses when the number of lines is not the number the script expects, so
 * that a values file that gains an image does not keep the old one in silence.
 */
export function retagValues(text, to, expected) {
  let count = 0;
  const out = String(text).replace(/^(\s*tag:\s*)kind\s*$/gm, (_, head) => {
    count += 1;
    return `${head}${to}`;
  });
  if (count !== expected) throw new Error(`values-kind.yaml has ${count} lines "tag: kind", this script expects ${expected}: an image was added or removed`);
  return out;
}

/** Two answers of the server are the same answer: the same status and the same body, ignoring ids that the server echoes. */
export function sameAnswer(a, b) {
  const clean = (s) => String(s).replace(/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/gi, "<guid>").replace(/\b\d+\b/g, "<n>");
  return a.status === b.status && clean(a.body) === clean(b.body);
}

/** A random GUID that names nothing. */
export function randomGuid() {
  const hex = (n) => Array.from({ length: n }, () => Math.floor(Math.random() * 16).toString(16)).join("");
  return `${hex(8)}-${hex(4)}-4${hex(3)}-a${hex(3)}-${hex(12)}`;
}

/**
 * The report of a leg: what passed, what failed and what was not run. A check
 * that is not run is named with its reason and counted, so that a skipped
 * check cannot read as a passed one.
 */
export class Report {
  constructor(title) {
    this.title = title;
    this.items = [];
  }
  pass(name, detail = "") {
    this.items.push({ state: "ok", name, detail });
    console.log(`ok     ${name}${detail ? ` (${detail})` : ""}`);
  }
  fail(name, detail = "") {
    this.items.push({ state: "FAIL", name, detail });
    console.error(`FAIL   ${name}${detail ? `: ${detail}` : ""}`);
  }
  skip(name, reason) {
    this.items.push({ state: "not run", name, detail: reason });
    console.log(`SKIPPED ${name}: ${reason}`);
  }
  check(name, ok, detail = "") {
    if (ok) this.pass(name, detail);
    else this.fail(name, detail);
    return Boolean(ok);
  }
  get failed() {
    return this.items.filter((i) => i.state === "FAIL");
  }
  get skipped() {
    return this.items.filter((i) => i.state === "not run");
  }
  markdown() {
    const lines = [`## ${this.title}`, "", "| Check | Result | Detail |", "| --- | --- | --- |"];
    for (const i of this.items) lines.push(`| ${i.name} | ${i.state} | ${String(i.detail).replace(/\|/g, "/").slice(0, 300)} |`);
    lines.push("", `${this.items.length - this.failed.length - this.skipped.length} passed, ${this.failed.length} failed, ${this.skipped.length} not run.`);
    if (this.skipped.length) lines.push("", "**Not run:** " + this.skipped.map((i) => `${i.name} (${i.detail})`).join("; "));
    return lines.join("\n") + "\n";
  }
  /** Appends the report to the job summary when there is one. */
  publish(summaryPath = process.env.GITHUB_STEP_SUMMARY) {
    if (summaryPath) appendFileSync(summaryPath, this.markdown() + "\n");
  }
}

/** Runs a command and returns {code, out, err}. It never throws on a non-zero code. */
export function sh(cmd, args = [], options = {}) {
  const { input, env, cwd, timeoutMs, quiet } = options;
  const res = spawnSync(cmd, args, {
    input,
    cwd,
    env: { ...process.env, ...env },
    encoding: "utf8",
    maxBuffer: 256 * 1024 * 1024,
    timeout: timeoutMs,
  });
  const out = res.stdout ?? "";
  const err = res.stderr ?? "";
  if (!quiet && options.show) process.stdout.write(redact(out) + redact(err));
  return { code: res.status ?? (res.signal ? 128 : 1), out, err, signal: res.signal };
}

/** Runs a command with its output on ours (a long step the log must show). Returns the exit code. */
export function stream(cmd, args = [], options = {}) {
  const res = spawnSync(cmd, args, { cwd: options.cwd, env: { ...process.env, ...options.env }, stdio: "inherit", timeout: options.timeoutMs });
  return res.status ?? (res.signal ? 128 : 1);
}

/**
 * Starts a command in the background and writes its output to a file. The
 * promise ends with the exit code. `child` can be killed.
 */
export function background(cmd, args, file, options = {}) {
  const out = createWriteStream(file, { flags: "a" });
  const child = spawn(cmd, args, { cwd: options.cwd, env: { ...process.env, ...options.env }, stdio: ["ignore", "pipe", "pipe"] });
  child.stdout.on("data", (d) => out.write(redact(d.toString())));
  child.stderr.on("data", (d) => out.write(redact(d.toString())));
  const done = new Promise((resolve) => {
    child.on("close", (code, signal) => {
      out.end();
      resolve(code ?? (signal ? 128 : 1));
    });
    child.on("error", (e) => {
      out.write(`could not start ${cmd}: ${e.message}\n`);
      out.end();
      resolve(127);
    });
  });
  return { child, done };
}

/** sh that must end with 0. */
export function must(cmd, args = [], options = {}) {
  const res = sh(cmd, args, options);
  if (res.code !== 0) throw new Error(`${cmd} ${args.map(redact).join(" ").slice(0, 200)} ended with ${res.code}: ${redact(res.err || res.out).slice(-800)}`);
  return res.out;
}

export const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

/** Calls fn until it returns something truthy, or fails after timeoutMs with `what`. */
export async function waitUntil(fn, { timeoutMs = 300_000, everyMs = 2_000, what = "the condition" } = {}) {
  const end = Date.now() + timeoutMs;
  let last;
  for (;;) {
    try {
      last = await fn();
      if (last) return last;
    } catch (e) {
      last = e;
    }
    if (Date.now() >= end) throw new Error(`timed out waiting for ${what}${last instanceof Error ? `: ${last.message}` : ""}`);
    await sleep(everyMs);
  }
}

/** Calls fn up to `tries` times, with a growing pause. */
export async function retry(fn, { tries = 4, delayMs = 5_000 } = {}) {
  let error;
  for (let i = 1; i <= tries; i += 1) {
    try {
      return await fn();
    } catch (e) {
      error = e;
      if (i < tries) await sleep(delayMs * i);
    }
  }
  throw error;
}

/** `--name value` and `--name=value` arguments, and bare words. */
export function parseArgs(argv) {
  const out = { _: [] };
  for (let i = 0; i < argv.length; i += 1) {
    const a = argv[i];
    const m = /^--([a-z][a-z0-9-]*)(?:=(.*))?$/.exec(a);
    if (!m) {
      out._.push(a);
      continue;
    }
    out[m[1]] = m[2] ?? (argv[i + 1] && !argv[i + 1].startsWith("--") ? argv[++i] : "true");
  }
  return out;
}

/**
 * The chart a leg upgrades to, as a path for `helm upgrade`.
 * UPGRADE_CHART=source (the default) is deploy/helm/elitea as it is in git,
 * which Argo CD and a clone install. UPGRADE_CHART=packed is the copy that
 * publish.yml publishes, without the Go template comments (pack-chart.mjs),
 * made under `out`. ci-guid-upgrade.yml gives the 8.x legs the packed copy and
 * the 9.0.1 leg the source, so CI upgrades to both.
 */
export function chooseChart(repo, out, which = process.env.UPGRADE_CHART ?? "source") {
  if (which === "source") {
    console.log("   the SOURCE chart directory");
    return "deploy/helm/elitea";
  }
  if (which !== "packed") throw new Error(`UPGRADE_CHART is '${which}': use source or packed`);
  const stats = packChart(join(repo, "deploy/helm/elitea"), join(out, "chart-packed"));
  console.log(`   the PACKED chart: ${stats.removed} template comments removed, templates ${stats.bytesBefore} -> ${stats.bytesAfter} bytes`);
  return stats.dest;
}
