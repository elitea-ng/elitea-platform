import { test } from "node:test";
import assert from "node:assert/strict";
import { check, MIN_CACHE_STAGES, uncleanStages } from "./check-cargo-cache-clean.mjs";

const mount = "RUN --mount=type=cache,target=/usr/local/cargo/registry \\\n    cargo build\n";

test("a cargo cache mount without the setting is refused, in its stage or by inheritance", () => {
  const bare = uncleanStages(`FROM rust AS builder\n${mount}`);
  assert.equal(bare.count, 1);
  assert.equal(bare.problems.length, 1);
  assert.match(bare.problems[0], /stage builder .*RUN at line 2/);

  // Set in a parent stage: inherited.
  const inherited = uncleanStages(
    `FROM rust AS toolchain\nENV CARGO_NET_RETRY=10 \\\n    CARGO_CACHE_AUTO_CLEAN_FREQUENCY=never\nFROM toolchain AS builder\n${mount}`,
  );
  assert.deepEqual(inherited, { count: 1, problems: [] });

  // A sibling stage's setting does not count, and neither does another value.
  assert.equal(uncleanStages(`FROM rust AS a\nENV CARGO_CACHE_AUTO_CLEAN_FREQUENCY=never\nFROM rust AS b\n${mount}`).problems.length, 1);
  assert.equal(uncleanStages(`FROM rust AS a\nENV CARGO_CACHE_AUTO_CLEAN_FREQUENCY="1 day"\n${mount}`).problems.length, 1);
  assert.deepEqual(uncleanStages(`FROM rust AS a\nENV CARGO_CACHE_AUTO_CLEAN_FREQUENCY never\n${mount}`).problems, []);
});

test("other mounts and the git cache are read the right way", () => {
  assert.equal(uncleanStages("FROM rust\nRUN --mount=type=cache,target=/go/pkg/mod go build\n").count, 0);
  assert.equal(uncleanStages("FROM rust\nRUN --mount=type=cache,target=/usr/local/cargo/git,sharing=locked cargo fetch\n").count, 1);
  assert.equal(uncleanStages("FROM rust\nRUN --mount=target=/usr/local/cargo/registry,type=cache cargo fetch\n").count, 1);
  // A comment naming the mount is not a RUN.
  assert.equal(uncleanStages("FROM rust\n# --mount=type=cache,target=/usr/local/cargo/registry\n").count, 0);
});

test("the repository passes", () => {
  const { count, problems } = check(new URL("../..", import.meta.url).pathname);
  assert.deepEqual(problems, []);
  assert.ok(count >= MIN_CACHE_STAGES);
});
