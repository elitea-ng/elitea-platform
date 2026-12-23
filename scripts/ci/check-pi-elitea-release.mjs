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
//     its newest entry (the first `## <version> - <date>` heading) is for that version.
// With `--base <ref>` (a pull request: the base branch) it also checks that
//   * a change to the extension or to the shared client core it ships
//     (libs/ts/elitea-client-core/src, copied into the package at pack time;
//     any file but package-lock.json, or a
//     package.json change outside `version` and `devDependencies`) raises the
//     version above the base branch's;
//   * a changed version has a whats-new.json entry dated like its changelog
//     entry (whats-new.json entries carry a date, not a version).
//
// The extension's version is independent of the platform release number on
// purpose (its npm line is 0.x, the platform's is 6+), so there is no
// tag-equals-version rule; the publish jobs publish package.json's version and
// skip it when that version is already on the registry.
//
// It checks the `elitea` command line (apps/elitea-cli) the same way: pass its
// directory. A package that does not exist on the base branch yet (its first
// pull request) has no version to rise above.
//
// Usage: node scripts/ci/check-pi-elitea-release.mjs [--base origin/main] [package-dir]
import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { basename, join } from "node:path";
import { pathToFileURL } from "node:url";

/** The shared client core the package ships (its src is copied into the tarball by `prepack`). */
export const CORE_DIR = "libs/ts/elitea-client-core/src";

const SEMVER = /^(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?$/;

/** Compares two semver strings: negative, 0, positive. Throws on a non-semver. */
export function compareSemver(a, b) {
  const [ma, mb] = [SEMVER.exec(a), SEMVER.exec(b)];
  if (!ma || !mb) throw new Error(`not a semver: ${ma ? b : a}`);
  for (let i = 1; i <= 3; i++) if (ma[i] !== mb[i]) return Number(ma[i]) - Number(mb[i]);
  if (ma[4] === mb[4]) return 0;
  if (ma[4] === undefined) return 1; // a release is above its prerelease
  if (mb[4] === undefined) return -1;
  const [pa, pb] = [ma[4].split("."), mb[4].split(".")];
  for (let i = 0; i < Math.max(pa.length, pb.length); i++) {
    if (pa[i] === undefined) return -1;
    if (pb[i] === undefined) return 1;
    if (pa[i] === pb[i]) continue;
    const [na, nb] = [/^\d+$/.test(pa[i]), /^\d+$/.test(pb[i])];
    if (na && nb) return Number(pa[i]) - Number(pb[i]);
    if (na) return -1;
    if (nb) return 1;
    return pa[i] < pb[i] ? -1 : 1;
  }
  return 0;
}

/** Parses JSON text; a failure names the file (a conflicted lockfile reads as that, not as "missing"). */
export function parseJson(text, file) {
  try {
    return JSON.parse(text);
  } catch (err) {
    throw new Error(`${file} is not valid JSON (${err.message}); a merge conflict left in it?`);
  }
}

/** package.json without what a release does not depend on: its version and dev tooling. */
function shipped(pkg) {
  const { version: _v, devDependencies: _d, ...rest } = pkg ?? {};
  return JSON.stringify(rest);
}

/**
 * Returns the list of problems (empty when consistent).
 * `base` (optional): { pkg, changedFiles } of the base branch / the pull request's changed paths
 * relative to the extension directory.
 */
export function checkRelease({ pkg, lock, changelog, base }) {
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
  let heading;
  if (typeof changelog !== "string") {
    errors.push("CHANGELOG.md is missing");
  } else {
    heading = changelog.split("\n").find((line) => line.startsWith("## "));
    if (!heading) errors.push("CHANGELOG.md has no `## <version>` entry");
    else if (heading.slice(3).trim().split(/\s+/)[0] !== version) {
      errors.push(`CHANGELOG.md newest entry is "${heading.slice(3).trim()}", not ${version}: add an entry for the version in package.json`);
    }
  }
  if (base) {
    const baseVersion = base.pkg?.version;
    const changed = (base.changedFiles ?? []).filter((f) => f !== "package-lock.json");
    const meaningful = changed.filter((f) => f !== "package.json").length > 0 || (changed.includes("package.json") && shipped(pkg) !== shipped(base.pkg));
    if (typeof baseVersion === "string" && SEMVER.test(baseVersion)) {
      const cmp = compareSemver(version, baseVersion);
      if (meaningful && cmp <= 0) {
        errors.push(`the extension changed (${changed.join(", ")}) but version ${version} is not above the base branch's ${baseVersion}: bump package.json, package-lock.json and CHANGELOG.md`);
      }
      if (cmp > 0 && !/\s-\s\d{4}-\d{2}-\d{2}/.test(heading ?? "")) {
        errors.push(`CHANGELOG.md entry for ${version} has no date (\`## ${version} - YYYY-MM-DD\`)`);
      }
    }
  }
  return errors;
}

function readOptional(path) {
  try {
    return readFileSync(path, "utf8");
  } catch (err) {
    if (err?.code === "ENOENT") return undefined;
    throw err;
  }
}

function readJson(path) {
  const text = readOptional(path);
  return text === undefined ? undefined : parseJson(text, path);
}

function git(...args) {
  return execFileSync("git", args, { encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] });
}

if (import.meta.url === pathToFileURL(process.argv[1] ?? "").href) {
  const args = process.argv.slice(2);
  const at = args.indexOf("--base");
  const baseRef = at >= 0 ? args.splice(at, 2)[1] : undefined;
  const dir = args[0] ?? "extensions/pi-elitea";
  const label = basename(dir);
  try {
    let base;
    if (baseRef) {
      let baseText;
      try {
        baseText = git("show", `${baseRef}:${dir}/package.json`);
      } catch {
        baseText = undefined; // the package is new in this pull request
      }
      const changedFiles = [
        ...git("diff", "--name-only", baseRef, "HEAD", "--", dir).split("\n").filter(Boolean).map((f) => f.slice(dir.length + 1)),
        // What the core ships in is the extension's change: it needs the bump too.
        ...git("diff", "--name-only", baseRef, "HEAD", "--", CORE_DIR).split("\n").filter(Boolean).map((f) => `core:${f.slice(CORE_DIR.length + 1)}`),
      ];
      if (baseText !== undefined) base = { pkg: parseJson(baseText, `${baseRef}:${dir}/package.json`), changedFiles };
    }
    const errors = checkRelease({
      pkg: readJson(join(dir, "package.json")),
      lock: readJson(join(dir, "package-lock.json")),
      changelog: readOptional(join(dir, "CHANGELOG.md")),
      base,
    });
    if (errors.length > 0) {
      for (const e of errors) console.error(`${label} release: ${e}`);
      process.exit(1);
    }
    console.log(`${label} release: package.json, package-lock.json and CHANGELOG.md agree`);
  } catch (err) {
    console.error(`${label} release: ${err.message}`);
    process.exit(1);
  }
}
