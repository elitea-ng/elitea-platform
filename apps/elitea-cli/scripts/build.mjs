#!/usr/bin/env node
// Compiles src (and the copy of the shared core in src/core) to dist with tsc.
// Node does not run TypeScript from inside node_modules, so the installed
// package has to hold JavaScript. The compiler is a development dependency; the
// package itself has no runtime dependency.
import { execFileSync } from "node:child_process";
import { rmSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const root = join(dirname(fileURLToPath(import.meta.url)), "..");
rmSync(join(root, "dist"), { recursive: true, force: true });
const tsc = join(root, "node_modules", "typescript", "bin", "tsc");
execFileSync(process.execPath, [tsc, "-p", "tsconfig.build.json", "--pretty", "false"], { cwd: root, stdio: "inherit" });
