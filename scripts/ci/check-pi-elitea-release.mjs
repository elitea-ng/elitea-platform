#!/usr/bin/env node
// The release state of the Pi extension (extensions/pi-elitea) is consistent.
//
// package.json is the one place the version is bumped (by hand, in the pull
// request that changes the extension). This check fails when anything that
// repeats it disagrees, so a release can never publish a version whose lockfile
// or changelog says something else:
//   * package.json `version` is a plain semver (X.Y.Z, optional -prerelease);
//   * package-lock.json says the same version, twice (top level and root package);
//   * CHANGELOG.md exists, is listed in `files` (it ships in the tarball), and
//     its newest entry (the first `## ` heading) is for that version;
//
// The extension's version is independent of the platform release number on
// purpose (its npm line is 0.x, the platform's is 6+), so there is no
// tag-equals-version rule; the publish jobs publish package.json's version and
// skip it when that version is already on the registry.
//
// Usage: node scripts/ci/check-pi-elitea-release.mjs [extension-dir]
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { pathToFileURL } from "node:url";

const SEMVER = /^\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$/;

/** Returns the list of problems (empty when consistent). */
export function checkRelease({ pkg, lock, changelog }) {
  const errors = [];
  const version = pkg?.version;
  if (typeof version !== "string" || !SEMVER.test(version)) {
    errors.push(`package.json version ${JSON.stringify(version)} is not X.Y.Z or X.Y.Z-prerelease`);
    return errors;
  }
  if (lock?.version !== version) errors.push(`package-lock.json version ${JSON.stringify(lock?.version)} differs from package.json ${version}`);
  const root = lock?.packages?.[""]?.version;
  if (root !== version) errors.push(`package-lock.json root package version ${JSON.stringify(root)} differs from package.json ${version}`);
  if (!Array.isArray(pkg.files) || !pkg.files.includes("CHANGELOG.md")) errors.push("package.json `files` does not list CHANGELOG.md");
  if (typeof changelog !== "string") {
    errors.push("CHANGELOG.md is missing");
    return errors;
  }
  const heading = changelog.split("\n").find((line) => line.startsWith("## "));
  if (!heading) errors.push("CHANGELOG.md has no `## <version>` entry");
  else if (heading.slice(3).trim().split(/\s+/)[0] !== version) {
    errors.push(`CHANGELOG.md newest entry is "${heading.slice(3).trim()}", not ${version}: add an entry for the version in package.json`);
  }
  return errors;
}

function read(path, parse) {
  try {
    const text = readFileSync(path, "utf8");
    return parse ? JSON.parse(text) : text;
  } catch {
    return undefined;
  }
}

if (import.meta.url === pathToFileURL(process.argv[1] ?? "").href) {
  const dir = process.argv[2] ?? "extensions/pi-elitea";
  const errors = checkRelease({
    pkg: read(join(dir, "package.json"), true),
    lock: read(join(dir, "package-lock.json"), true),
    changelog: read(join(dir, "CHANGELOG.md"), false),
  });
  if (errors.length > 0) {
    for (const e of errors) console.error(`pi-elitea release: ${e}`);
    process.exit(1);
  }
  console.log("pi-elitea release: package.json, package-lock.json and CHANGELOG.md agree");
}
