// `npm ci` for a CI job: three bounded attempts, and a check that the packages for
// this platform are really there.
//
//     node "$GITHUB_WORKSPACE/scripts/ci/npm-ci.mjs"      (in the folder of the lockfile)
//
// WHY THE RETRY. npm's own fetch retries cover a refused request, not a registry
// reset in the middle of a tarball (`read ECONNRESET`), which ends `npm ci` at once.
//
// WHY THE CHECK. 2026-12-23, ci-web, job 158284590211: `npm ci` ended with exit code
// 0, and a later step failed with "Unable to resolve @typescript/typescript-linux-x64".
// Native binaries are OPTIONAL packages, and npm leaves out an optional package that
// it cannot download, without an error. A missing one counts as a failed attempt here.

import { spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";

import { isEntrypoint } from "./py-compat.mjs";

export const ATTEMPTS = 3;

/** This machine in the words of a lockfile. `libc` is null where it has no meaning. */
export function currentPlatform() {
  const header = process.platform === "linux" ? process.report.getReport().header : null;
  const libc = header === null ? null : header.glibcVersionRuntime ? "glibc" : "musl";
  return { os: process.platform, cpu: process.arch, libc };
}

/** npm's rule for an `os`, `cpu` or `libc` list: "!x" excludes x, other entries must name the value. */
function allows(list, value) {
  if (list === undefined || value === null) return true;
  const entries = [list].flat();
  if (entries.includes(`!${value}`)) return false;
  const wanted = entries.filter((entry) => !entry.startsWith("!"));
  return wanted.length === 0 || wanted.includes(value) || wanted.includes("any");
}

/** Folders of the optional packages made for `platform` that the lockfile names and the disk does not have. */
export function missingPlatformPackages(lock, platform, exists) {
  return Object.entries(lock.packages ?? {})
    .filter(([, entry]) => (entry.optional || entry.devOptional) && (entry.os || entry.cpu))
    .filter(([, entry]) => allows(entry.os, platform.os) && allows(entry.cpu, platform.cpu) && allows(entry.libc, platform.libc))
    .map(([folder]) => folder)
    .filter((folder) => !exists(folder));
}

/** Install with up to ATTEMPTS attempts. Returns the exit code of the step. */
export function install({ run, missing, sleep, log }) {
  for (let attempt = 1; attempt <= ATTEMPTS; attempt += 1) {
    const status = run();
    const absent = status === 0 ? missing() : [];
    if (status === 0 && absent.length === 0) return 0;
    const reason = status === 0 ? `left out ${absent.join(", ")}` : `failed with exit code ${status}`;
    if (attempt === ATTEMPTS) {
      log(`::error::npm ci ${reason}, after ${ATTEMPTS} attempts`);
      return 1;
    }
    log(`::warning::npm ci attempt ${attempt} ${reason}; retrying in ${attempt * 20}s`);
    sleep(attempt * 20_000);
  }
  return 1;
}

if (isEntrypoint(import.meta.url)) {
  process.exitCode = install({
    run: () => spawnSync("npm", ["ci", ...process.argv.slice(2)], { stdio: "inherit" }).status ?? 1,
    missing: () =>
      missingPlatformPackages(JSON.parse(fs.readFileSync("package-lock.json", "utf8")), currentPlatform(), (folder) =>
        fs.existsSync(path.join(folder, "package.json")),
      ),
    sleep: (ms) => Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, ms),
    log: (line) => console.log(line),
  });
}
