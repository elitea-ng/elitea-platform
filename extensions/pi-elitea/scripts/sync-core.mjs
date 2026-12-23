#!/usr/bin/env node
// Copies the shared client core (libs/ts/elitea-client-core/src) into
// src/core, so that the package Pi installs holds it.
//
// Pi loads this extension's TypeScript from the installed package, and the npm
// tarball can hold only what is under this directory. The core's one home is
// libs/ts/elitea-client-core; src/core is a generated copy, ignored by git,
// made before the tests, the typecheck and every pack (the `pretest`,
// `pretypecheck` and `prepack` scripts), so an edit in the core is what the
// next test run and the next release use. `npm run check` then proves that
// the packed file set holds every file the entry point reaches
// (scripts/check-packed.mjs).
import { cpSync, mkdirSync, readdirSync, rmSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));
const source = join(here, "..", "..", "..", "libs", "ts", "elitea-client-core", "src");
const target = join(here, "..", "src", "core");

try {
  readdirSync(source);
} catch {
  console.error(`sync-core: ${source} is missing; run this from a checkout of the repository`);
  process.exit(1);
}
rmSync(target, { recursive: true, force: true });
mkdirSync(target, { recursive: true });
cpSync(source, target, { recursive: true });
