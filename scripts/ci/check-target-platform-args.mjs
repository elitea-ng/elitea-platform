// A Containerfile must not give a platform argument a default.
//
// BuildKit and Buildah set TARGETOS, TARGETARCH and the other platform arguments
// themselves. A stage that declares one WITH a default gets the default instead:
// `ARG TARGETARCH=amd64` made every Go binary in the published arm64 images an
// amd64 binary, and nothing failed until such an image ran on an arm64 machine.
// Declare it bare: `ARG TARGETARCH`.
//
// The floor: at least one Containerfile must declare a platform argument, so a
// broken file search cannot pass by reading nothing.
//
// Usage: node scripts/ci/check-target-platform-args.mjs [repo root]
import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const PLATFORM_ARG = /\b(?:TARGET|BUILD)(?:PLATFORM|OS|OSVERSION|ARCH|VARIANT)\b(=?)/g;

/** The platform arguments one Containerfile's text declares, and those with a default. */
export function platformArgs(text) {
  let count = 0;
  const problems = [];
  const logical = text.replace(/\\[ \t]*\r?\n/g, (joined) => " ".repeat(joined.length - 1) + "\u0000");
  logical.split("\n").reduce((line, raw) => {
    if (/^\s*ARG\s/i.test(raw)) {
      for (const [name, equals] of raw.matchAll(PLATFORM_ARG)) {
        count += 1;
        if (equals) problems.push(`line ${line}: ARG ${name.slice(0, -1)} has a default, which replaces the platform the builder passes in; declare it bare`);
      }
    }
    return line + 1 + (raw.match(/\u0000/g)?.length ?? 0);
  }, 1);
  return { count, problems };
}

export function check(root) {
  const files = execFileSync("git", ["ls-files", "--", "*Containerfile*", "*Dockerfile*"], { cwd: root, encoding: "utf8" })
    .split("\n")
    .filter(Boolean);
  let count = 0;
  const problems = [];
  for (const file of files) {
    const result = platformArgs(readFileSync(path.join(root, file), "utf8"));
    count += result.count;
    problems.push(...result.problems.map((p) => `${file}: ${p}`));
  }
  if (count === 0) problems.push("found no platform argument: the check reads nothing");
  return { count, problems };
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const { count, problems } = check(process.argv[2] ?? process.cwd());
  for (const problem of problems) console.error(`::error::${problem}`);
  if (problems.length > 0) process.exit(1);
  console.log(`Platform arguments: ${count} declared, none with a default.`);
}
