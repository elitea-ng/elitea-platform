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

// Renders CAP_TEMPLATE as lodash `template` does for "<% stmts %><%= expr %>".
function render(tpl, context, env) {
  const m = /^<%([\s\S]*)%><%=([\s\S]*)%>$/.exec(tpl);
  assert.ok(m, "the template is one evaluate block and one interpolate block");
  const fn = new Function("nextRelease", "lastRelease", "process", `${m[1]}; return (${m[2]});`);
  return fn(context.nextRelease, context.lastRelease, { env });
}

test(".releaserc.json releaseBodyTemplate is CAP_TEMPLATE", () => {
  const rc = JSON.parse(fs.readFileSync(path.join(ROOT, ".releaserc.json"), "utf8"));
  const gh = rc.plugins.find((p) => Array.isArray(p) && p[0] === "@semantic-release/github");
  assert.equal(gh[1].releaseBodyTemplate, c.CAP_TEMPLATE);
});

test("the stable template cuts exactly as cap() does", () => {
  const env = { GITHUB_SERVER_URL: "https://github.com", GITHUB_REPOSITORY: "o/r" };
  const cases = [
    [notes(10), { gitTag: "v7.10.0" }],
    [notes(5000), { gitTag: "v7.10.0" }],
    [notes(5000), {}],
    [`${notes(3000)}\n\n### Bug Fixes\n\n${notes(3000)}`, { gitTag: "v7.10.0" }],
    ["x".repeat(150000), { gitTag: "v7.10.0" }],
  ];
  for (const [body, lastRelease] of cases) {
    const compare = lastRelease.gitTag ? `https://github.com/o/r/compare/${lastRelease.gitTag}...v7.11.0` : "";
    const want = c.cap(body, { compare }).body;
    assert.equal(render(c.CAP_TEMPLATE, { nextRelease: { notes: body, gitTag: "v7.11.0" }, lastRelease }, env), want);
  }
});

test("a first release, or no Actions environment, gets no compare link", () => {
  const out = render(c.CAP_TEMPLATE, { nextRelease: { notes: notes(5000), gitTag: "v1.0.0" }, lastRelease: {} }, {});
  assert.ok(out.length <= c.BUDGET);
  assert.doesNotMatch(out, /compare\//);
});

test("a cut never ends on a section heading", () => {
  const body = `${notes(2700)}\n\n### Bug Fixes\n\n${notes(3000)}`;
  for (const budget of [c.BUDGET, 50000, 20000]) {
    const out = c.cap(body, { budget }).body;
    const head = out.split("\n\n_…and")[0];
    assert.doesNotMatch(head.split("\n").at(-1), /^#|^\s*$/);
  }
});

test("one line longer than the budget, or a link longer than it, still fits", () => {
  for (const [body, compare, budget] of [["y".repeat(200000), "https://x/compare/a...b", c.BUDGET], [notes(200), `https://x/${"p".repeat(500)}`, 300], [notes(200), "https://x", 40]]) {
    const out = c.cap(body, { budget, compare }).body;
    assert.ok(out.length <= budget, `${out.length} > ${budget}`);
  }
});

function execNode(args) {
  return execFileSync(process.execPath, args, { encoding: "utf8" });
}
