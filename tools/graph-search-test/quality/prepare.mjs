#!/usr/bin/env node
// The documents of one run, as one file the runner reads (ADR-0055 Amendment 2, Q0.5).
//
//   node prepare.mjs --scope tune|core|full --out DIR [--repo DIR] [--questions FILE]
//
// Writes DIR/docs.jsonl: one line per document, {id, title, text, space, ext}.
//   * platform documents are read with `git show <revision>:<path>` at the
//     revision of corpus.json, never from the working tree;
//   * benchmark passages come from benchmark/musique-sample.jsonl, id `musique:<passage id>`.
//
// Scopes (a document is in a scope when it is named below):
//   smoke the documents of four tuning questions (SMOKE_IDS) and the passages of their pools: a few minutes of extraction, to see a run work;
//   tune  the documents the tuning questions cite, and the passages of the tuning benchmark questions;
//   core  every document some question cites, and every benchmark passage;
//   full  every document of corpus.json and every benchmark passage.
// A smaller scope is a subset of a larger one, so what the runner cached for it is reused.
//
// Standard library only.

import fs from "node:fs";
import path from "node:path";
import { execFileSync } from "node:child_process";
import { fileURLToPath } from "node:url";

const HERE = path.dirname(fileURLToPath(import.meta.url));
const SET = path.resolve(HERE, "..");
export const SCOPES = ["smoke", "tune", "core", "full"];
export const PREFIX = "musique:";
/** The questions of the smoke scope: the first tuning question of each group, by id. */
export function smokeIds(questions) {
  const groups = new Map();
  for (const q of [...questions].sort((a, b) => a.id.localeCompare(b.id))) {
    if (q.split !== "tune") continue;
    const key = `${q.source}/${q.kind}`;
    if (!groups.has(key)) groups.set(key, q.id);
  }
  return [...groups.values()].sort();
}
const DOC_ROOT = "apps/elitea-docs/src/content/docs/";

export function readJsonl(file) {
  return fs
    .readFileSync(file, "utf8")
    .split("\n")
    .filter((line) => line.trim() !== "")
    .map((line) => JSON.parse(line));
}

/** The ids of the documents a scope holds; `manifest` is corpus.json, `passages` the benchmark lines. */
export function scopeIds(scope, questions, manifest, passages) {
  if (!SCOPES.includes(scope)) throw new Error(`scope must be one of ${SCOPES.join(", ")}`);
  const known = new Set(manifest.documents.map((d) => d.path));
  const ids = new Set();
  if (scope === "full") {
    for (const d of manifest.documents) ids.add(d.path);
  }
  const cited = (list) => {
    for (const q of list) for (const s of q.supporting) if (known.has(s.doc)) ids.add(s.doc);
  };
  if (scope === "tune" || scope === "smoke") {
    const chosen = scope === "smoke" ? new Set(smokeIds(questions)) : null;
    const tune = questions.filter((q) => q.split === "tune" && (chosen === null || chosen.has(q.id)));
    cited(tune);
    for (const q of tune) for (const p of q.pool ?? []) ids.add(prefixed(typeof p === "string" ? p : p.id));
  } else {
    cited(questions);
  }
  if (scope !== "tune" && scope !== "smoke") for (const p of passages) ids.add(PREFIX + p.id);
  return [...ids].sort();
}

const prefixed = (id) => (id.startsWith(PREFIX) ? id : PREFIX + id);

function titleOf(id) {
  return id.startsWith(DOC_ROOT) ? id.slice(DOC_ROOT.length).replace(/\.mdx?$/, "") : id.replace(/\.mdx?$/, "");
}

export function build({ scope, repo, questionsFile, setDir = SET }) {
  const manifest = JSON.parse(fs.readFileSync(path.join(setDir, "corpus.json"), "utf8"));
  const questions = readJsonl(questionsFile ?? path.join(setDir, "questions.jsonl"));
  const passages = readJsonl(path.join(setDir, manifest.benchmark.file));
  const byPassage = new Map(passages.map((p) => [PREFIX + p.id, p]));
  const out = [];
  for (const id of scopeIds(scope, questions, manifest, passages)) {
    if (id.startsWith(PREFIX)) {
      const p = byPassage.get(id);
      if (!p) throw new Error(`the pool names the passage ${id}, which the sample does not hold`);
      out.push({ id, title: p.title, text: p.text, space: "musique", ext: ".txt" });
    } else {
      const text = execFileSync("git", ["-C", repo, "show", `${manifest.revision}:${id}`], {
        maxBuffer: 1 << 28,
      }).toString("utf8");
      out.push({ id, title: titleOf(id), text, space: "docs", ext: path.extname(id) });
    }
  }
  return out;
}

function main(argv) {
  const args = new Map();
  for (let i = 0; i < argv.length; i += 2) args.set(argv[i].replace(/^--/, ""), argv[i + 1]);
  const scope = args.get("scope");
  const outDir = args.get("out");
  if (!scope || !outDir) throw new Error("usage: prepare.mjs --scope tune|core|full --out DIR [--repo DIR] [--questions FILE]");
  const repo = args.get("repo") ?? path.resolve(SET, "..", "..");
  const docs = build({ scope, repo, questionsFile: args.get("questions") });
  fs.mkdirSync(outDir, { recursive: true });
  fs.writeFileSync(path.join(outDir, "docs.jsonl"), docs.map((d) => JSON.stringify(d)).join("\n") + "\n");
  const chars = docs.reduce((sum, d) => sum + d.text.length, 0);
  console.log(`${docs.length} documents (${docs.filter((d) => d.space === "musique").length} passages), ${chars} characters -> ${path.join(outDir, "docs.jsonl")}`);
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) main(process.argv.slice(2));
