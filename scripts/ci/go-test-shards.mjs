#!/usr/bin/env node
// Split the Go workspace tests into shards, and prove that the split is complete.
//
// WHY THIS EXISTS
//
// The ci-go.yml Test job ran every workspace package in one job. On main it
// took 20 to 40 minutes (measured 2026-11-02 and 2026-11-03). One package,
// services/elitea-main/internal/infra/db/repos, ran for 6 to 10 minutes, and
// it started last. Now the job is a matrix of shards. Each shard runs on its
// own runner with its own services.
//
// A split is dangerous when it loses a package: the shards pass, and nobody
// sees that a package did not run. This script therefore makes the split a
// checked fact, not a hope:
//
//   1. It reads the package list from the go tool at run time. It does not
//      keep a copy of the list.
//   2. Each package goes to exactly one shard. A package that matches no
//      shard is an error. A package that two shards claim with the same
//      specificity is an error.
//   3. A pattern that selects no package is an error (a stale pattern). A
//      shard that selects no package is an error.
//   4. Every shard computes its own selection with the same function, so the
//      plan job and the shards cannot disagree.
//
// THE SHARD FILE (scripts/go/test-shards.json)
//
// Each shard has a name, a `storage` flag (true starts the storage
// emulators), and a list of patterns. A pattern is a directory path relative
// to the repository root:
//
//   services/elitea-main/internal/api        this package only
//   services/elitea-main/internal/api/...    this package and every package below it
//   ...                                      every package (the catch-all)
//
// The MOST SPECIFIC pattern wins. An exact path is more specific than a
// `/...` pattern on the same path. A longer path is more specific than a
// shorter one. So `internal/api/...` in one shard and
// `internal/api/v2/eliteacore` in another shard do not conflict: eliteacore
// goes to the second shard.
//
// ONE PACKAGE ON SEVERAL SHARDS (a package that is longer than a shard should be)
//
// A pattern that is an exact package path may end in `#<index>/<count>`:
//
//   services/elitea-main/internal/infra/db/repos#1/2    part 1 of 2
//
// The parts of a package must be complete: every index 1..count appears
// exactly one time, each in a different shard, and all with the same count.
// A missing, doubled, mixed (a part and a whole claim) or out-of-range part
// is an error of `check`, so a part that nobody runs cannot be lost.
//
// At run time scripts/go/workspace-run.sh asks this script for the `-run`
// expression of the part (`test-filter`). The script lists the top-level
// tests of the compiled test binary (`go test -list`), drops the benchmarks
// (`go test` does not run them), sorts the names, and gives name number i
// (counting from 0) to part (i mod count) + 1. The rule needs no input but
// the list, so every shard computes the same partition. Each part runs its
// names with one anchored expression, `^(?:A|B|...)$`; the subtests of a test
// run with it, because `-run` matches the top level only. Then the script
// lists the tests again with that expression and fails unless the answer is
// exactly the names of the part. So every Test, Example and Fuzz function is
// in exactly one part: the rule is a partition (a unit test holds that), and
// the expression is proved to select the part and nothing else. A list that
// holds fewer tests than parts, a name that is not a Test, Example, Fuzz or
// Benchmark, and an expression too long for the command line are errors.
//
// Usage:
//
//   node scripts/ci/go-test-shards.mjs check
//       Read the workspace, assign every package, print one line per shard,
//       and fail on any error above.
//   node scripts/ci/go-test-shards.mjs matrix
//       The same check, then print the GitHub Actions matrix as JSON:
//       {"include":[{"name":"...","storage":true}, ...]}.
//   node scripts/ci/go-test-shards.mjs select <shard> <out-file>
//       The same check, then write the packages of one shard to <out-file>,
//       one `<module dir><TAB><import path>` line per package, and a third
//       `<TAB><index>/<count>` field for a package that is split.
//       scripts/go/workspace-run.sh reads that file (ELITEA_GO_PACKAGES_FILE).
//   node scripts/ci/go-test-shards.mjs test-filter [--race] <import path> <index>/<count>
//       Run in the module directory. Print the `-run` expression of one part
//       of one package (see above). `--race` lists with the race detector, so
//       the build is the one that the run reuses.
//   node scripts/ci/go-test-shards.mjs collect-coverage <out-dir>
//       Copy <module>/coverage.out of each workspace module to
//       <out-dir>/<module>/coverage.out. Fail if there is no profile.
//   node scripts/ci/go-test-shards.mjs merge-coverage <in-dir> <out-dir>
//       <in-dir> holds one directory per shard. Join the profiles of the same
//       module into <out-dir>/<module>/coverage.out. The shards hold different
//       packages, except the parts of a split package: those profiles hold the
//       same blocks, so a block that appears in several profiles is written
//       once, with its counts added (`mode: set`: the larger count).
//
// Environment: ELITEA_GO_TEST_SHARDS names a different shard file (tests use it).

import { execFileSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const scriptDir = path.dirname(fileURLToPath(import.meta.url));
export const repoRoot = path.resolve(scriptDir, "..", "..");
export const defaultShardFile = path.join(repoRoot, "scripts", "go", "test-shards.json");

const NAME = /^[a-z0-9][a-z0-9-]*$/;

const PART = /^(.*)#([0-9]+)\/([0-9]+)$/;
// The most parts one package may have. More than this is a mistake, not a plan.
export const MAX_PARTS = 8;

// Split `path#1/2` into {base: "path", part: {index: 1, count: 2}}. A pattern
// without `#` has part null. Throw on a part that is not 1 <= index <= count,
// or whose count is under 2 or over MAX_PARTS.
export function parsePattern(pattern) {
  if (!pattern.includes("#")) {
    return { base: pattern, part: null };
  }
  const match = PART.exec(pattern);
  if (!match) {
    throw new Error(`bad part in pattern ${JSON.stringify(pattern)}: write path#<index>/<count>`);
  }
  const index = Number(match[2]);
  const count = Number(match[3]);
  if (count < 2 || count > MAX_PARTS || index < 1 || index > count) {
    throw new Error(`bad part in pattern ${JSON.stringify(pattern)}: the count must be 2 to ${MAX_PARTS} and the index 1 to the count`);
  }
  return { base: match[1], part: { index, count } };
}

// Return the specificity of `pattern` for the package directory `dir`, or -1
// when the pattern does not match. Both are relative to the repository root,
// with forward slashes.
export function specificity(pattern, dir) {
  pattern = parsePattern(pattern).base;
  if (pattern === "...") {
    return 0;
  }
  if (pattern.endsWith("/...")) {
    const prefix = pattern.slice(0, -4);
    if (dir === prefix || dir.startsWith(prefix + "/")) {
      // `x/...` is less specific than the exact `x`, which scores 2 * length + 1.
      return 2 * prefix.length;
    }
    return -1;
  }
  return dir === pattern ? 2 * pattern.length + 1 : -1;
}

// Read and check the shard file. Throw on a file that the rules above reject.
export function parseShards(text, source = "test-shards.json") {
  let data;
  try {
    data = JSON.parse(text);
  } catch (error) {
    throw new Error(`${source}: not valid JSON: ${error.message}`);
  }
  if (!data || !Array.isArray(data.shards) || data.shards.length === 0) {
    throw new Error(`${source}: "shards" must be a non-empty list`);
  }
  const names = new Set();
  return data.shards.map((shard, index) => {
    const where = `${source}: shard ${index}`;
    if (!shard || typeof shard.name !== "string" || !NAME.test(shard.name)) {
      throw new Error(`${where}: "name" must match ${NAME}`);
    }
    if (names.has(shard.name)) {
      throw new Error(`${where}: the name "${shard.name}" is used two times`);
    }
    names.add(shard.name);
    if (typeof shard.storage !== "boolean") {
      throw new Error(`${where} (${shard.name}): "storage" must be true or false`);
    }
    if (!Array.isArray(shard.packages) || shard.packages.length === 0) {
      throw new Error(`${where} (${shard.name}): "packages" must be a non-empty list`);
    }
    for (const full of shard.packages) {
      let pattern = full;
      if (typeof full === "string") {
        let parsed;
        try {
          parsed = parsePattern(full);
        } catch (error) {
          throw new Error(`${where} (${shard.name}): ${error.message}`);
        }
        pattern = parsed.base;
        if (parsed.part && (pattern === "..." || pattern.endsWith("/..."))) {
          throw new Error(`${where} (${shard.name}): a part belongs to one package, not to a "..." pattern: ${full}`);
        }
      }
      if (typeof pattern !== "string" || pattern === "" || pattern.startsWith("/") || pattern.endsWith("/") || pattern.split("/").includes("..") || pattern.includes("\\")) {
        throw new Error(`${where} (${shard.name}): bad pattern ${JSON.stringify(pattern)}`);
      }
      if (pattern !== "..." && pattern.includes("...") && !pattern.endsWith("/...")) {
        throw new Error(`${where} (${shard.name}): "..." is allowed only as the full pattern or as a "/..." suffix: ${pattern}`);
      }
    }
    return { name: shard.name, storage: shard.storage, packages: [...shard.packages] };
  });
}

// Give each package to one shard, or, for a package that is split, one part to
// each of the shards that claim a part. `packages` is a list of
// {module, dir, importPath}, with `module` and `dir` relative to the root.
// Return {byShard, errors}. A package that goes to a shard as a part carries
// `part: {index, count}` there. A non-empty `errors` means the split is not safe.
export function assign(shards, packages) {
  const errors = [];
  const byShard = new Map(shards.map((shard) => [shard.name, []]));
  const used = new Set();
  if (packages.length === 0) {
    errors.push("the workspace lists no package; an empty split cannot pass");
    return { byShard, errors };
  }
  for (const pkg of packages) {
    let best = -1;
    let winners = [];
    for (const shard of shards) {
      for (const pattern of shard.packages) {
        const score = specificity(pattern, pkg.dir);
        if (score < 0 || score < best) {
          continue;
        }
        if (score > best) {
          best = score;
          winners = [];
        }
        winners.push({ shard: shard.name, pattern, part: parsePattern(pattern).part });
      }
    }
    const shardNames = [...new Set(winners.map((winner) => winner.shard))];
    if (shardNames.length === 0) {
      errors.push(`package ${pkg.dir} is in no shard`);
      continue;
    }
    if (winners.some((winner) => winner.part)) {
      const problem = partsProblem(winners);
      if (problem) {
        errors.push(`package ${pkg.dir}: ${problem}`);
        continue;
      }
      for (const winner of winners) {
        used.add(`${winner.shard}\u0000${winner.pattern}`);
        byShard.get(winner.shard).push({ ...pkg, part: winner.part });
      }
      continue;
    }
    if (shardNames.length > 1) {
      errors.push(`package ${pkg.dir} is in ${shardNames.length} shards (${shardNames.join(", ")}) with the same specificity`);
      continue;
    }
    for (const winner of winners) {
      used.add(`${winner.shard}\u0000${winner.pattern}`);
    }
    byShard.get(shardNames[0]).push(pkg);
  }
  for (const shard of shards) {
    for (const pattern of shard.packages) {
      if (!used.has(`${shard.name}\u0000${pattern}`)) {
        errors.push(`shard ${shard.name}: pattern ${pattern} selects no package (stale)`);
      }
    }
    if (byShard.get(shard.name).length === 0) {
      errors.push(`shard ${shard.name} selects no package`);
    }
  }
  return { byShard, errors };
}

// The winners of one package include a part. Return a description of what is
// wrong with them, or "" when they are the complete set of parts, each in a
// shard of its own.
function partsProblem(winners) {
  if (winners.some((winner) => !winner.part)) {
    return "a shard claims the whole package and another claims a part of it";
  }
  const counts = new Set(winners.map((winner) => winner.part.count));
  if (counts.size > 1) {
    return `its parts disagree on the count (${[...counts].sort().join(", ")})`;
  }
  const count = winners[0].part.count;
  const seen = new Map();
  for (const winner of winners) {
    const key = winner.part.index;
    if (seen.has(key)) {
      return `part ${key}/${count} is claimed two times (${seen.get(key)}, ${winner.shard})`;
    }
    seen.set(key, winner.shard);
  }
  const missing = [];
  for (let index = 1; index <= count; index += 1) {
    if (!seen.has(index)) {
      missing.push(`${index}/${count}`);
    }
  }
  if (missing.length > 0) {
    return `part ${missing.join(", ")} is in no shard, so its tests would not run`;
  }
  if (new Set(seen.values()).size !== count) {
    return "two parts are in the same shard; a split that runs in one job saves nothing";
  }
  return "";
}

// ---- Parts of a package: the run-time half ---------------------------------

// The longest `-run` expression that this script prints. One command-line
// argument may hold 131072 bytes on Linux (MAX_ARG_STRLEN); the flag name and
// the margin take the rest. A longer expression means: use more parts.
export const MAX_RUN_EXPRESSION_BYTES = 100000;

// Read the top-level test names out of the output of `go test -list .`.
// Return the Test, Example and Fuzz names. A benchmark is dropped: a test run
// does not run it. A line that is not a name is skipped only when it is the
// package's own `ok` / `?` line or empty; any other identifier is an error, so
// a new kind of function cannot vanish from the split.
export function parseTestList(output) {
  const names = [];
  for (const raw of output.split("\n")) {
    const line = raw.trim();
    if (line === "" || /^(ok|\?|FAIL|PASS|coverage:)(\s|$)/.test(line)) {
      continue;
    }
    if (!/^[\p{L}\p{N}_]+$/u.test(line)) {
      throw new Error(`go test -list printed a line this script cannot read: ${JSON.stringify(line)}`);
    }
    if (/^Benchmark/.test(line)) {
      continue;
    }
    if (!/^(Test|Example|Fuzz)/.test(line)) {
      throw new Error(`go test -list printed ${JSON.stringify(line)}, which is not a Test, Example, Fuzz or Benchmark`);
    }
    names.push(line);
  }
  if (new Set(names).size !== names.length) {
    throw new Error("go test -list printed a name two times");
  }
  return names.sort();
}

// Give name number i of the sorted list to part (i mod count) + 1. Return
// `count` lists, which together are exactly `names`, with no name twice.
export function partition(names, count) {
  if (!Number.isInteger(count) || count < 2) {
    throw new Error(`a package is split into 2 or more parts, not ${count}`);
  }
  if (names.length < count) {
    throw new Error(`the package has ${names.length} test(s), fewer than its ${count} parts; a part would run nothing`);
  }
  const sorted = [...names].sort();
  const parts = Array.from({ length: count }, () => []);
  sorted.forEach((name, i) => parts[i % count].push(name));
  return parts;
}

// One anchored expression for a list of names. `go test -run` splits an
// expression at "/" into one expression per level of subtest, so a name
// without "/" selects its test and every subtest of it.
export function runExpression(names) {
  const quoted = names.map((name) => name.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"));
  return `^(?:${quoted.join("|")})$`;
}

// The `-run` expression of part `index` of `count` for the package in the
// current directory (a module directory), or throw. `run` is execFileSync.
export function testFilter({ importPath, index, count, race = false }, run = execFileSync) {
  const list = (expression) => {
    const args = ["test", "-list", expression, ...(race ? ["-race"] : []), importPath];
    return parseTestList(run("go", args, { encoding: "utf8", maxBuffer: 256 * 1024 * 1024, stdio: ["ignore", "pipe", "inherit"] }));
  };
  const names = list(".");
  const mine = partition(names, count)[index - 1];
  const expression = runExpression(mine);
  if (Buffer.byteLength(expression) > MAX_RUN_EXPRESSION_BYTES) {
    throw new Error(`${importPath}: part ${index}/${count} needs a ${Buffer.byteLength(expression)}-byte -run expression (limit ${MAX_RUN_EXPRESSION_BYTES}); use more parts`);
  }
  const selected = list(expression);
  if (selected.length !== mine.length || selected.some((name, i) => name !== mine[i])) {
    throw new Error(`${importPath}: the -run expression of part ${index}/${count} selects ${selected.length} test(s), not the ${mine.length} that the part owns`);
  }
  console.error(`go-test-shards: ${importPath} part ${index}/${count}: ${mine.length} of ${names.length} test(s), ${Buffer.byteLength(expression)}-byte -run expression`);
  return expression;
}

function toSlash(p) {
  return p.split(path.sep).join("/");
}

function relative(root, dir) {
  const rel = toSlash(path.relative(root, dir));
  return rel === "" ? "." : rel;
}

// Ask the go tool for every workspace module and every package in it.
// `-find` does not resolve imports, so it needs no module download.
export function listWorkspacePackages(root = repoRoot, run = execFileSync) {
  const modulesOut = run("go", ["list", "-m", "-f", "{{.Dir}}"], { cwd: root, encoding: "utf8" });
  const modules = modulesOut.split("\n").map((line) => line.trim()).filter(Boolean);
  if (modules.length === 0) {
    throw new Error("go list -m named no workspace module");
  }
  const packages = [];
  for (const moduleDir of modules) {
    const out = run("go", ["list", "-e", "-find", "-f", "{{.ImportPath}}\t{{.Dir}}", "./..."], { cwd: moduleDir, encoding: "utf8" });
    for (const line of out.split("\n")) {
      if (!line.trim()) {
        continue;
      }
      const [importPath, dir] = line.split("\t");
      if (!importPath || !dir) {
        throw new Error(`go list printed a line this script cannot read: ${JSON.stringify(line)}`);
      }
      packages.push({ module: relative(root, moduleDir), dir: relative(root, dir), importPath });
    }
  }
  return { modules: modules.map((dir) => relative(root, dir)), packages };
}

function loadPlan() {
  const file = process.env.ELITEA_GO_TEST_SHARDS || defaultShardFile;
  const shards = parseShards(fs.readFileSync(file, "utf8"), path.relative(repoRoot, file) || file);
  const { modules, packages } = listWorkspacePackages();
  const { byShard, errors } = assign(shards, packages);
  if (errors.length > 0) {
    for (const error of errors) {
      console.error(`go-test-shards: ${error}`);
    }
    throw new Error(`the shard split has ${errors.length} error(s); fix ${path.relative(repoRoot, file)}`);
  }
  return { shards, modules, packages, byShard };
}

function report(plan) {
  console.error(`go-test-shards: ${plan.packages.length} package(s) in ${plan.modules.length} module(s), ${plan.shards.length} shard(s)`);
  for (const shard of plan.shards) {
    const pkgs = plan.byShard.get(shard.name);
    const parts = pkgs.filter((pkg) => pkg.part).map((pkg) => `${path.posix.basename(pkg.dir)} ${pkg.part.index}/${pkg.part.count}`);
    const moduleCount = new Set(pkgs.map((pkg) => pkg.module)).size;
    console.error(`  ${shard.name.padEnd(12)} ${String(pkgs.length).padStart(4)} package(s) in ${moduleCount} module(s)${shard.storage ? ", storage emulators" : ""}${parts.length > 0 ? `, split: ${parts.join(", ")}` : ""}`);
  }
}

// Read every profile below `dir`, keyed by its path relative to `dir`.
function findProfiles(dir) {
  const found = [];
  const walk = (current) => {
    for (const entry of fs.readdirSync(current, { withFileTypes: true })) {
      const full = path.join(current, entry.name);
      if (entry.isDirectory()) {
        walk(full);
      } else if (entry.isFile() && entry.name === "coverage.out") {
        found.push(full);
      }
    }
  };
  walk(dir);
  return found;
}

// Join Go coverage profiles. Each profile starts with one `mode:` line. All
// profiles must use the same mode, or the joined file is not valid.
//
// The profiles of different packages hold different blocks, and the join keeps
// them as they are. The parts of one split package each hold ALL its blocks
// (each part instruments the whole package and runs some of its tests), so a
// block can appear in several profiles. It is written once: its counts are
// added in `count` and `atomic` mode, and the larger one is kept in `set`
// mode. A block that two profiles describe with a different statement count
// is not the same code, and the join fails.
export function joinProfiles(texts) {
  let mode = null;
  const blocks = new Map();
  for (const text of texts) {
    const lines = text.split("\n").filter((line) => line !== "");
    if (lines.length === 0) {
      continue;
    }
    if (!lines[0].startsWith("mode: ")) {
      throw new Error(`a coverage profile must start with "mode: ", got ${JSON.stringify(lines[0])}`);
    }
    if (mode !== null && lines[0] !== mode) {
      throw new Error(`coverage profiles use different modes: ${mode} and ${lines[0]}`);
    }
    mode = lines[0];
    for (const line of lines.slice(1)) {
      const match = /^(.+:\d+\.\d+,\d+\.\d+) (\d+) (\d+)$/.exec(line);
      if (!match) {
        throw new Error(`a coverage line this script cannot read: ${JSON.stringify(line)}`);
      }
      const [, key, statements, count] = match;
      const seen = blocks.get(key);
      if (!seen) {
        blocks.set(key, { statements, count: Number(count) });
        continue;
      }
      if (seen.statements !== statements) {
        throw new Error(`coverage block ${key} has ${seen.statements} and ${statements} statements in two profiles`);
      }
      seen.count = mode === "mode: set" ? Math.max(seen.count, Number(count)) : seen.count + Number(count);
    }
  }
  if (mode === null) {
    throw new Error("no coverage profile holds a mode line");
  }
  return [mode, ...[...blocks].map(([key, block]) => `${key} ${block.statements} ${block.count}`)].join("\n") + "\n";
}

export function mergeCoverage(inDir, outDir) {
  const groups = new Map();
  for (const shardDir of fs.readdirSync(inDir, { withFileTypes: true })) {
    if (!shardDir.isDirectory()) {
      continue;
    }
    const base = path.join(inDir, shardDir.name);
    for (const file of findProfiles(base)) {
      const key = toSlash(path.relative(base, file));
      if (!groups.has(key)) {
        groups.set(key, []);
      }
      groups.get(key).push(fs.readFileSync(file, "utf8"));
    }
  }
  if (groups.size === 0) {
    throw new Error(`no coverage.out below ${inDir}; an empty merge cannot pass`);
  }
  for (const [key, texts] of groups) {
    const target = path.join(outDir, key);
    fs.mkdirSync(path.dirname(target), { recursive: true });
    fs.writeFileSync(target, joinProfiles(texts));
  }
  return [...groups.keys()].sort();
}

export function collectCoverage(outDir, root = repoRoot, run = execFileSync) {
  const modulesOut = run("go", ["list", "-m", "-f", "{{.Dir}}"], { cwd: root, encoding: "utf8" });
  const copied = [];
  for (const moduleDir of modulesOut.split("\n").map((line) => line.trim()).filter(Boolean)) {
    const source = path.join(moduleDir, "coverage.out");
    if (!fs.existsSync(source)) {
      continue;
    }
    const rel = relative(root, moduleDir);
    const target = path.join(outDir, rel, "coverage.out");
    fs.mkdirSync(path.dirname(target), { recursive: true });
    fs.copyFileSync(source, target);
    copied.push(rel);
  }
  if (copied.length === 0) {
    throw new Error("no workspace module holds a coverage.out; the test step wrote no profile");
  }
  return copied;
}

export function main(argv) {
  const [command, ...rest] = argv;
  switch (command) {
    case "check": {
      report(loadPlan());
      console.error("go-test-shards: every package is in exactly one shard");
      return 0;
    }
    case "matrix": {
      const plan = loadPlan();
      report(plan);
      process.stdout.write(JSON.stringify({ include: plan.shards.map((shard) => ({ name: shard.name, storage: shard.storage })) }) + "\n");
      return 0;
    }
    case "select": {
      const [name, outFile] = rest;
      if (!name || !outFile) {
        throw new Error("usage: go-test-shards.mjs select <shard> <out-file>");
      }
      const plan = loadPlan();
      if (!plan.byShard.has(name)) {
        throw new Error(`no shard is named ${name}`);
      }
      const pkgs = plan.byShard.get(name);
      fs.writeFileSync(outFile, pkgs.map((pkg) => `${pkg.module}\t${pkg.importPath}${pkg.part ? `\t${pkg.part.index}/${pkg.part.count}` : ""}\n`).join(""));
      report(plan);
      console.error(`go-test-shards: wrote ${pkgs.length} package(s) of shard ${name} to ${outFile}`);
      return 0;
    }
    case "collect-coverage": {
      const [outDir] = rest;
      if (!outDir) {
        throw new Error("usage: go-test-shards.mjs collect-coverage <out-dir>");
      }
      const copied = collectCoverage(outDir);
      console.error(`go-test-shards: collected ${copied.length} profile(s): ${copied.join(", ")}`);
      return 0;
    }
    case "merge-coverage": {
      const [inDir, outDir] = rest;
      if (!inDir || !outDir) {
        throw new Error("usage: go-test-shards.mjs merge-coverage <in-dir> <out-dir>");
      }
      const merged = mergeCoverage(inDir, outDir);
      console.error(`go-test-shards: merged ${merged.length} module profile(s): ${merged.join(", ")}`);
      return 0;
    }
    case "test-filter": {
      const args = rest.filter((arg) => arg !== "--race");
      const [importPath, spec] = args;
      const match = /^([0-9]+)\/([0-9]+)$/.exec(spec ?? "");
      if (args.length !== 2 || !importPath || !match) {
        throw new Error("usage: go-test-shards.mjs test-filter [--race] <import path> <index>/<count>");
      }
      const index = Number(match[1]);
      const count = Number(match[2]);
      if (index < 1 || index > count) {
        throw new Error(`part ${spec} is out of range`);
      }
      process.stdout.write(testFilter({ importPath, index, count, race: rest.includes("--race") }) + "\n");
      return 0;
    }
    default:
      throw new Error("usage: go-test-shards.mjs <check|matrix|select|test-filter|collect-coverage|merge-coverage> ...");
  }
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  try {
    process.exitCode = main(process.argv.slice(2));
  } catch (error) {
    console.error(`go-test-shards: ${error.message}`);
    process.exitCode = 1;
  }
}
