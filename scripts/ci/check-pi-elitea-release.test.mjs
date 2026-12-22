import assert from "node:assert/strict";
import { test } from "node:test";
import { checkRelease } from "./check-pi-elitea-release.mjs";

const good = () => ({
  pkg: { version: "0.2.0", files: ["index.ts", "CHANGELOG.md"] },
  lock: { version: "0.2.0", packages: { "": { version: "0.2.0" } } },
  changelog: "# Changelog\n\n## 0.2.0 - 2026-12-21\n\n- x\n\n## 0.1.0\n",
});

test("consistent state passes", () => assert.deepEqual(checkRelease(good()), []));

test("a lockfile that lags the bump fails", () => {
  const s = good();
  s.lock.version = "0.1.0";
  s.lock.packages[""].version = "0.1.0";
  assert.equal(checkRelease(s).length, 2);
});

test("a changelog without the new version fails", () => {
  const s = good();
  s.changelog = "## 0.1.0\n";
  assert.match(checkRelease(s)[0], /not 0\.2\.0/);
});

test("a missing changelog or files entry fails", () => {
  const s = good();
  s.changelog = undefined;
  s.pkg.files = ["index.ts"];
  assert.equal(checkRelease(s).length, 2);
});

test("a non-semver version fails", () => {
  const s = good();
  s.pkg.version = "latest";
  assert.match(checkRelease(s)[0], /not X\.Y\.Z/);
});

import { compareSemver, parseJson } from "./check-pi-elitea-release.mjs";

const withBase = (over = {}) => ({
  ...good(),
  base: { pkg: { version: "0.1.0", files: ["index.ts"] }, changedFiles: ["src/a.ts"] },
  ...over,
});

test("a src change without a bump fails", () => {
  const s = withBase();
  s.pkg.version = "0.1.0";
  s.lock = { version: "0.1.0", packages: { "": { version: "0.1.0" } } };
  s.changelog = "## 0.1.0 - 2026-12-20\n";
  assert.match(checkRelease(s)[0], /not above the base branch's 0\.1\.0/);
});

test("a change to the shared client core alone, which the package ships, needs a bump", () => {
  const s = withBase();
  s.base.changedFiles = ["core:token-store.ts"];
  s.pkg.version = "0.1.0";
  s.lock = { version: "0.1.0", packages: { "": { version: "0.1.0" } } };
  s.changelog = "## 0.1.0 - 2026-12-20\n";
  assert.match(checkRelease(s)[0], /not above the base branch's 0\.1\.0/);
});

test("a src change with a bump and a dated changelog entry passes", () => {
  const s = withBase();
  s.changelog = "## 0.2.0 - 2026-12-21\n";
  assert.deepEqual(checkRelease(s), []);
});

test("a lockfile-only or devDependency-only change needs no bump", () => {
  const s = withBase();
  s.pkg.version = "0.1.0";
  s.lock = { version: "0.1.0", packages: { "": { version: "0.1.0" } } };
  s.changelog = "## 0.1.0 - 2026-12-20\n";
  s.base.pkg = { ...s.pkg, devDependencies: { a: "1" } };
  s.pkg.devDependencies = { a: "2" };
  s.base.changedFiles = ["package-lock.json", "package.json"];
  assert.deepEqual(checkRelease(s), []);
  s.base.changedFiles = ["package-lock.json"];
  assert.deepEqual(checkRelease(s), []);
});

test("a changed package.json outside devDependencies needs a bump", () => {
  const s = withBase();
  s.pkg.version = "0.1.0";
  s.lock = { version: "0.1.0", packages: { "": { version: "0.1.0" } } };
  s.changelog = "## 0.1.0 - 2026-12-20\n";
  s.base.pkg = { ...s.pkg, peerDependencies: { a: "1" } };
  s.base.changedFiles = ["package.json"];
  assert.equal(checkRelease(s).length, 1);
});

test("a bump whose changelog entry has no date fails", () => {
  const s = withBase();
  s.changelog = "## 0.2.0\n";
  assert.match(checkRelease(s)[0], /no date/);
});

test("semver order, prerelease below release", () => {
  assert.ok(compareSemver("0.10.0", "0.9.9") > 0);
  assert.ok(compareSemver("1.0.0", "1.0.0-rc.1") > 0);
  assert.ok(compareSemver("1.0.0-rc.2", "1.0.0-rc.10") < 0);
  assert.equal(compareSemver("1.2.3", "1.2.3"), 0);
});

test("a conflicted lockfile is a parse error naming the file, not 'missing'", () => {
  const conflicted = '{\n<<<<<<< HEAD\n  "version": "0.1.0"\n=======\n  "version": "0.2.0"\n>>>>>>> x\n}';
  assert.throws(() => parseJson(conflicted, "extensions/pi-elitea/package-lock.json"), /package-lock\.json is not valid JSON.*merge conflict/);
});
