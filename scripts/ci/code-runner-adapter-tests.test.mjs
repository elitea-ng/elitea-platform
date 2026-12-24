// Scenarios for code-runner-adapter-tests.mjs (#3669): the Deno pin it reads, the file plan it refuses to
// leave incomplete, and the verdict that never counts a skipped or ignored test as a pass.

import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { test } from "node:test";

import * as runner from "./code-runner-adapter-tests.mjs";

const DIGEST = "a".repeat(64);

test("reads the one pinned Deno stage of the code-runner Containerfile", () => {
  assert.equal(runner.denoVersion(`FROM x AS y\nFROM denoland/deno:bin-2.5.4@sha256:${DIGEST} AS deno\n`), "2.5.4");
  assert.match(runner.denoVersion(fs.readFileSync(runner.CONTAINERFILE, "utf8")), /^\d+\.\d+\.\d+$/);
});

test("refuses an unpinned, missing or doubled Deno stage", () => {
  assert.throws(() => runner.denoVersion("FROM denoland/deno:bin-2.5.4 AS deno\n"), /found 0/);
  assert.throws(() => runner.denoVersion("FROM python:3.12\n"), /found 0/);
  const stage = `FROM denoland/deno:bin-2.5.4@sha256:${DIGEST} AS deno\n`;
  assert.throws(() => runner.denoVersion(stage + stage), /found 2/);
});

test("every adapter test file in the tree has an entry, and every entry a file", () => {
  assert.deepEqual(runner.planErrors(fs.readdirSync(runner.ADAPTERS)), []);
});

test("a new test file without an entry, or an entry without a file, fails the plan", () => {
  const tests = { "a_test.mjs": {}, "gone_test.mjs": {} };
  const errors = runner.planErrors(["a_test.mjs", "new_test.mjs", "a.mjs"], tests, 1);
  assert.equal(errors.length, 2);
  assert.match(errors[0], /new_test\.mjs has no entry/);
  assert.match(errors[1], /gone_test\.mjs, which is not in the adapters directory/);
});

test("finding fewer files than the floor fails the plan", () => {
  assert.match(runner.planErrors([], {}, 1)[0], /fewer than the floor/);
});

test("parses deno test's summary line, with or without colour", () => {
  assert.deepEqual(runner.parseSummary("x ... ok\n\nok | 3 passed | 0 failed (53ms)\n"), { ok: true, passed: 3, failed: 0, ignored: 0 });
  assert.deepEqual(runner.parseSummary("\x1b[0m\x1b[32mok\x1b[0m | 11 passed | 0 failed | 3 ignored \x1b[0m(2s)\n"), { ok: true, passed: 11, failed: 0, ignored: 3 });
  assert.deepEqual(runner.parseSummary("FAILED | 1 passed | 2 failed (395ms)\n"), { ok: false, passed: 1, failed: 2, ignored: 0 });
  assert.equal(runner.parseSummary("error: Module not found\n"), null);
});

test("only a clean exit with passed tests and none ignored is a pass", () => {
  assert.equal(runner.verdict("a", 0, "ok | 2 passed | 0 failed (1ms)"), null);
  assert.match(runner.verdict("a", 1, "FAILED | 1 passed | 1 failed (1ms)"), /exited 1/);
  assert.match(runner.verdict("a", 0, "ok | 2 passed | 0 failed | 1 ignored (1ms)"), /1 ignored/);
  assert.match(runner.verdict("a", 0, "ok | 0 passed | 0 failed (1ms)"), /no test passed/);
  assert.match(runner.verdict("a", 0, "nothing"), /no deno test summary/);
});

test("node --test verdict requires clean exit, passed tests, and none skipped or todo", () => {
  assert.equal(runner.nodeVerdict("n", 0, "ℹ tests 2\nℹ pass 2\nℹ fail 0\nℹ skipped 0\nℹ todo 0\n"), null);
  assert.match(runner.nodeVerdict("n", 1, "ℹ tests 2\nℹ pass 1\nℹ fail 1\nℹ skipped 0\nℹ todo 0\n"), /exited 1/);
  assert.match(runner.nodeVerdict("n", 0, "ℹ tests 2\nℹ pass 1\nℹ fail 0\nℹ skipped 1\nℹ todo 0\n"), /1 skipped/);
  assert.match(runner.nodeVerdict("n", 0, "ℹ tests 1\nℹ pass 0\nℹ fail 0\nℹ skipped 0\nℹ todo 1\n"), /no test passed/);
  assert.match(runner.nodeVerdict("n", 0, "nothing"), /no node --test summary/);
});

