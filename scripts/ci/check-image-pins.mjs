#!/usr/bin/env node
// Build inputs that feed Code preparation and workspace runs stay pinned
// (#2969). Static, from the Containerfiles: image-matrix.yml runs it on
// every PR with no image built.
//
//   * libs/rust/workspace-runner/Containerfile: every FROM that names a
//     registry image carries an @sha256: digest. A FROM of an earlier stage
//     (`FROM builder`, any case) and `FROM scratch` are not images and need
//     none.
//   * services/elitea-code-runner/Containerfile: no `--frozen=false`. Every
//     `deno cache` resolves against the committed lock, so a package that
//     is not in adapters/deno.lock fails the build instead of resolving at
//     build time.
//
// Usage: node scripts/ci/check-image-pins.mjs [repo root]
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

export function check(root) {
  const read = (file) => readFileSync(path.join(root, file), "utf8");
  const workspace = "libs/rust/workspace-runner/Containerfile";
  const runner = "services/elitea-code-runner/Containerfile";
  return [
    ...unpinnedFroms(read(workspace)).map((p) => `${workspace}: ${p}`),
    ...unfrozenCaches(read(runner)).map((p) => `${runner}: ${p}`),
  ];
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const problems = check(process.argv[2] ?? process.cwd());
  for (const problem of problems) console.error(`::error::${problem}`);
  if (problems.length > 0) process.exit(1);
  console.log("Image pins: the workspace runner's bases are pinned and the code runner caches frozen.");
}
