// node --test scripts/ci/next-prerelease-version.test.mjs (run by no-binaries.yml)
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { test } from "node:test";

import { bump, commitType, compute, configDrift, lastStableTag, notes, releaseType } from "./next-prerelease-version.mjs";

test("a feat with comma-separated scopes is a minor", () => {
  assert.equal(commitType("feat(main,gateway): verify the desktop assembler signature (#3452)"), "minor");
});

test("fix and perf are patches, other types release nothing", () => {
  assert.equal(commitType("fix(web,main): agent editor mentions (#3450)"), "patch");
  assert.equal(commitType("perf: faster"), "patch");
  assert.equal(commitType("ci(rust): fetch git dependencies with the git CLI (#3415)"), "none");
  assert.equal(commitType("docs: words"), "none");
  assert.equal(commitType("Merge branch 'x'"), "none");
});

test("a breaking header or footer is a major", () => {
  assert.equal(commitType("feat(api)!: drop v1"), "major");
  assert.equal(commitType("fix: x\n\nBREAKING CHANGE: the y field is gone"), "major");
  assert.equal(commitType("chore: x\n\nBREAKING-CHANGE: z"), "major");
});

test("a revert is a patch and a skip marker releases nothing", () => {
  assert.equal(commitType('Revert "feat: x"\n\nThis reverts commit abc123.'), "patch");
  assert.equal(commitType("feat: x [skip release]"), "none");
});

test("the highest type wins", () => {
  assert.equal(releaseType(["ci: a", "fix: b", "feat: c", "docs: d"]), "minor");
  assert.equal(releaseType(["ci: a"]), "none");
  assert.equal(releaseType([]), "none");
});

test("bump follows the type and previews the next patch for none", () => {
  assert.equal(bump("7.10.0", "minor"), "7.11.0");
  assert.equal(bump("7.10.0", "major"), "8.0.0");
  assert.equal(bump("7.10.0", "patch"), "7.10.1");
  assert.equal(bump("7.10.0", "none"), "7.10.1");
  assert.throws(() => bump("7.10", "minor"), /not X\.Y\.Z/);
});

test("the last stable tag is the highest vX.Y.Z, pre-releases ignored", () => {
  assert.equal(lastStableTag(["v7.9.0", "v7.10.0", "v7.11.0-nightly.20261208.565", "v7.2.0", ""]), "v7.10.0");
  assert.equal(lastStableTag(["v7.11.0-dev.3"]), null);
});

test("compute reads only local git, whatever the remote holds", () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "next-version-"));
  const run = (...args) => execFileSync("git", args, { cwd: dir, encoding: "utf8" });
  try {
    run("init", "-q");
    run("config", "user.email", "ci@example.invalid");
    run("config", "user.name", "ci");
    run("commit", "-q", "--allow-empty", "-m", "feat: first");
    run("tag", "v7.10.0");
    run("commit", "-q", "--allow-empty", "-m", "fix(web,main): a fix (#1)");
    run("commit", "-q", "--allow-empty", "-m", "feat(main,gateway): a feature (#2)");
    run("tag", "v7.11.0-nightly.20261208.565");
    run("commit", "-q", "--allow-empty", "-m", "ci: a ci change");
    const result = compute(dir);
    assert.deepEqual(result, {
      version: "7.11.0",
      type: "minor",
      last: "7.10.0",
      commits: 3,
      releasable: ["feat(main,gateway): a feature (#2)", "fix(web,main): a fix (#1)"],
    });
    const text = notes(result);
    assert.match(text, /^Version computed from 3 commit\(s\) since v7\.10\.0/);
    assert.match(text, /^- feat\(main,gateway\): a feature \(#2\)$/m);
    assert.doesNotMatch(text, /ci: a ci change/);
  } finally {
    fs.rmSync(dir, { recursive: true, force: true });
  }
});

test("no releasable commit writes no notes", () => {
  assert.equal(notes({ type: "none", last: "7.10.0", commits: 2, releasable: [] }), "");
});

test("the repository's .releaserc.json is the preset these rules copy", () => {
  const releaserc = JSON.parse(fs.readFileSync(new URL("../../.releaserc.json", import.meta.url), "utf8"));
  assert.deepEqual(configDrift(releaserc), []);
});

test("a release config these rules do not model is reported", () => {
  const analyzer = (options) => ({ plugins: [["@semantic-release/commit-analyzer", options]] });
  assert.match(configDrift(analyzer({ preset: "conventionalcommits", releaseRules: [] })).join(), /releaseRules/);
  assert.match(configDrift(analyzer({ preset: "angular" })).join(), /preset is "angular"/);
  assert.match(configDrift({ plugins: [] }).join(), /no @semantic-release\/commit-analyzer/);
});
