import { test } from "node:test";
import assert from "node:assert/strict";
import { check, unfrozenCaches, unpinnedFroms } from "./check-image-pins.mjs";

const digest = "a".repeat(64);

test("an unpinned FROM is refused and a stage reference is not", () => {
  assert.deepEqual(
    unpinnedFroms(`FROM rust:1@sha256:${digest} AS builder\nFROM builder AS x\nFROM debian:trixie-slim AS runtime\n`),
    ["line 3: FROM debian:trixie-slim has no @sha256: digest"],
  );
  assert.deepEqual(unpinnedFroms(`FROM --platform=$BUILDPLATFORM debian@sha256:${digest}\n`), []);
  assert.equal(unpinnedFroms("FROM debian:trixie-slim@sha256:short\n").length, 1);
  assert.deepEqual(unpinnedFroms(`FROM rust@sha256:${digest} AS builder\nFROM Builder\nFROM scratch\n`), []);
});

test("--frozen=false is refused, --frozen is not", () => {
  assert.deepEqual(unfrozenCaches("RUN deno cache --frozen=false x\n"), ["line 1: --frozen=false"]);
  assert.deepEqual(unfrozenCaches("RUN deno cache --frozen \\\n  --lock=a x\n"), []);
});

test("the repository passes", () => {
  assert.deepEqual(check(new URL("../..", import.meta.url).pathname), []);
});
