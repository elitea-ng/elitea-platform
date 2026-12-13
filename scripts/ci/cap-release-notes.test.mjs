// Tests for scripts/ci/cap-release-notes.mjs: a release body stays under GitHub's limit.

import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

import * as c from "./cap-release-notes.mjs";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..", "..");

const line = (i) => `    * **web:** change number ${i} ([#${i}](https://github.com/o/r/issues/${i})) ([abc${i}](https://github.com/o/r/commit/abc${i}))`;
const notes = (n) => ["## 7.11.0", "", "### Features", "", ...Array.from({ length: n }, (_, i) => line(i))].join("\n");

test("a body within the budget is returned unchanged", () => {
  const body = notes(10);
  assert.deepEqual(c.cap(body), { body, capped: false });
  assert.deepEqual(c.cap(""), { body: "", capped: false });
});

test("a body over the budget fits it, cut at a whole line", () => {
  const body = notes(5000);
  assert.ok(body.length > c.GITHUB_LIMIT);
  const { body: out, capped } = c.cap(body, { compare: "https://github.com/o/r/compare/v1.0.0...abc" });
  assert.equal(capped, true);
  assert.ok(out.length <= c.BUDGET, `${out.length} > ${c.BUDGET}`);
  const kept = out.split("\n\n_…and")[0].split("\n");
  for (const l of kept) assert.ok(body.split("\n").includes(l), `not a whole input line: ${l}`);
});

test("the closing line counts what was left out and links the full list", () => {
  const body = notes(5000);
  const { body: out } = c.cap(body, { compare: "https://github.com/o/r/compare/v1.0.0...abc" });
  const keptItems = out.split("\n").filter((l) => l.startsWith("    * ")).length;
  const omitted = Number(/_…and (\d+) more line/.exec(out)[1]);
  assert.equal(keptItems + omitted, 5000);
  assert.match(out, /the full list: https:\/\/github\.com\/o\/r\/compare\/v1\.0\.0\.\.\.abc_\n$/);
});

test("a small budget still never goes over", () => {
  for (const budget of [300, 1000, 4096]) {
    const { body } = c.cap(notes(200), { budget, compare: "https://x/compare/a...b" });
    assert.ok(body.length <= budget, `budget ${budget}: ${body.length}`);
  }
});

test("the budget leaves room under GitHub's limit for the appended sections", () => {
  assert.ok(c.BUDGET <= c.GITHUB_LIMIT - 20000);
});

test("the CLI rewrites the file in place and reports whether it cut", () => {
  const dir = fs.mkdtempSync(path.join(fs.realpathSync(process.env.RUNNER_TEMP || "/tmp"), "cap-notes-"));
  const file = path.join(dir, "notes.md");
  fs.writeFileSync(file, notes(5000));
  const out = execNode([path.join(ROOT, "scripts/ci/cap-release-notes.mjs"), file, "--compare", "https://x/compare/a...b"]);
  assert.equal(out.trim(), "capped=true");
  assert.ok(fs.readFileSync(file, "utf8").length <= c.BUDGET);
  fs.rmSync(dir, { recursive: true, force: true });
});

test("the stable release template in .releaserc.json uses the same budget", () => {
  const rc = JSON.parse(fs.readFileSync(path.join(ROOT, ".releaserc.json"), "utf8"));
  const gh = rc.plugins.find((p) => Array.isArray(p) && p[0] === "@semantic-release/github");
  const tpl = gh[1].releaseBodyTemplate;
  assert.match(tpl, new RegExp(`const budget = ${c.BUDGET};`));
  // Rendered the way lodash.template renders it (an interpolate tag over a
  // scope with nextRelease and lastRelease), on a body over the limit.
  const render = (nextRelease, lastRelease) => {
    const js = tpl.replace(/^<%([\s\S]*?)%><%=([\s\S]*)%>$/, (_, stmts, expr) => `${stmts}; return (${expr});`);
    return new Function("nextRelease", "lastRelease", js)(nextRelease, lastRelease);
  };
  const big = notes(5000);
  const out = render({ notes: big, gitTag: "v7.11.0" }, { gitTag: "v7.10.0" });
  assert.ok(out.length <= c.BUDGET, `${out.length}`);
  assert.match(out, /compare\/v7\.10\.0\.\.\.v7\.11\.0_\n$/);
  const small = notes(10);
  assert.equal(render({ notes: small, gitTag: "v7.11.0" }, { gitTag: "v7.10.0" }), small);
});

function execNode(args) {
  return execFileSync(process.execPath, args, { encoding: "utf8" });
}
