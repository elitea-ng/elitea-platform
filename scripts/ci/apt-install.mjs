// Install packages with apt on a CI runner, and fail over to another Ubuntu mirror
// when the one in use is slow, instead of waiting out the job.
//
//     sudo -E env "PATH=$PATH" node scripts/ci/apt-install.mjs <package>...
//
// WHY. 2026-12-22, ci-desktop.yml, job 157638699241: the "Host build dependencies"
// step downloaded 64.7 MB from azure.archive.ubuntu.com at 22.7 kB/s. It took 47
// minutes and the job hit its 60-minute limit. apt has no minimum-speed option
// and the mirror was up, so nothing failed: the step just never finished.
//
// HOW. Each attempt is bounded in time and uses ONE mirror:
//
//   1. `apt-get update`, bounded by UPDATE_TIMEOUT_MS;
//   2. `apt-get install --download-only`, bounded by DOWNLOAD_TIMEOUT_MS (at the
//      speed of the slow run that is 6 MB, against 64 MB for a healthy mirror in
//      seconds). Killing a download loses nothing: nothing is unpacked yet;
//   3. only when the packages are downloaded, the real install, which reads the
//      local archive. It is not bounded by a short timeout: killing dpkg half way
//      would leave the system in a broken state.
//
// A step that times out (or fails) goes on to the next mirror, which is written
// into the Ubuntu archive URIs of the apt sources (security.ubuntu.com and the
// ports archive are left as they are: they have no peer). The sources are
// rewritten in place, so a later apt step of the job reads the mirror that worked.
// A system with no Ubuntu archive in its sources (the pool's Debian image, a
// self-hosted runner) gets the same bounded attempts on its own sources.
// Package files already downloaded stay in /var/cache/apt/archives: the next
// mirror continues with what is missing.

import { spawnSync } from "node:child_process";
import fs from "node:fs";

import { isEntrypoint } from "./py-compat.mjs";

export const UPDATE_TIMEOUT_MS = 3 * 60 * 1000;
export const DOWNLOAD_TIMEOUT_MS = 4 * 60 * 1000;
export const INSTALL_TIMEOUT_MS = 15 * 60 * 1000;

/** Mirrors of the Ubuntu archive for amd64, in the order tried after the one the sources name. */
export const AMD64_MIRRORS = [
  "http://archive.ubuntu.com/ubuntu",
  "http://mirrors.edge.kernel.org/ubuntu",
  "http://azure.archive.ubuntu.com/ubuntu",
];

/** Hosts whose URIs name "the Ubuntu archive" (not the security or ports archives, which have no peer). */
const ARCHIVE_URI = /https?:\/\/(?:(?:[a-z0-9-]+\.)?archive\.ubuntu\.com|mirrors\.edge\.kernel\.org)\/ubuntu\/?/g;

/**
 * The sources text with every URI of the Ubuntu archive replaced by `mirror`.
 * @param {string} text contents of an apt sources file (one-line .list or deb822 .sources)
 * @param {string} mirror e.g. http://archive.ubuntu.com/ubuntu
 */
export function rewriteMirror(text, mirror) {
  return text.replace(ARCHIVE_URI, () => `${mirror.replace(/\/+$/, "")}/`);
}

/** The archive host the sources name first, or null. */
export function currentMirror(text) {
  const m = new RegExp(ARCHIVE_URI.source).exec(text);
  return m ? m[0].replace(/\/+$/, "") : null;
}

/**
 * The mirrors to try, in order: null stands for "the sources as they are".
 * An architecture other than amd64/i386 has only the ports archive: no peer, so only the sources as they are.
 */
export function plan({ sourcesText, arch }) {
  if (!["amd64", "i386"].includes(arch) || currentMirror(sourcesText) === null) return [null, null];
  const first = currentMirror(sourcesText);
  const others = AMD64_MIRRORS.filter((m) => m !== first);
  return [null, ...others];
}

const SOURCE_FILES_DIR = "/etc/apt/sources.list.d";

function sourceFiles(fsApi) {
  const files = [];
  if (fsApi.existsSync("/etc/apt/sources.list")) files.push("/etc/apt/sources.list");
  if (fsApi.existsSync(SOURCE_FILES_DIR)) {
    for (const f of fsApi.readdirSync(SOURCE_FILES_DIR)) if (/\.(list|sources)$/.test(f)) files.push(`${SOURCE_FILES_DIR}/${f}`);
  }
  return files;
}

