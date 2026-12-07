// node --test scripts/ci/check-signal-producer-paths.test.mjs (run by no-binaries.yml)
import assert from "node:assert/strict";
import fs from "node:fs";
import { test } from "node:test";

import { check, PRODUCERS_FILE, representative } from "./check-signal-producer-paths.mjs";
import { TIERS_FILE } from "./tier-changes.mjs";

const tiers = (paths) => ({ jobs: { "ci-go": { tier: "fast", paths } } });
const producers = (paths) => ({ job: "ci-go", producers: [{ name: "gateway", paths }] });

test("a covered producer path passes", () => {
  assert.deepEqual(check(producers(["services/gw/internal/signalpub/**"]), tiers(["services/gw/internal/signalpub/**"])), []);
  assert.deepEqual(check(producers(["services/gw/internal/guardrail/signal.go"]), tiers(["services/gw/**"])), []);
});

test("a producer path the journey job's filter does not cover fails, naming it", () => {
  const errors = check(producers(["services/worker/src/signals/**"]), tiers(["services/elitea-main/**"]));
  assert.equal(errors.length, 1);
  assert.match(errors[0], /worker\/src\/signals/);
  assert.match(errors[0], /ci-go/);
});

test("a negated filter entry that excludes the producer fails", () => {
  const errors = check(producers(["services/gw/internal/signalpub/**"]), tiers(["services/gw/**", "!services/gw/internal/signalpub/**"]));
  assert.equal(errors.length, 1);
});

test("a missing job, an empty producer or a negated listed path fails", () => {
  assert.match(check({ job: "ci-nope", producers: [] }, tiers(["a/**"])).join(), /no path list/);
  assert.match(check({ producers: [] }, tiers(["a/**"])).join(), /no "job"/);
  assert.match(check({ job: "ci-go", producers: [{ name: "x", paths: [] }] }, tiers(["a/**"])).join(), /lists no paths/);
  assert.match(check(producers(["!a/b"]), tiers(["a/**"])).join(), /not a repository path/);
});

test("representative files stand for globs", () => {
  assert.equal(representative("a/b/**"), "a/b/x.go");
  assert.equal(representative("a/**/c.go"), "a/x/c.go");
  assert.equal(representative("a/*.go"), "a/x.go");
  assert.equal(representative("a/b.go"), "a/b.go");
});

test("the repository's registered producers are covered by the journey's job", () => {
  const got = check(JSON.parse(fs.readFileSync(PRODUCERS_FILE, "utf8")), JSON.parse(fs.readFileSync(TIERS_FILE, "utf8")));
  assert.deepEqual(got, []);
});