test("offline files run cached-only with the network denied; native preparation alone reaches registries", () => {
  const fixtures = { bundle: "/b", digest: DIGEST, wheels: "/w", scratch: "/s", javascriptLock: "/j/deno.lock", profileWheels: "/p" };
  const offline = runner.testArgs("python_bundle_test.mjs", runner.TESTS["python_bundle_test.mjs"], fixtures, "/lock");
  assert.ok(offline.includes("--deny-net") && offline.includes("--cached-only") && offline.includes("--lock=/lock"));
  assert.deepEqual(offline.slice(-3), ["--", "/b", DIGEST]);
  const packages = runner.testArgs("javascript_packages_test.mjs", runner.TESTS["javascript_packages_test.mjs"], fixtures, "/lock");
  assert.ok(packages.includes("--lock=/j/deno.lock") && packages.includes("--deny-net"));
  const native = runner.testArgs("prepare_javascript_code_test.mjs", runner.TESTS["prepare_javascript_code_test.mjs"], fixtures, "/lock");
  assert.ok(!native.includes("--deny-net") && native.at(-1) === "--native");
  const reaching = Object.entries(runner.TESTS).filter(([, entry]) => entry.net).map(([name]) => name);
  assert.deepEqual(reaching, ["prepare_javascript_code_test.mjs"]);
});

/** A spawnSync stand-in that answers each call from `results` in turn and records the calls. */
function fakeSpawn(results) {
  const calls = [];
  const spawn = (cmd, args, options) => {
    calls.push({ cmd, args, options });
    return results[Math.min(calls.length, results.length) - 1];
  };
  return { spawn, calls };
}
const quiet = () => {};

test("a deno process that runs past the timeout is reported as timed out, killed with SIGKILL", () => {
  const { spawn, calls } = fakeSpawn([{ status: null, signal: "SIGKILL", stdout: "", stderr: "", error: Object.assign(new Error("t"), { code: "ETIMEDOUT" }) }]);
  const result = runner.run("deno", ["test", "x"], {}, quiet, spawn, 1000);
  assert.deepEqual([result.status, result.timedOut], [1, true]);
  assert.deepEqual([calls[0].options.timeout, calls[0].options.killSignal], [1000, "SIGKILL"]);
});

test("the command is logged before the process runs", () => {
  const order = [];
  const spawn = () => (order.push("spawn"), { status: 0, stdout: "", stderr: "" });
  runner.run("deno", ["test", "x"], {}, (line) => order.push(line), spawn);
  assert.deepEqual(order, ["$ deno test x", "spawn"]);
});

test("a preparation step is retried into an emptied directory, and fails naming the step after the last attempt", () => {
  const out = fs.mkdtempSync(path.join(os.tmpdir(), "adapter-must-"));
  try {
    fs.writeFileSync(path.join(out, "partial.whl"), "x");
    const seen = [];
    const spawn = () => (seen.push(fs.readdirSync(out).length), { status: 1, stdout: "", stderr: "registry 503" });
    assert.throws(() => runner.must("deno", ["run"], {}, quiet, "preload into w", { attempts: 3, output: out, spawn }), /preload into w failed after 3 attempt\(s\)/);
    assert.deepEqual(seen, [0, 0, 0]);
    const ok = fakeSpawn([{ status: 1, stdout: "", stderr: "" }, { status: 0, stdout: "done", stderr: "" }]);
    assert.equal(runner.must("deno", ["run"], {}, quiet, "step", { attempts: 3, spawn: ok.spawn }), "done");
    assert.equal(ok.calls.length, 2);
  } finally {
    fs.rmSync(out, { recursive: true, force: true });
  }
});
