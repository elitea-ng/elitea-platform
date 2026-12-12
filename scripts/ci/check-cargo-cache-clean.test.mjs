import { test } from "node:test";
import assert from "node:assert/strict";
import { check, mountsCargoCache, uncleanStages, unrecognised } from "./check-cargo-cache-clean.mjs";

const mount = "RUN --mount=type=cache,target=/usr/local/cargo/registry \\\n    cargo build\n";
const never = "ENV CARGO_CACHE_AUTO_CLEAN_FREQUENCY=never\n";

test("the setting must be in effect at the RUN: in the stage, inherited, and not overridden", () => {
  const bare = uncleanStages(`FROM rust AS builder\n${mount}`);
  assert.equal(bare.count, 1);
  assert.match(bare.problems[0], /stage builder: RUN at line 2 .* is unset/);

  // Inherited from the stage it is built FROM, in the two-line ENV form.
  assert.deepEqual(
    uncleanStages(`FROM rust AS toolchain\nENV CARGO_NET_RETRY=10 \\\n    CARGO_CACHE_AUTO_CLEAN_FREQUENCY=never\nFROM toolchain AS builder\n${mount}`),
    { count: 1, problems: [] },
  );
  assert.deepEqual(uncleanStages(`FROM rust AS a\nENV CARGO_CACHE_AUTO_CLEAN_FREQUENCY never\n${mount}`).problems, []);

  // Set AFTER the RUN: that RUN ran with auto-clean on.
  assert.match(uncleanStages(`FROM rust AS a\n${mount}${never}`).problems[0], /RUN at line 2/);
  // A sibling stage's setting does not count.
  assert.equal(uncleanStages(`FROM rust AS a\n${never}FROM rust AS b\n${mount}`).problems.length, 1);
  // The nearest setting wins: a child override, or an empty value, turns it back on.
  assert.match(uncleanStages(`FROM rust AS a\n${never}FROM a AS b\nENV CARGO_CACHE_AUTO_CLEAN_FREQUENCY=always\n${mount}`).problems[0], /is "always"/);
  assert.equal(uncleanStages(`FROM rust AS a\n${never}ENV CARGO_CACHE_AUTO_CLEAN_FREQUENCY=\n${mount}`).problems.length, 1);
  assert.equal(uncleanStages(`FROM rust AS a\nENV CARGO_CACHE_AUTO_CLEAN_FREQUENCY="1 day"\n${mount}`).problems.length, 1);
});

test("mounts are read by key and exact path, and an unreadable one fails", () => {
  assert.equal(mountsCargoCache("RUN --mount=type=cache,target=/usr/local/cargo/registry x"), true);
  assert.equal(mountsCargoCache("RUN --mount=type=cache,target=/usr/local/cargo/git,sharing=locked x"), true);
  assert.equal(mountsCargoCache("RUN --mount=target=/usr/local/cargo/registry/,type=cache x"), true);
  assert.equal(mountsCargoCache("RUN --mount=type=cache,dst=/usr/local/cargo/registry x"), true);
  assert.equal(mountsCargoCache("RUN --mount=type=cache,destination=/usr/local/cargo/git x"), true);
  assert.equal(mountsCargoCache("RUN --mount=type=cache,target=/usr/local/cargo/registry-foo x"), false);
  assert.equal(mountsCargoCache("RUN --mount=type=cache,target=/go/pkg/mod x"), false);
  assert.equal(mountsCargoCache("RUN --mount=type=bind,target=/usr/local/cargo/registry x"), false);
  // A comment naming the mount is not a RUN.
  assert.equal(uncleanStages("FROM rust\n# --mount=type=cache,target=/usr/local/cargo/registry\n").count, 0);
  // A cache mount naming a cargo path that the parser cannot read is refused.
  assert.equal(unrecognised("FROM rust\nRUN --mount=type=cache,target=\"/usr/local/cargo/registry\" x\n").length, 0);
  assert.equal(unrecognised("FROM rust\nRUN --mount=type=cache,src=/usr/local/cargo/registry x\n").length, 1);
});

test("the repository passes", () => {
  const { count, problems } = check(new URL("../..", import.meta.url).pathname);
  assert.deepEqual(problems, []);
  assert.ok(count > 0, "read no cargo cache RUN");
});
