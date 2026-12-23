// Make a Go module's dependencies available, retried, from the extracted trees of the module cache.
//
//     node scripts/ci/go-modules-ready.mjs [<dir>]        (GOWORK as in the environment)
//
// Replaces a bare `go mod download` in a job that restores the Go cache. The cache is saved without the module
// zips (the zip-trim step of ci-go.yml and ci-gateway.yml); `go mod download` wants the zip of every module of the graph, so on that
// cache it would fetch them all from the proxy on every run: slower, and one more network failure point.
// `go list -deps -test ./...` loads every package the build and its tests need from the extracted trees and
// fetches only a module that is missing (measured on a throwaway GOMODCACHE with the zips removed and
// GOPROXY=off: `go mod download` fails with "module lookup disabled", `go list -deps`, `go build` and
// `go mod verify` succeed). go.sum is still checked: a module or a hash it lacks fails the load.
// The retry is the one the jobs had: four tries, a 10/20/30 s pause.

import { spawnSync } from "node:child_process";

import { isEntrypoint } from "./py-compat.mjs";

export const ATTEMPTS = 4;
export const LIST_ARGS = ["list", "-deps", "-test", "./..."];

function pause(seconds) {
  Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, seconds * 1000);
}

/** @returns {boolean} whether the module's packages loaded within the attempts */
export function ready({ dir = process.cwd(), env = process.env } = {}, { run = spawnSync, out = console.log, err = console.error, sleep = pause } = {}) {
  for (let attempt = 1; attempt <= ATTEMPTS; attempt += 1) {
    const r = run("go", LIST_ARGS, { cwd: dir, env, encoding: "utf8", maxBuffer: 1 << 27, stdio: ["ignore", "ignore", "pipe"] });
    if (r.status === 0) return true;
    const text = String(r.stderr ?? "").trim();
    if (attempt === ATTEMPTS) {
      if (text) out(text);
      err(`::error::loading the Go modules failed ${ATTEMPTS} times in ${dir}`);
      return false;
    }
    out(`::warning::loading the Go modules failed in ${dir} (attempt ${attempt}); retrying`);
    sleep(attempt * 10);
  }
  return false;
}

export function main(argv, io) {
  return ready({ dir: argv[0] ?? process.cwd() }, io) ? 0 : 1;
}

if (isEntrypoint(import.meta.url)) process.exit(main(process.argv.slice(2)));
