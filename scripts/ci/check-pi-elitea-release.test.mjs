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
