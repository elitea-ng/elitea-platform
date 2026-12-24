#!/usr/bin/env node
// Runs every code-runner adapter test (services/elitea-code-runner/adapters/*_test.mjs) with Deno (#3669).
//
// The adapters are the Code node's package admission, lock checking and execution: the allowlist and author-lock
// tests of #2969 live here. Until this script no workflow ran them, so a regression merged unnoticed. Several files
// need fixtures the code-runner image prepares at build time (the base wheel cache, an approved Python profile, a
// prepared Python bundle, an npm test profile). This script prepares the same fixtures in a scratch directory, with
// the network, and then runs each file with the network denied, as the image runs them:
//
//   node scripts/ci/code-runner-adapter-tests.mjs                  prepare, then run every file
//   node scripts/ci/code-runner-adapter-tests.mjs --deno-version   print the Deno version the image pins
//                                                                  (and write `version=` to $GITHUB_OUTPUT)
//
// The Deno version is the one services/elitea-code-runner/Containerfile pins (`denoland/deno:bin-<version>`), so
// the tests run on the interpreter the image ships. DENO (default `deno`) names the binary.
//
// It fails, rather than passes, when:
//   * a test file has no entry in TESTS (a new file would otherwise never run), or an entry has no file;
//   * a file fails, reports no passed test, or reports an ignored one (an ignored test is not a pass);
//   * it found fewer files than MINIMUM_TEST_FILES ("found nothing, therefore clean");
//   * one deno process runs past PROCESS_TIMEOUT_MS (named, not the job's timeout), or a fixture preparation
//     step still fails after PREPARE_ATTEMPTS (it reaches public registries). Test files are never retried.
//
// The scratch directory is removed at the end; KEEP_ADAPTER_FIXTURES=1 keeps it.

import { spawnSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { isEntrypoint } from "./py-compat.mjs";

const SELF = fileURLToPath(import.meta.url);
export const ROOT = path.resolve(path.dirname(SELF), "..", "..");
export const ADAPTERS = path.join(ROOT, "services", "elitea-code-runner", "adapters");
export const CONTAINERFILE = path.join(ROOT, "services", "elitea-code-runner", "Containerfile");
export const MINIMUM_TEST_FILES = 15;

/** The approved Python profile python_test.mjs expects (README: "The package tests use a separate profile"). */
export const PYTHON_TEST_PROFILE = ["idna==3.10", "python-slugify==8.0.4"];
/** The npm test profile javascript_packages_test.mjs imports (README: "The optional test profile"). */
export const JAVASCRIPT_TEST_PROFILE = ["npm:strip-ansi@7.1.0", "npm:slugify@1.6.6", "npm:csv-parse@5.6.0"];
/** The Python bundle python_bundle_test.mjs and python_prepared_execution_test.mjs verify and execute against. */
export const BUNDLE_SOURCE = "import micropip\nawait micropip.install('humanize==4.13.0')\n";

/**
 * How each test file runs. `args` and `env` are built from the prepared fixtures (`f`): `f.wheels` the base wheel
 * cache (the image's /opt/elitea-wheels), `f.profileWheels` the approved test profile, `f.bundle` and `f.digest`
 * the prepared Python bundle, `f.javascriptLock` the lock with the npm test profile, `f.scratch` a writable
 * directory (the image's /workspace). `net: true` lets the file reach registries: only the native preparation
 * tests, which resolve packages absent from every profile.
 */
/** Pure Node 26 adapter modules that Deno's frozen cache must not inspect. */
const NODE_ONLY_ADAPTERS = new Set([
  "hydrate_node_job.mjs",
  "node_bundle.mjs",
  "node_native.mjs",
  "node_native_test.mjs",
  "node_prepare_test.mjs",
  "prepare_node_job.mjs",
]);

export const TESTS = {
  "author_lock_job_test.mjs": {},
  "javascript_packages_test.mjs": { lock: (f) => f.javascriptLock },
  "javascript_test.mjs": {},
  "native_dependency_test.mjs": {},
  "node_native_test.mjs": { runner: "node" },
  "node_prepare_test.mjs": { runner: "node" },
  "platform_adapter_test.mjs": {},
  "prepare_javascript_code_test.mjs": { net: true, args: () => ["--native"] },
  "prepare_javascript_test.mjs": {},
  "python_bundle_test.mjs": { args: (f) => [f.bundle, f.digest], env: (f) => ({ ELITEA_TEST_SCRATCH: f.scratch }) },
  "python_packages_test.mjs": {},
  "python_preparation_job_test.mjs": { env: (f) => ({ ELITEA_TEST_SCRATCH: f.scratch }) },
  "python_preparation_policy_test.mjs": { args: (f) => [f.wheels], env: (f) => ({ ELITEA_TEST_SCRATCH: f.scratch }) },
  "python_prepared_execution_test.mjs": { args: (f) => [f.bundle, f.digest] },
  "python_requirements_test.mjs": { args: (f) => [f.wheels] },
  "python_test.mjs": { env: (f) => ({ ELITEA_TEST_WHEEL_CACHE: f.profileWheels }) },
  "python_wheels_test.mjs": {},
};

/** The Deno version the code-runner image pins, from its Containerfile text. */
export function denoVersion(containerfile) {
  const found = [...containerfile.matchAll(/^FROM\s+denoland\/deno:bin-(\d+\.\d+\.\d+)@sha256:[0-9a-f]{64}\b/gm)];
  if (found.length !== 1) throw new Error(`expected one pinned denoland/deno:bin-<version>@sha256 stage, found ${found.length}`);
  return found[0][1];
}

/** Every *_test.mjs in the directory listing must have an entry, and every entry a file. */
export function planErrors(files, tests = TESTS, minimum = MINIMUM_TEST_FILES) {
  const found = files.filter((name) => name.endsWith("_test.mjs")).sort();
  const errors = [];
  for (const name of found) if (!Object.hasOwn(tests, name)) errors.push(`${name} has no entry in TESTS (scripts/ci/code-runner-adapter-tests.mjs): say how it runs`);
  for (const name of Object.keys(tests)) if (!found.includes(name)) errors.push(`TESTS names ${name}, which is not in the adapters directory`);
  if (found.length < minimum) errors.push(`found ${found.length} adapter test file(s), fewer than the floor of ${minimum}`);
  return errors;
}

/** The counts of deno test's last summary line (`ok | 3 passed | 0 failed | 1 ignored (2s)`), or null. */
export function parseSummary(output) {
  const lines = String(output).replace(/\x1b\[[0-9;]*m/g, "").split("\n").filter((line) => /^(ok|FAILED) \| /.test(line));
  if (lines.length === 0) return null;
  const line = lines.at(-1);
  const count = (word) => Number(line.match(new RegExp(`(\\d+) ${word}`))?.[1] ?? 0);
  return { ok: line.startsWith("ok"), passed: count("passed"), failed: count("failed"), ignored: count("ignored") };
}

/** Why a file's run is not a pass, or null when it is. */
export function verdict(name, status, output) {
  const summary = parseSummary(output);
  if (status !== 0) return `${name}: deno test exited ${status}`;
  if (!summary) return `${name}: no deno test summary in the output`;
  if (!summary.ok || summary.failed > 0) return `${name}: ${summary.failed} failed`;
  if (summary.passed === 0) return `${name}: no test passed`;
  if (summary.ignored > 0) return `${name}: ${summary.ignored} ignored (an ignored test is not a pass; give the file what it needs in TESTS)`;
  return null;
}

/** The `deno test` argv for one file. */
export function testArgs(name, entry, fixtures, lock) {
  return [
    "test", "--no-config", "--frozen", `--lock=${entry.lock ? entry.lock(fixtures) : lock}`, "--no-prompt",
    ...(entry.net ? [] : ["--cached-only"]),
    "--allow-all",
    ...(entry.net ? [] : ["--deny-net"]),
    path.join(ADAPTERS, name),
    ...(entry.args ? ["--", ...entry.args(fixtures)] : []),
  ];
}

/** One deno process may take this long; a stalled registry fetch then fails naming its command, not the job's timeout. */
export const PROCESS_TIMEOUT_MS = 6 * 60 * 1000;
/** Fixture preparation reaches public registries: a transient error there is retried, a lasting one fails. */
export const PREPARE_ATTEMPTS = 3;

/** Parses `node --test`'s summary lines (`ℹ tests N`, `ℹ pass N`, `ℹ fail N`, `ℹ skipped N`, `ℹ todo N`). */
export function parseNodeSummary(output) {
  const clean = String(output).replace(/\x1b\[[0-9;]*m/g, "");
  const match = (label) => clean.match(new RegExp(`^[ℹ#] ${label} (\\d+)$`, "m"));
  const pass = match("pass");
  const fail = match("fail");
  if (!pass || !fail) return null;
  const skipped = match("skipped");
  const todo = match("todo");
  return {
    passed: Number(pass[1]),
    failed: Number(fail[1]),
    skipped: Number(skipped?.[1] ?? 0) + Number(todo?.[1] ?? 0),
  };
}

/** Verdict for a `node --test` adapter file: clean exit, >= 1 passed, 0 failed/skipped/todo. */
export function nodeVerdict(name, status, output) {
  const summary = parseNodeSummary(output);
  if (status !== 0) return `${name}: node --test exited ${status}`;
  if (!summary) return `${name}: no node --test summary in the output`;
  if (summary.failed > 0) return `${name}: ${summary.failed} failed`;
  if (summary.passed === 0) return `${name}: no test passed`;
  if (summary.skipped > 0) return `${name}: ${summary.skipped} skipped (a skipped test is not a pass)`;
  return null;
}

/** Runs deno to completion or to PROCESS_TIMEOUT_MS. The command is logged before it starts. */
export function run(deno, args, env, log, spawn = spawnSync, timeout = PROCESS_TIMEOUT_MS) {
  log(`$ ${path.basename(deno)} ${args.join(" ")}`);
  const result = spawn(deno, args, { encoding: "utf8", env, maxBuffer: 1 << 28, timeout, killSignal: "SIGKILL" });
  const output = `${result.stdout ?? ""}${result.stderr ?? ""}`;
  if (result.error?.code === "ETIMEDOUT" || (result.signal === "SIGKILL" && result.status === null)) {
    return { status: 1, output, timedOut: true };
  }
  if (result.error) throw result.error;
  return { status: result.status ?? 1, output, timedOut: false };
}

/**
 * Runs a preparation step, up to `attempts` times; throws naming the step when the last attempt fails.
 * `output`, when given, is the directory the step writes: emptied before each attempt, so a retry never
 * starts from a partial download.
 */
export function must(deno, args, env, log, what, { attempts = 1, output, spawn = spawnSync, timeout = PROCESS_TIMEOUT_MS } = {}) {
  let last;
  for (let attempt = 1; attempt <= attempts; attempt++) {
    if (output) {
      fs.rmSync(output, { recursive: true, force: true });
      fs.mkdirSync(output, { recursive: true });
    }
    last = run(deno, args, env, log, spawn, timeout);
    if (last.status === 0) return last.output;
    log(last.output);
    if (attempt < attempts) log(`${what}: attempt ${attempt} of ${attempts} failed, retrying`);
  }
  throw new Error(`${what} failed${last.timedOut ? ` (timed out after ${timeout / 60000} min)` : ""} after ${attempts} attempt(s)`);
}

/** The image build's preparation, into `root`: what /opt/deno-cache and /opt/elitea-wheels hold, and the test profiles. */
export function prepare(deno, root, env, log) {
  const retry = { attempts: PREPARE_ATTEMPTS };
  const lock = path.join(ADAPTERS, "deno.lock");
  const f = {
    wheels: path.join(root, "wheels"),
    profileWheels: path.join(root, "profile-wheels"),
    bundle: path.join(root, "bundle"),
    scratch: path.join(root, "scratch"),
    javascriptLock: path.join(root, "javascript-profile", "deno.lock"),
  };
  for (const dir of [f.wheels, f.profileWheels, f.bundle, f.scratch, path.dirname(f.javascriptLock)]) fs.mkdirSync(dir, { recursive: true });
  const net = "--allow-net=cdn.jsdelivr.net,pypi.org,files.pythonhosted.org";
  const files = fs.readdirSync(ADAPTERS).filter((name) => name.endsWith(".mjs") && !NODE_ONLY_ADAPTERS.has(name)).map((name) => path.join(ADAPTERS, name));
  must(deno, ["cache", "--no-config", "--frozen", `--lock=${lock}`, ...files], env, log, "deno cache of the adapters", retry);
  const preload = (cache, profile) =>
    must(deno, ["run", "--no-config", "--frozen", `--lock=${lock}`, "--no-prompt", "--allow-read", `--allow-write=${cache}`, "--allow-env=NODE_DEBUG", net, path.join(ADAPTERS, "preload.mjs"), cache, profile], env, log, `preload into ${cache}`, { ...retry, output: cache });
  // The base cache from the image's own profile, and the approved test profile.
  preload(f.wheels, path.join(ADAPTERS, "python-packages.json"));
  const profile = path.join(root, "python-test-profile.json");
  fs.writeFileSync(profile, JSON.stringify(PYTHON_TEST_PROFILE));
  preload(f.profileWheels, profile);
  // A prepared Python bundle and its recorded digest.
  const source = path.join(root, "bundle-source.py");
  fs.writeFileSync(source, BUNDLE_SOURCE);
  const bundle = JSON.parse(
    must(deno, ["run", "--no-config", "--frozen", `--lock=${lock}`, "--no-prompt", "--allow-read", `--allow-write=${f.bundle}`, "--allow-env=NODE_DEBUG", net, path.join(ADAPTERS, "prepare_python_code.mjs"), f.bundle, source], env, log, "Python bundle preparation", { ...retry, output: f.bundle })
      .trim().split("\n").at(-1),
  );
  f.digest = bundle.digest;
  // The npm test profile: the image build's two steps against a copy of the lock, which only they may extend.
  const js = path.dirname(f.javascriptLock);
  fs.copyFileSync(lock, f.javascriptLock);
  const profileFile = path.join(js, "javascript-packages.json");
  fs.writeFileSync(profileFile, JSON.stringify(JAVASCRIPT_TEST_PROFILE));
  const dependencies = path.join(js, "javascript-dependencies.mjs");
  must(deno, ["run", "--no-config", "--no-prompt", "--deny-net", `--allow-read=${js}`, `--allow-write=${js}`, path.join(ADAPTERS, "prepare_javascript.mjs"), profileFile, dependencies], env, log, "npm test profile module");
  must(deno, ["cache", "--no-config", "--node-modules-dir=none", "--frozen=false", `--lock=${f.javascriptLock}`, dependencies, ...files], env, log, "npm test profile cache", retry);
  return f;
}

export function main(argv = process.argv.slice(2), env = process.env, log = console.log, err = console.error) {
  const version = denoVersion(fs.readFileSync(CONTAINERFILE, "utf8"));
  if (argv.includes("--deno-version")) {
    log(version);
    if (env.GITHUB_OUTPUT) fs.appendFileSync(env.GITHUB_OUTPUT, `version=${version}\n`);
    return 0;
  }
  const errors = planErrors(fs.readdirSync(ADAPTERS));
  if (errors.length) {
    for (const e of errors) err(`::error::${e}`);
    return 1;
  }
  const deno = env.DENO || "deno";
  const reported = must(deno, ["--version"], env, log, "deno --version");
  if (!reported.startsWith(`deno ${version} `)) {
    err(`::error::deno is ${reported.split("\n")[0]}; the code-runner image pins ${version}`);
    return 1;
  }
  const root = fs.mkdtempSync(path.join(env.RUNNER_TEMP || os.tmpdir(), "code-runner-adapters-"));
  try {
    return runAll(deno, root, env, log, err);
  } catch (error) {
    err(`::error::${error.message}`);
    return 1;
  } finally {
    // The fixtures hold a full Deno cache and wheel caches; KEEP_ADAPTER_FIXTURES keeps them to debug a run.
    if (env.KEEP_ADAPTER_FIXTURES) log(`fixtures kept in ${root}`);
    else fs.rmSync(root, { recursive: true, force: true });
  }
}

function runAll(deno, root, env, log, err) {
  const childEnv = { ...env, DENO_DIR: path.join(root, "deno-cache"), NO_COLOR: "1" };
  const fixtures = prepare(deno, root, childEnv, log);
  const lock = path.join(ADAPTERS, "deno.lock");
  const failures = [];
  for (const [name, entry] of Object.entries(TESTS)) {
    log(`::group::${name}`);
    const isNode = entry.runner === "node";
    const { status, output, timedOut } = isNode
      ? run(process.execPath, ["--test", path.join(ADAPTERS, name)], env, log)
      : run(deno, testArgs(name, entry, fixtures, lock), { ...childEnv, ...(entry.env ? entry.env(fixtures) : {}) }, log);
    log(output);
    log("::endgroup::");
    const why = timedOut
      ? `${name}: timed out after ${PROCESS_TIMEOUT_MS / 60000} min`
      : isNode
        ? nodeVerdict(name, status, output)
        : verdict(name, status, output);
    if (why) failures.push(why);
  }
  for (const f of failures) err(`::error::${f}`);
  log(`${Object.keys(TESTS).length - failures.length} of ${Object.keys(TESTS).length} adapter test files passed`);
  return failures.length ? 1 : 0;
}

if (isEntrypoint(import.meta.url)) process.exit(main());
