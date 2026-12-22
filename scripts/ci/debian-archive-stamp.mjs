// A stamp of what Debian has published, for the image layers that take its fixes.
//
//     node scripts/ci/debian-archive-stamp.mjs                       # prints e.g. 20261222-1a2b3c4d5e6f
//     node scripts/ci/debian-archive-stamp.mjs --if-declared <Containerfile> [--value <stamp>]
//
// WHY (#4397). Images run `apt-get update && apt-get upgrade -y` to take the
// Debian security fixes newer than their pinned base (#1330). The command text
// never changes, so BuildKit served that layer from the registry cache
// (`cache-from` in publish.yml, docker-bake.hcl and the code runner images
// action). A release built after Debian published a fix could ship the old
// layer without it, and the scan reported a finding the image claims to take.
//
// A `DEBIAN_SECURITY_STAMP` build argument, declared in the Containerfile right
// before that RUN and printed by it, makes the layer's cache key depend on this
// value: the same while Debian has published nothing new (the layer is reused),
// different after it has (the layer is rebuilt, and so are the layers after it).
//
// THE VALUE: a hash of the `Date:` of the Release files of trixie, trixie-updates
// and trixie-security, the three suites `apt-get upgrade` reads, behind the
// newest date for a person to read. A Release file is rewritten when its archive
// changes. A fetch that fails after its retries does not fail the build and does
// not freeze the stamp: it gives `unreachable-<UTC date>`, so the layer is
// refreshed at least daily until Debian answers.
//
// `--value <stamp>` uses a stamp computed earlier instead of asking Debian: publish.yml computes it ONCE per
// release (the `release` job) and every image and platform build (amd64 and arm64 of one image run in
// separate jobs, minutes apart) takes that value, so a Debian publication or an unreachable archive in the
// middle of a release cannot give the two platforms different layers.
//
// `--if-declared <Containerfile>` prints the stamp only when that file declares
// the argument, else an empty line. The content address of a CI image
// (scripts/ci/stack-image-hash.mjs) includes every build argument it is given,
// so an image whose Containerfile does not use the stamp must not be given it,
// or its address would change with every Debian publication and nothing in the
// image would.

import crypto from "node:crypto";
import fs from "node:fs";

import { isEntrypoint } from "./py-compat.mjs";

export const ARG_NAME = "DEBIAN_SECURITY_STAMP";
export const RELEASE_URLS = [
  "https://deb.debian.org/debian/dists/trixie/Release",
  "https://deb.debian.org/debian/dists/trixie-updates/Release",
  "https://security.debian.org/debian-security/dists/trixie-security/Release",
];
export const ATTEMPTS = 3;
export const FETCH_TIMEOUT_MS = 15_000;

/** The `Date:` of a Release file, as a timestamp (ms), or null. */
export function releaseDate(text) {
  const m = /^Date:\s*(.+)$/m.exec(text);
  const t = m ? Date.parse(m[1].replace(/\s+UTC$/, " GMT")) : NaN;
  return Number.isNaN(t) ? null : t;
}

const ymd = (ms) => new Date(ms).toISOString().slice(0, 10).replace(/-/g, "");

/** @param {number[]} dates timestamps, one per suite */
export function stampOf(dates) {
  const hash = crypto.createHash("sha256").update(dates.join(",")).digest("hex").slice(0, 12);
  return `${ymd(Math.max(...dates))}-${hash}`;
}

/** Whether a Containerfile declares the stamp argument. */
export function declares(containerfile) {
  return new RegExp(`^\\s*ARG\\s+${ARG_NAME}(=|\\s|$)`, "m").test(containerfile);
}

/**
 * @param {{fetchText?: (url:string)=>Promise<string>, now?: number, log?: (l:string)=>void, sleep?: (ms:number)=>Promise<void>}} [io]
 */
export async function stamp({ fetchText = defaultFetch, now = Date.now(), log = console.error, sleep = (ms) => new Promise((r) => setTimeout(r, ms)) } = {}) {
  const dates = [];
  for (const url of RELEASE_URLS) {
    let date = null;
    for (let attempt = 1; attempt <= ATTEMPTS && date === null; attempt += 1) {
      try {
        date = releaseDate(await fetchText(url));
        if (date === null) throw new Error("no Date: field");
      } catch (error) {
        log(`debian-archive-stamp: ${url} attempt ${attempt} of ${ATTEMPTS}: ${error.message}`);
        if (attempt < ATTEMPTS) await sleep(attempt * 2000);
      }
    }
    if (date === null) {
      log(`::warning::debian-archive-stamp: ${url} did not answer; the layer that takes Debian's fixes is refreshed for today`);
      return `unreachable-${ymd(now)}`;
    }
    dates.push(date);
  }
  return stampOf(dates);
}

async function defaultFetch(url) {
  // The Date: field is in the first lines; a server that ignores the range sends the whole file, which is read all the same.
  const res = await fetch(url, { headers: { Range: "bytes=0-2047" }, signal: AbortSignal.timeout(FETCH_TIMEOUT_MS) });
  if (!res.ok) throw new Error(`HTTP ${res.status}`);
  return (await res.text()).slice(0, 4096);
}

export async function main(argv, { out = (s) => process.stdout.write(s), readFile = (p) => fs.readFileSync(p, "utf8"), ...io } = {}) {
  const v = argv.indexOf("--value");
  const given = v >= 0 ? (argv[v + 1] ?? "") : null;
  const i = argv.indexOf("--if-declared");
  if (i >= 0) {
    const file = argv[i + 1];
    if (!file) return 2;
    if (!declares(readFile(file))) {
      out("\n");
      return 0;
    }
  }
  out(`${given ? given : await stamp(io)}\n`);
  return 0;
}

if (isEntrypoint(import.meta.url)) process.exit(await main(process.argv.slice(2)));
