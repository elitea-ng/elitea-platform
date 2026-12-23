#!/usr/bin/env node
// Build inputs that feed Code preparation and workspace runs stay pinned
// (#2969). Static, from the Containerfiles: image-matrix.yml runs it on
// every PR with no image built.
//
//   * libs/rust/workspace-runner/Containerfile: every FROM that names a
//     registry image carries an @sha256: digest. A FROM of an earlier stage
//     (`FROM builder`, any case) and `FROM scratch` are not images and need
//     none.
//   * libs/rust/workspace-runner/Containerfile.factory (#3879): the same, and
//     its toolchain versions are the repository's own pins: the golang tag
//     equals the `go` line of go.work, the node tag's major equals every
//     `node-version` in the workflows, and pnpm (which no file pins) carries
//     a version and a SHA-256 for both architectures. The Rust tag is held by
//     check-rust-toolchain.mjs.
//   * services/elitea-code-runner/Containerfile: no `--frozen=false`. Every
//     `deno cache` resolves against the committed lock, so a package that
//     is not in adapters/deno.lock fails the build instead of resolving at
//     build time.
//
// Usage: node scripts/ci/check-image-pins.mjs [repo root]
import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

/** FROM lines of a Containerfile that name an unpinned registry image. */
export function unpinnedFroms(text) {
  const stages = new Set();
  const problems = [];
  for (const [index, raw] of text.split(/\r?\n/).entries()) {
    const from = /^FROM\s+(?:--\S+\s+)*(\S+)(?:\s+AS\s+(\S+))?/i.exec(raw.trim());
    if (!from) continue;
    const [, image, stage] = from;
    // Stage names are case-insensitive; `scratch` is no image at all.
    const reference = image.toLowerCase();
    if (
      reference !== "scratch" && !stages.has(reference) &&
      !/@sha256:[a-f0-9]{64}$/.test(image)
    ) {
      problems.push(`line ${index + 1}: FROM ${image} has no @sha256: digest`);
    }
    if (stage) stages.add(stage.toLowerCase());
  }
  return problems;
}

/** `--frozen=false` (or `--frozen false`) anywhere in a Containerfile. */
export function unfrozenCaches(text) {
  return text.split(/\r?\n/).flatMap((line, index) =>
    /--frozen(=|\s+)false\b/.test(line) ? [`line ${index + 1}: --frozen=false`] : []
  );
}

/** The factory runner's tags, as `FROM image:tag@sha256:...` names them. */
export function factoryTags(text) {
  const tag = (image) => new RegExp(`^FROM\\s+${image}:([^@\\s]+)@sha256:`, "im").exec(text)?.[1];
  return { go: tag("golang"), node: tag("node") };
}

/** The `go` version line of go.work. */
export function goWorkVersion(text) {
  return /^go\s+(\d+\.\d+\.\d+)\s*$/m.exec(text)?.[1];
}

/** Every distinct `node-version: "N"` value of the workflow and action files. */
export function nodeVersions(files) {
  const found = new Set();
  for (const text of files) {
    for (const match of text.matchAll(/^\s*node-version:\s*["']?([0-9][0-9.]*)["']?\s*$/gm)) found.add(match[1]);
  }
  return [...found];
}

/** The `components = [...]` of rust-toolchain.toml, sorted. */
export function toolchainComponents(text) {
  const list = /^components\s*=\s*\[([^\]]*)\]/m.exec(text)?.[1];
  return list === undefined ? undefined : [...list.matchAll(/"([^"]+)"/g)].map((m) => m[1]).sort();
}

/** The components the Containerfile adds with `rustup component add`, sorted. */
export function addedComponents(containerfile) {
  const added = [...containerfile.matchAll(/^RUN rustup component add ([^\\\n]+)$/gm)].flatMap((m) => m[1].trim().split(/\s+/));
  return added.sort();
}

/** The factory image's toolchain pins against the repository's own. */
export function factoryPinProblems({ containerfile, goWork, nodeVersionFiles, toolchain }) {
  const problems = [];
  const wanted = toolchainComponents(toolchain ?? "");
  if (wanted === undefined) problems.push("rust-toolchain.toml has no `components = [...]` to compare the factory image with");
  else if (JSON.stringify(wanted) !== JSON.stringify(addedComponents(containerfile))) {
    problems.push(`rustup component add (${addedComponents(containerfile).join(", ") || "none"}) differs from rust-toolchain.toml components (${wanted.join(", ")})`);
  }
  const tags = factoryTags(containerfile);
  const go = goWorkVersion(goWork);
  if (!go) problems.push("go.work has no `go X.Y.Z` line to compare the factory image with");
  else if (!tags.go) problems.push("no `FROM golang:<tag>@sha256:` line");
  else if (tags.go !== `${go}-trixie`) {
    problems.push(`golang tag is ${tags.go}, go.work asks for ${go}: it must be ${go}-trixie`);
  }
  const nodes = nodeVersions(nodeVersionFiles);
  const majors = new Set(nodes.map((version) => version.split(".")[0]));
  if (majors.size !== 1) problems.push(`the workflows' node-version values (${nodes.join(", ") || "none"}) are not one major`);
  else if (!tags.node) problems.push("no `FROM node:<tag>@sha256:` line");
  else if (tags.node !== `${[...majors][0]}-trixie-slim`) {
    problems.push(`node tag is ${tags.node}, the workflows use ${[...majors][0]}: it must be ${[...majors][0]}-trixie-slim`);
  }
  if (!/^ARG PNPM_VERSION=\d+\.\d+\.\d+$/m.test(containerfile)) problems.push("no `ARG PNPM_VERSION=X.Y.Z`");
  for (const arch of ["AMD64", "ARM64"]) {
    if (!new RegExp(`^ARG PNPM_SHA256_${arch}=[a-f0-9]{64}$`, "m").test(containerfile)) {
      problems.push(`no \`ARG PNPM_SHA256_${arch}=<64 hex>\``);
    }
  }
  return problems;
}

export function check(root) {
  const read = (file) => readFileSync(path.join(root, file), "utf8");
  const workspace = "libs/rust/workspace-runner/Containerfile";
  const factory = "libs/rust/workspace-runner/Containerfile.factory";
  const runner = "services/elitea-code-runner/Containerfile";
  const nodeVersionFiles = execFileSync("git", ["ls-files", "--", ".github/*.yml", ".github/**/*.yml"], { cwd: root, encoding: "utf8" })
    .split("\n").filter(Boolean).map(read);
  return [
    ...unpinnedFroms(read(workspace)).map((p) => `${workspace}: ${p}`),
    ...unpinnedFroms(read(factory)).map((p) => `${factory}: ${p}`),
    ...factoryPinProblems({ containerfile: read(factory), goWork: read("go.work"), nodeVersionFiles, toolchain: read("rust-toolchain.toml") })
      .map((p) => `${factory}: ${p}`),
    ...unfrozenCaches(read(runner)).map((p) => `${runner}: ${p}`),
  ];
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const problems = check(process.argv[2] ?? process.cwd());
  for (const problem of problems) console.error(`::error::${problem}`);
  if (problems.length > 0) process.exit(1);
  console.log("Image pins: the workspace runner images' bases and toolchains are pinned and the code runner caches frozen.");
}
