// Drop the module zips from the Go module cache before the cache is saved.
//
//     node scripts/ci/trim-go-cache.mjs [<GOMODCACHE>]      (default: $GOMODCACHE, else ~/go/pkg/mod)
//
// WHY (2026-12-22). Main's Actions cache held 8.97 GiB of entries every job reads, 3.2 GiB of them the two Go
// keys. The module cache holds each dependency twice: the zip it downloaded (`cache/download/**/*.zip`) and the
// tree it extracted from it. A build reads the extracted tree; the zip is read only to extract it again, or by
// `go mod verify`. Checked with a throwaway module: after the zips were deleted and the build cache removed,
// `go build` and `go vet` succeed from the extracted tree with no network, and `go mod download` fetches the
// zips again. So an exact hit (every job after the first) never needs them, and a miss that restores an older
// entry (a pull request that changes a go.sum) fetches them in the "Download Go modules" step it already runs.
//
// Only `*.zip` under `cache/download` goes: the `.mod`, `.info`, `.ziphash` and `lock` files stay, because the
// go command reads them to resolve a version and to find the extracted tree.

import fs from "node:fs";
import os from "node:os";
import path from "node:path";

import { isEntrypoint } from "./py-compat.mjs";

/** @returns {{files: number, bytes: number}} what was removed */
export function trimModuleZips(modCache, { fsApi = fs } = {}) {
  const root = path.join(modCache, "cache", "download");
  let files = 0;
  let bytes = 0;
  const walk = (dir) => {
    let entries;
    try {
      entries = fsApi.readdirSync(dir, { withFileTypes: true });
    } catch {
      return;
    }
    for (const e of entries) {
      const p = path.join(dir, e.name);
      if (e.isDirectory()) walk(p);
      else if (e.isFile() && e.name.endsWith(".zip")) {
        bytes += fsApi.statSync(p).size;
        fsApi.rmSync(p, { force: true });
        files += 1;
      }
    }
  };
  walk(root);
  return { files, bytes };
}

export function main(argv, { log = console.log, fsApi = fs, env = process.env } = {}) {
  const modCache = argv[0] || env.GOMODCACHE || path.join(os.homedir(), "go", "pkg", "mod");
  const { files, bytes } = trimModuleZips(modCache, { fsApi });
  log(`trim-go-cache: removed ${files} module zip(s), ${(bytes / 1024 ** 2).toFixed(0)} MiB, from ${modCache}/cache/download`);
  return 0;
}

if (isEntrypoint(import.meta.url)) process.exit(main(process.argv.slice(2)));
