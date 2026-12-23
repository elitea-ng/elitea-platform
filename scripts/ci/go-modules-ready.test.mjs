// Scenarios for go-modules-ready.mjs: the retry the jobs had, over a load that needs no zips.

import assert from "node:assert/strict";
import { test } from "node:test";

import { ATTEMPTS, LIST_ARGS, main, ready } from "./go-modules-ready.mjs";

const quiet = () => {};

test("it loads the packages (not a download), so a cache without module zips costs no fetch", () => {
  const calls = [];
  const run = (cmd, args, opts) => (calls.push([cmd, args, opts.cwd]), { status: 0 });
  assert.equal(ready({ dir: "/m" }, { run, out: quiet, err: quiet, sleep: quiet }), true);
  assert.deepEqual(calls, [["go", LIST_ARGS, "/m"]]);
  assert.deepEqual(LIST_ARGS, ["list", "-deps", "-test", "./..."]);
});

test("a failed load is retried with a 10/20/30 s backoff and fails after four tries, naming the directory", () => {
  const waits = [];
  const errors = [];
  let n = 0;
  const flaky = () => ((n += 1), { status: n < 3 ? 1 : 0, stderr: "stream error: INTERNAL_ERROR" });
  assert.equal(ready({ dir: "/m" }, { run: flaky, out: quiet, err: quiet, sleep: (s) => waits.push(s) }), true);
  assert.deepEqual(waits, [10, 20]);
  waits.length = 0;
  n = 0;
  assert.equal(ready({ dir: "/m" }, { run: () => ((n += 1), { status: 1, stderr: "x" }), out: quiet, err: (m) => errors.push(m), sleep: (s) => waits.push(s) }), false);
  assert.equal(n, ATTEMPTS);
  assert.deepEqual(waits, [10, 20, 30]);
  assert.match(errors.join(), /failed 4 times in \/m/);
});

test("the environment of the caller (GOWORK=off) reaches go", () => {
  let seen;
  ready({ dir: "/m", env: { GOWORK: "off" } }, { run: (c, a, o) => ((seen = o.env), { status: 0 }), out: quiet, err: quiet, sleep: quiet });
  assert.equal(seen.GOWORK, "off");
});

test("main exits 0 or 1", () => {
  assert.equal(main(["/m"], { run: () => ({ status: 0 }), out: quiet, err: quiet, sleep: quiet }), 0);
  assert.equal(main(["/m"], { run: () => ({ status: 1 }), out: quiet, err: quiet, sleep: quiet }), 1);
});