/**
 * @typedef {{status:number|null, timedOut:boolean}} Result
 * @param {object} io
 * @param {(argv:string[], timeoutMs:number)=>Result} io.run runs a command, kills it at the timeout
 * @param {typeof fs} io.fs
 * @param {(line:string)=>void} io.log
 * @param {string} io.arch dpkg architecture
 * @param {string[]} packages
 * @returns {number} exit code
 */
export function installWithFailover({ run, fs: fsApi, log, arch }, packages) {
  if (packages.length === 0) {
    log("::error::apt-install: no package named");
    return 2;
  }
  if (typeof process.getuid === "function" && process.getuid() !== 0 && fsApi === fs) {
    log("::error::apt-install: run as root (sudo -E env \"PATH=$PATH\" node scripts/ci/apt-install.mjs ...): it edits /etc/apt");
    return 2;
  }
  const files = sourceFiles(fsApi);
  const original = new Map(files.map((f) => [f, fsApi.readFileSync(f, "utf8")]));
  const joined = [...original.values()].join("\n");
  const steps = plan({ sourcesText: joined, arch });
  let last = "";
  for (const [i, mirror] of steps.entries()) {
    const label = mirror === null ? "the configured mirror" : mirror;
    if (mirror !== null) {
      for (const [f, text] of original) {
        const next = rewriteMirror(text, mirror);
        if (next !== text) fsApi.writeFileSync(f, next);
      }
    }
    log(`apt-install: attempt ${i + 1} of ${steps.length} on ${label}`);
    const stages = [
      ["update", ["apt-get", "update", "-q"], UPDATE_TIMEOUT_MS],
      ["download", ["apt-get", "install", "-y", "-q", "--no-install-recommends", "--download-only", ...packages], DOWNLOAD_TIMEOUT_MS],
    ];
    let ok = true;
    for (const [name, argv, timeoutMs] of stages) {
      const r = run(argv, timeoutMs);
      if (r.timedOut || r.status !== 0) {
        last = r.timedOut ? `${name} took more than ${Math.round(timeoutMs / 1000)} s on ${label}` : `${name} exited ${r.status} on ${label}`;
        log(`::warning::apt-install: ${last}${i + 1 < steps.length ? "; trying the next mirror" : ""}`);
        ok = false;
        break;
      }
    }
    if (!ok) continue;
    const r = run(["apt-get", "install", "-y", "-q", "--no-install-recommends", ...packages], INSTALL_TIMEOUT_MS);
    if (r.timedOut || r.status !== 0) {
      // Everything is downloaded: another mirror cannot help. This is dpkg or a dependency.
      log(`::error::apt-install: the install itself ${r.timedOut ? "timed out" : `exited ${r.status}`} on ${label}, after the packages were downloaded`);
      return r.status || 1;
    }
    return 0;
  }
  // Nothing worked: leave the sources as the job found them, not on the last mirror tried.
  for (const [f, text] of original) if (fsApi.readFileSync(f, "utf8") !== text) fsApi.writeFileSync(f, text);
  log(`::error::apt-install: no mirror delivered the packages (last: ${last})`);
  return 1;
}

/** Real command runner (the script runs as root: it edits /etc/apt): stdio inherited, SIGKILL at the timeout. */
export function spawnRun(argv, timeoutMs) {
  const [cmd, ...args] = argv;
  const r = spawnSync(cmd, args, { stdio: "inherit", timeout: timeoutMs, killSignal: "SIGKILL", env: { ...process.env, DEBIAN_FRONTEND: "noninteractive" } });
  return { status: r.status, timedOut: r.error?.code === "ETIMEDOUT" };
}

export function main(argv, { run = spawnRun, fs: fsApi = fs, log = console.log } = {}) {
  const packages = argv.filter((a) => a !== "--");
  const arch = spawnSync("dpkg", ["--print-architecture"], { encoding: "utf8" }).stdout?.trim() || "amd64";
  return installWithFailover({ run, fs: fsApi, log, arch }, packages);
}

if (isEntrypoint(import.meta.url)) process.exit(main(process.argv.slice(2)));
