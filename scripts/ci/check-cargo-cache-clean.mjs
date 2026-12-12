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
// The rule: every RUN in a tracked Containerfile/Dockerfile that mounts a
// cache at /usr/local/cargo/registry or /usr/local/cargo/git (key `target`,
// `dst` or `destination`) must run with CARGO_CACHE_AUTO_CLEAN_FREQUENCY=never
// IN EFFECT AT THAT RUN: set earlier in its stage, or in the stage it is built
// FROM, with the nearest setting winning (a later `ENV ...=1 day` turns it
// back on; an ENV after the RUN does not protect it). Reads tracked files only,
// needs no toolchain and no network. A floor guards the parse: every tracked
// Containerfile that names `cargo ` must yield at least one such RUN, so a
// mount spelling this script stops recognising fails instead of passing.
//
// Usage: node scripts/ci/check-cargo-cache-clean.mjs [repo root]
import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const CARGO_CACHES = new Set(["/usr/local/cargo/registry", "/usr/local/cargo/git"]);
const VARIABLE = "CARGO_CACHE_AUTO_CLEAN_FREQUENCY";

/** True when a RUN instruction mounts a BuildKit cache at a cargo cache path. */
export function mountsCargoCache(run) {
  for (const [, spec] of run.matchAll(/--mount=(\S+)/g)) {
    const options = new Map(spec.split(",").map((o) => {
      const at = o.indexOf("=");
      return at < 0 ? [o.toLowerCase(), ""] : [o.slice(0, at).toLowerCase(), o.slice(at + 1).replace(/^["']|["']$/g, "")];
    }));
    const target = options.get("target") ?? options.get("dst") ?? options.get("destination");
    if (options.get("type") === "cache" && target !== undefined && CARGO_CACHES.has(target.replace(/\/+$/, ""))) return true;
  }
  return false;
}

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

/**
 * The floor: a RUN that mounts a cache and names /usr/local/cargo but is not
 * recognised above means a mount spelling this parser does not read. It fails,
 * so a new spelling cannot pass by being invisible.
 */
export function unrecognised(text) {
  return instructions(text).flatMap(({ line, text: ins }) =>
    /^RUN\s/i.test(ins) && /--mount=\S*type=cache/.test(ins) && /\/usr\/local\/cargo\/(?:registry|git)\b/.test(ins) && !mountsCargoCache(ins)
      ? [`RUN at line ${line} mounts a cache and names a cargo cache path, but this check cannot read the mount; update scripts/ci/check-cargo-cache-clean.mjs`]
      : []);
}

/** Problems in one Containerfile's text: cargo-cache RUNs that may auto-clean. */
export function uncleanStages(text) {
  const byName = new Map();
  let stage = null;
  let count = 0;
  const problems = [];
  for (const { line, text: ins } of instructions(text)) {
    const [keyword = "", ...rest] = ins.split(/\s+/);
    const args = rest.join(" ");
    const kw = keyword.toUpperCase();
    if (kw === "FROM") {
      const from = /^(?:--\S+\s+)*(\S+)(?:\s+AS\s+(\S+))?/i.exec(args);
      const parent = byName.get(from?.[1]?.toLowerCase() ?? "");
      // A stage starts with its parent's environment; an image starts unset.
      stage = { name: from?.[2] ?? `at line ${line}`, line, value: parent ? parent.value : undefined };
      if (from?.[2]) byName.set(from[2].toLowerCase(), stage);
    } else if (stage === null) {
      continue;
    } else if (kw === "ENV") {
      for (const [key, value] of envPairs(args)) if (key === VARIABLE) stage.value = value;
    } else if (kw === "RUN" && mountsCargoCache(ins)) {
      count += 1;
      if (stage.value !== "never") {
        const now = stage.value === undefined ? "unset" : `"${stage.value}"`;
        problems.push(`stage ${stage.name}: RUN at line ${line} mounts a cargo cache while ${VARIABLE} is ${now}; set ${VARIABLE}=never before it, in this stage or the one it is built FROM`);
      }
    }
  }
  return { count, problems };
}

export function check(root) {
  const files = execFileSync("git", ["ls-files", "--", "*Containerfile*", "*Dockerfile*"], { cwd: root, encoding: "utf8" })
    .split("\n")
    .filter(Boolean);
  let count = 0;
  const problems = [];
  for (const file of files) {
    const text = readFileSync(path.join(root, file), "utf8");
    const result = uncleanStages(text);
    count += result.count;
    problems.push(...result.problems.map((p) => `${file}: ${p}`));
    problems.push(...unrecognised(text).map((p) => `${file}: ${p}`));
  }
  if (count === 0) problems.push("found no RUN that mounts a cargo cache: the check reads nothing");
  return { count, problems };
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const { count, problems } = check(process.argv[2] ?? process.cwd());
  for (const problem of problems) console.error(`::error::${problem}`);
  if (problems.length > 0) process.exit(1);
  console.log(`Cargo cache clean: ${count} RUN(s) mount a shared cargo cache, and none auto-cleans it.`);
}
