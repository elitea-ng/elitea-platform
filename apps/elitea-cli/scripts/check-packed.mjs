#!/usr/bin/env node
// The tarball holds every file the command needs and nothing it should not.
//
// Reads the file list `npm pack --dry-run --json` would pack, follows every
// relative import from the entry point of each `bin`, and fails when an imported
// file is not in the list, when the shared core is not in it, or when source,
// tests or credentials-like files are. A host that installs the tarball loads
// exactly these files. Run it after `npm run build`.
import { execFileSync } from "node:child_process";
import { existsSync, readFileSync } from "node:fs";
import { dirname, join, normalize } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

const IMPORT = /(?:^|\n)\s*(?:import|export)\s[^;]*?from\s*["'](\.[^"']+)["']|import\(\s*["'](\.[^"']+)["']\s*\)|(?:^|\n)\s*import\s*["'](\.[^"']+)["']/g;

/** The relative specifiers a source file names. */
export function relativeImports(text) {
  const found = [];
  for (const match of text.matchAll(IMPORT)) found.push(match[1] ?? match[2] ?? match[3]);
  return found;
}

/** Problems found: each file reachable from `entries` (read through `read`) must be in `packed`. */
export function missingFromPack({ entries, packed, read }) {
  const inPack = new Set(packed);
  const problems = [];
  const seen = new Set();
  const queue = entries.map((e) => normalize(e));
  while (queue.length > 0) {
    const file = queue.shift();
    if (seen.has(file)) continue;
    seen.add(file);
    if (!inPack.has(file)) {
      problems.push(`${file} is reached but not in the package`);
      continue;
    }
    const text = read(file);
    if (text === undefined) continue;
    for (const spec of relativeImports(text)) {
      const target = normalize(join(dirname(file), spec));
      if (/\.(?:ts|mjs|js|json)$/.test(target)) queue.push(target);
    }
  }
  return problems;
}

/** Files that must not ship: sources, tests, lockfiles' neighbours, anything that looks like a credential. */
export function unwanted(packed) {
  return packed.filter((f) => /^(src|tests|scripts)\//.test(f) || /(^|\/)(\.env|session\.json|.*\.pem|.*\.key)$/.test(f) || f.startsWith("node_modules/"));
}

if (import.meta.url === pathToFileURL(process.argv[1] ?? "").href) {
  const root = join(dirname(fileURLToPath(import.meta.url)), "..");
  const pkg = JSON.parse(readFileSync(join(root, "package.json"), "utf8"));
  const out = JSON.parse(execFileSync("npm", ["pack", "--dry-run", "--json", "--ignore-scripts"], { cwd: root, encoding: "utf8", stdio: ["ignore", "pipe", "ignore"] }));
  const packed = out[0].files.map((f) => f.path);
  const entries = Object.values(pkg.bin ?? {}).map((e) => e.replace(/^\.\//, ""));
  const problems = missingFromPack({
    entries,
    packed,
    read: (file) => (existsSync(join(root, file)) ? readFileSync(join(root, file), "utf8") : undefined),
  });
  if (!packed.includes("dist/cli.js")) problems.push("dist/cli.js is not in the package: run `npm run build` first");
  if (!packed.some((f) => f.startsWith("dist/core/"))) problems.push("dist/core is not in the package: the shared client core is missing");
  for (const f of unwanted(packed)) problems.push(`${f} must not be in the package`);
  if (problems.length > 0) {
    for (const p of problems) console.error(`elitea-cli pack: ${p}`);
    process.exit(1);
  }
  console.log(`elitea-cli pack: ${packed.length} files, every import is in the package`);
}
