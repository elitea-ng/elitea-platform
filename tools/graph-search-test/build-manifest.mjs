#!/usr/bin/env node
// Writes corpus.json: the public documents of this repository at one revision.
//
//   node tools/graph-search-test/build-manifest.mjs <commit>
//
// The documents are not copied; the manifest names each by path and blob id.
// Included: the user documentation (apps/elitea-docs/src/content/docs), every
// README.md outside fixtures and test data, CONTRIBUTING.md, and the notes of
// docs/ outside docs/upgrading, docs/plans, docs/source-mapping,
// docs/upstream-patches and docs/brand-template (working notes and one file per
// release). The benchmark block is kept from the existing manifest.

import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { gitReader } from "./lib.mjs";

const HERE = path.dirname(fileURLToPath(import.meta.url));
const NOT_CORPUS = /(^|\/)(node_modules|vendor|fixtures|__fixtures__|testdata|tests|template|templates|fuzz)\//;
const DOCS_NOTES = /^docs\/(upgrading|plans|source-mapping|upstream-patches|brand-template)\//;

/** Is this tracked path part of the corpus? */
export function inCorpus(p) {
  if (NOT_CORPUS.test(p) || DOCS_NOTES.test(p)) return false;
  if (p.startsWith("apps/elitea-docs/src/content/docs/")) return /\.mdx?$/.test(p);
  if (p === "CONTRIBUTING.md" || /(^|\/)README\.md$/.test(p)) return true;
  return p.startsWith("docs/") && /\.md$/.test(p);
}

export function buildDocuments(tree) {
  return [...tree.entries()]
    .filter(([p]) => inCorpus(p))
    .map(([p, blob]) => ({ path: p, blob }))
    .sort((a, b) => (a.path < b.path ? -1 : 1));
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  const [revision] = process.argv.slice(2);
  if (!/^[0-9a-f]{40}$/.test(revision ?? "")) {
    console.error("usage: build-manifest.mjs <full commit id>");
    process.exit(2);
  }
  const file = path.join(HERE, "corpus.json");
  const old = fs.existsSync(file) ? JSON.parse(fs.readFileSync(file, "utf8")) : {};
  const reader = gitReader(revision, path.resolve(HERE, "..", ".."));
  const manifest = {
    repository: "elitea-ng/elitea-platform",
    revision,
    note: "Documents are named, not copied. Read one with: git show <revision>:<path>",
    documents: buildDocuments(reader.tree()),
    benchmark: old.benchmark,
  };
  fs.writeFileSync(file, `${JSON.stringify(manifest, null, 1)}\n`);
  console.log(`${manifest.documents.length} documents at ${revision}`);
}
