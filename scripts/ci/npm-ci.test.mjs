// Scenarios for npm-ci.mjs: a silently skipped native package counts as a failed install.

import assert from "node:assert/strict";
import { test } from "node:test";

import { currentPlatform, install, missingPlatformPackages } from "./npm-ci.mjs";

const LINUX = { os: "linux", cpu: "x64", libc: "glibc" };
const LOCK = {
  packages: {
    "": {},
    "node_modules/typescript": {},
    "node_modules/ts-linux-x64": { optional: true, os: ["linux"], cpu: ["x64"] },
    "node_modules/ts-linux-arm64": { optional: true, os: ["linux"], cpu: ["arm64"] },
    "node_modules/ts-darwin-arm64": { optional: true, os: ["darwin"], cpu: ["arm64"] },
    "node_modules/rollup-gnu": { optional: true, os: ["linux"], cpu: ["x64"], libc: ["glibc"] },
    "node_modules/rollup-musl": { optional: true, os: ["linux"], cpu: ["x64"], libc: ["musl"] },
    "node_modules/not-windows": { devOptional: true, os: ["!win32"] },
    "node_modules/pure-optional": { optional: true },
  },
};

function record(statuses, absences) {
  const seen = { sleeps: [], lines: [], runs: 0 };
  const code = install({
    run: () => statuses[seen.runs++],
    missing: () => absences.shift() ?? [],
    sleep: (ms) => seen.sleeps.push(ms),
    log: (line) => seen.lines.push(line),
  });
  return { code, ...seen };
}

test("only packages for this platform are required", () => {
  assert.deepEqual(missingPlatformPackages(LOCK, LINUX, () => false), ["node_modules/ts-linux-x64", "node_modules/rollup-gnu", "node_modules/not-windows"]);
  assert.deepEqual(missingPlatformPackages(LOCK, LINUX, () => true), []);
  assert.deepEqual(missingPlatformPackages(LOCK, { os: "win32", cpu: "x64", libc: null }, () => false), []);
});

test("a skipped package is installed by the next attempt", () => {
  const got = record([0, 0], [["node_modules/ts-linux-x64"], []]);
  assert.equal(got.code, 0);
  assert.equal(got.runs, 2);
  assert.match(got.lines[0], /^::warning::npm ci attempt 1 left out node_modules\/ts-linux-x64/);
});

test("a failed install is retried, then the step fails", () => {
  const got = record([1, 1, 1], []);
  assert.equal(got.code, 1);
  assert.deepEqual(got.sleeps, [20_000, 40_000]);
  assert.match(got.lines.at(-1), /^::error::npm ci failed with exit code 1, after 3 attempts/);
});

test("a package that stays away fails the step", () => {
  const gone = ["node_modules/ts-linux-x64"];
  assert.equal(record([0, 0, 0], [gone, gone, gone]).code, 1);
});

test("this machine has a name in lockfile words", () => {
  assert.equal(currentPlatform().os, process.platform);
});
