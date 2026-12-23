import { test } from "node:test";
import assert from "node:assert/strict";
import { addedComponents, check, factoryPinProblems, toolchainComponents, factoryTags, nodeVersions, unfrozenCaches, unpinnedFroms } from "./check-image-pins.mjs";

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

const factory = [
  `FROM golang:1.27.5-trixie@sha256:${digest} AS go-toolchain`,
  `FROM node:26-trixie-slim@sha256:${digest} AS node-toolchain`,
  "ARG PNPM_VERSION=12.30.1",
  `ARG PNPM_SHA256_AMD64=${digest}`,
  `ARG PNPM_SHA256_ARM64=${digest}`,
  "RUN rustup component add clippy rustfmt",
].join("\n");
const toolchain = '[toolchain]\nchannel = "1.99.1"\ncomponents = ["clippy", "rustfmt"]\n';
const workflow = (version) => `      - uses: actions/setup-node@v6\n        with:\n          node-version: "${version}"\n`;

test("the factory image's toolchains must equal the repository's pins", () => {
  assert.deepEqual(factoryTags(factory), { go: "1.27.5-trixie", node: "26-trixie-slim" });
  const ok = { containerfile: factory, goWork: "go 1.27.5\n", nodeVersionFiles: [workflow("26"), workflow("26")], toolchain };
  assert.deepEqual(factoryPinProblems(ok), []);
  // A go.work bump the image did not follow, a Node bump, a second Node major.
  assert.match(factoryPinProblems({ ...ok, goWork: "go 1.27.6\n" }).join(), /golang tag is 1\.27\.5-trixie, go\.work asks for 1\.27\.6/);
  assert.match(factoryPinProblems({ ...ok, nodeVersionFiles: [workflow("27")] }).join(), /node tag is 26-trixie-slim, the workflows use 27/);
  assert.match(factoryPinProblems({ ...ok, nodeVersionFiles: [workflow("26"), workflow("24")] }).join(), /not one major/);
  // A pnpm pin without its checksum, and a go.work that cannot be read.
  assert.match(factoryPinProblems({ ...ok, containerfile: factory.replace(/^ARG PNPM_SHA256_ARM64.*$/m, "") }).join(), /PNPM_SHA256_ARM64/);
  assert.match(factoryPinProblems({ ...ok, goWork: "" }).join(), /no `go X\.Y\.Z` line/);
  assert.deepEqual(nodeVersions([workflow("26.1.0"), "node-version-file: x"]), ["26.1.0"]);
});

test("the Rust components the image adds are rust-toolchain.toml's", () => {
  const ok = { containerfile: factory, goWork: "go 1.27.5\n", nodeVersionFiles: [workflow("26")], toolchain };
  assert.deepEqual(toolchainComponents(toolchain), ["clippy", "rustfmt"]);
  assert.deepEqual(addedComponents(factory), ["clippy", "rustfmt"]);
  assert.deepEqual(factoryPinProblems(ok), []);
  assert.match(factoryPinProblems({ ...ok, toolchain: toolchain.replace('"rustfmt"', '"rustfmt", "miri"') }).join(), /differs from rust-toolchain\.toml/);
  assert.match(factoryPinProblems({ ...ok, containerfile: factory.replace("clippy rustfmt", "clippy") }).join(), /differs/);
  assert.match(factoryPinProblems({ ...ok, toolchain: "" }).join(), /no `components/);
});
