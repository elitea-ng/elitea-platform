#!/usr/bin/env node
// Cargo never auto-cleans a cache that parallel image builds share.
//
// Every Rust image mounts the same BuildKit cache at /usr/local/cargo/registry
// (and /usr/local/cargo/git), and one bake builds several of them at once. Cargo's
// last-use record of that cache, /usr/local/cargo/.global-cache, is NOT in
// the mount: it lives in each image's own layer, written when the layer was
// built (cargo-auditable's install), and a layer imported from the registry
// cache can be months old. Once a day, a `cargo fetch` or `cargo build` that
// is online runs cargo's auto-clean against that stale record and deletes
// extracted sources it believes unused for a month, while another image's
// build is compiling from them. Cargo spawns rustc with the crate's source
// directory as its working directory, so the victim fails with
//   could not execute process `.../bin/rustc --crate-name cfg_if ...`
//   No such file or directory (os error 2)
// (nightly-real-llm runs 48860091443 and 49009068691; cfg-if 1.0.4 is a crate
// only the worker and cargo-auditable lock, so its extraction was "unused").
//
// The rule: every Containerfile/Dockerfile stage with a RUN that mounts a
// cache at /usr/local/cargo/registry or /usr/local/cargo/git must have
// `CARGO_CACHE_AUTO_CLEAN_FREQUENCY=never` set, in that stage or one it is
// built FROM. Reads tracked files only, needs no toolchain and no network, and
// fails if it finds fewer stages than MIN_CACHE_STAGES (a pattern that stopped
// matching must not pass).
//
// Usage: node scripts/ci/check-cargo-cache-clean.mjs [repo root]
import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

export const MIN_CACHE_STAGES = 19;
const CARGO_CACHE = /--mount=(?:\S*,)?type=cache,(?:\S*,)?target=\/usr\/local\/cargo\/(?:registry|git)\b|--mount=(?:\S*,)?target=\/usr\/local\/cargo\/(?:registry|git)\b(?:\S*,)?\S*type=cache/;

/** The logical instructions of a Containerfile: continuations joined, comments dropped. */
function instructions(text) {
  const out = [];
  let current = null;
  for (const [index, raw] of text.split(/\r?\n/).entries()) {
    const line = raw.trim();
    if (current === null && (line === "" || line.startsWith("#"))) continue;
    if (current !== null && line.startsWith("#")) continue;
    const body = line.endsWith("\\") ? line.slice(0, -1) : line;
    if (current === null) current = { line: index + 1, text: body };
    else current.text += ` ${body}`;
    if (!line.endsWith("\\")) {
      out.push(current);
      current = null;
    }
  }
  if (current !== null) out.push(current);
  return out;
}

/** KEY=VALUE pairs of an ENV instruction (both ENV forms). */
function envPairs(args) {
  const tokens = args.match(/(?:[^\s"']+|"[^"]*"|'[^']*')+/g) ?? [];
  const unquote = (v) => v.replace(/^(["'])(.*)\1$/, "$2");
  if (tokens.length > 0 && !tokens[0].includes("=")) {
    return [[tokens[0], unquote(tokens.slice(1).join(" "))]];
  }
  return tokens.map((t) => {
    const at = t.indexOf("=");
    return [t.slice(0, at), unquote(t.slice(at + 1))];
  });
}

/** Problems in one Containerfile's text: cargo-cache stages that may auto-clean. */
export function uncleanStages(text) {
  const stages = [];
  const byName = new Map();
  for (const { line, text: ins } of instructions(text)) {
    const [keyword = "", ...rest] = ins.split(/\s+/);
    const args = rest.join(" ");
    const kw = keyword.toUpperCase();
    if (kw === "FROM") {
      const from = /^(?:--\S+\s+)*(\S+)(?:\s+AS\s+(\S+))?/i.exec(args);
      const parent = byName.get(from?.[1]?.toLowerCase() ?? "") ?? null;
      const stage = { name: from?.[2] ?? `stage ${stages.length}`, line, parent, never: false, cacheRun: null };
      stages.push(stage);
      if (from?.[2]) byName.set(from[2].toLowerCase(), stage);
    } else if (stages.length === 0) {
      continue;
    } else if (kw === "ENV") {
      for (const [key, value] of envPairs(args)) {
        if (key === "CARGO_CACHE_AUTO_CLEAN_FREQUENCY") stages.at(-1).never = value === "never";
      }
    } else if (kw === "RUN" && CARGO_CACHE.test(ins) && stages.at(-1).cacheRun === null) {
      stages.at(-1).cacheRun = line;
    }
  }
  const inherited = (stage) => {
    for (let s = stage; s; s = s.parent) if (s.never) return true;
    return false;
  };
  const cacheStages = stages.filter((s) => s.cacheRun !== null);
  return {
    count: cacheStages.length,
    problems: cacheStages
      .filter((s) => !inherited(s))
      .map((s) => `stage ${s.name} (line ${s.line}): RUN at line ${s.cacheRun} mounts a cargo cache, but CARGO_CACHE_AUTO_CLEAN_FREQUENCY=never is not set in it or a stage it is built FROM`),
  };
}

export function check(root) {
  const files = execFileSync("git", ["ls-files", "--", "*Containerfile*", "*Dockerfile*"], { cwd: root, encoding: "utf8" })
    .split("\n")
    .filter(Boolean);
  let count = 0;
  const problems = [];
  for (const file of files) {
    const result = uncleanStages(readFileSync(path.join(root, file), "utf8"));
    count += result.count;
    problems.push(...result.problems.map((p) => `${file}: ${p}`));
  }
  if (count < MIN_CACHE_STAGES) {
    problems.push(`found ${count} stage(s) that mount a cargo cache, expected at least ${MIN_CACHE_STAGES}: the pattern no longer matches`);
  }
  return { count, problems };
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const { count, problems } = check(process.argv[2] ?? process.cwd());
  for (const problem of problems) console.error(`::error::${problem}`);
  if (problems.length > 0) process.exit(1);
  console.log(`Cargo cache clean: ${count} stage(s) mount a shared cargo cache, and none auto-cleans it.`);
}
