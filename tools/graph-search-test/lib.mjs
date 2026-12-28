// Shared code of the graph search test's question set (ADR-0055 Amendment 2,
// phase Q0.1): the split rule, the reader of documents at a git revision, and
// the rules a question and the corpus manifest must meet.
//
// Standard library only: the CI job that runs the check installs nothing.

import { createHash } from "node:crypto";
import { execFileSync } from "node:child_process";
import fs from "node:fs";

export const MIN_PER_KIND = 200;
export const TUNE_PERCENT = 15;
export const KINDS = ["multi", "simple"];
export const SOURCES = ["platform-docs", "benchmark"];
export const FORMS = {
  multi: ["bridge", "comparison", "list", "condition"],
  simple: ["lookup", "definition", "list", "condition"],
};
export const BENCHMARK_DOC_PREFIX = "musique:";

/** Text that must never appear in the set (a path of a private repository, a local path). */
export const FORBIDDEN = [/docs\/internal\//, /\/Users\//, /\.\.\/elitea-docs/];

/**
 * The split is a rule of the id and nothing else: the first four bytes of the
 * SHA-256 of the id, modulo 100, below TUNE_PERCENT is "tune". A question
 * keeps its split for ever, whatever is added around it.
 */
export function splitFor(id) {
  const digest = createHash("sha256").update(id, "utf8").digest();
  return digest.readUInt32BE(0) % 100 < TUNE_PERCENT ? "tune" : "final";
}

/** Whitespace runs become one space, so a quote may span the lines of wrapped text. */
export function normalise(text) {
  return String(text).normalize("NFC").replace(/\s+/g, " ").trim();
}

/** The sections of a markdown document: heading text, level and body (up to the next heading of the same or a higher level). */
export function sectionsOf(markdown) {
  const lines = markdown.split(/\r?\n/);
  const headings = [];
  let fence = null;
  lines.forEach((line, index) => {
    const f = /^\s*(```+|~~~+)/.exec(line);
    if (f) {
      if (fence === null) fence = f[1][0];
      else if (f[1][0] === fence) fence = null;
      return;
    }
    if (fence !== null) return;
    const h = /^(#{1,6})\s+(.*?)\s*#*\s*$/.exec(line);
    if (h) headings.push({ index, level: h[1].length, title: h[2] });
  });
  const sections = [{ title: "(intro)", level: 0, body: lines.slice(0, headings[0]?.index ?? lines.length).join("\n") }];
  headings.forEach((heading, i) => {
    let end = lines.length;
    for (let j = i + 1; j < headings.length; j += 1) {
      if (headings[j].level <= heading.level) {
        end = headings[j].index;
        break;
      }
    }
    sections.push({ title: heading.title, level: heading.level, body: lines.slice(heading.index, end).join("\n") });
  });
  return sections;
}

/** The last part of "A > B > C", the heading that holds the quote. */
export function sectionName(section) {
  return normalise(String(section).split(">").pop() ?? "");
}

function stripInline(title) {
  return normalise(title.replace(/[`*_]/g, "").replace(/\[([^\]]*)\]\([^)]*\)/g, "$1"));
}

/**
 * Does `quote` lie in the section named `section` of `markdown`? Returns an
 * error text, or null when it does.
 */
export function quoteProblem(markdown, section, quote) {
  const q = normalise(quote);
  if (q.length < 12) return "the quote is shorter than 12 characters";
  const wanted = stripInline(sectionName(section)).toLowerCase();
  if (wanted === "") return "the section is empty";
  const matching = sectionsOf(markdown).filter((s) => stripInline(s.title).toLowerCase() === wanted);
  if (matching.length === 0) return `no heading named "${sectionName(section)}"`;
  if (!matching.some((s) => normalise(s.body).includes(q))) {
    return normalise(markdown).includes(q) ? `the quote is not under the heading "${sectionName(section)}"` : "the quote is not in the document";
  }
  return null;
}

/** Documents of the repository at one revision, read with git. */
export function gitReader(revision, cwd = process.cwd()) {
  const git = (args, options = {}) => execFileSync("git", args, { cwd, maxBuffer: 256 * 1024 * 1024, ...options });
  let tree = null;
  const cache = new Map();
  return {
    revision,
    has() {
      try {
        git(["cat-file", "-e", `${revision}^{commit}`], { stdio: "ignore" });
        return true;
      } catch {
        return false;
      }
    },
    /** Make the revision present: a commit with its trees, blobs on demand. */
    fetch() {
      git(["fetch", "--no-tags", "--depth=1", "--filter=blob:none", "origin", revision], { stdio: "inherit" });
    },
    /** Map of path to blob id. */
    tree() {
      if (tree === null) {
        tree = new Map();
        const out = git(["ls-tree", "-r", "-z", revision]).toString("utf8");
        for (const entry of out.split("\0")) {
          const m = /^\d+ blob ([0-9a-f]{40})\t(.*)$/s.exec(entry);
          if (m) tree.set(m[2], m[1]);
        }
      }
      return tree;
    },
    read(path) {
      const blob = this.tree().get(path);
      if (blob === undefined) return null;
      if (!cache.has(blob)) cache.set(blob, git(["cat-file", "blob", blob]).toString("utf8"));
      return cache.get(blob);
    },
  };
}

export function readJsonl(file) {
  const rows = [];
  fs.readFileSync(file, "utf8")
    .split("\n")
    .forEach((line, index) => {
      if (line.trim() === "") return;
      try {
        rows.push({ line: index + 1, value: JSON.parse(line) });
      } catch (error) {
        rows.push({ line: index + 1, value: null, error: String(error.message) });
      }
    });
  return rows;
}

const isText = (v) => typeof v === "string" && v.trim() !== "";

/**
 * Check the questions against the manifest and the documents.
 *
 * `reader` has tree() and read(path); `passages` is a Map of passage id to
 * { title, text }. `options.draft` skips the rules of a finished set (ids,
 * splits and counts) so an author can check a file in progress.
 */
export function validate({ rows, manifest, reader, passages, options = {} }) {
  const errors = [];
  const fail = (where, message) => errors.push(`${where}: ${message}`);
  const stats = { total: 0, byKind: { multi: 0, simple: 0 }, bySplit: { tune: 0, final: 0 }, bySource: { "platform-docs": 0, benchmark: 0 }, multiBySource: { "platform-docs": 0, benchmark: 0 } };
  const min = options.min ?? MIN_PER_KIND;
  const documents = new Set((manifest?.documents ?? []).map((d) => d.path));
  const ids = new Set();
  const texts = new Map();

  for (const { line, value: q, error } of rows) {
    const where = q && isText(q.id) ? `${q.id} (line ${line})` : `line ${line}`;
    if (error) {
      fail(where, `not JSON: ${error}`);
      continue;
    }
    if (q === null || typeof q !== "object" || Array.isArray(q)) {
      fail(where, "not an object");
      continue;
    }
    stats.total += 1;
    for (const re of FORBIDDEN) if (re.test(JSON.stringify(q))) fail(where, `text matches ${re}`);
    if (!options.draft) {
      if (!isText(q.id)) fail(where, "no id");
      else if (!/^[a-z0-9][a-z0-9-]*$/.test(q.id)) fail(where, "the id may hold only a-z, 0-9 and -");
      else if (ids.has(q.id)) fail(where, "duplicate id");
      else ids.add(q.id);
      if (!["tune", "final"].includes(q.split)) fail(where, `split "${q.split}" is neither tune nor final`);
      else if (isText(q.id) && q.split !== splitFor(q.id)) fail(where, `split is "${q.split}" but the rule gives "${splitFor(q.id)}"`);
    }
    if (!KINDS.includes(q.kind)) {
      fail(where, `kind "${q.kind}" is neither multi nor simple`);
      continue;
    }
    if (!SOURCES.includes(q.source)) fail(where, `source "${q.source}" is neither platform-docs nor benchmark`);
    if (!FORMS[q.kind].includes(q.form)) fail(where, `form "${q.form}" is not one of ${FORMS[q.kind].join(", ")}`);
    if (!isText(q.question)) fail(where, "no question");
    else {
      const key = normalise(q.question).toLowerCase();
      if (texts.has(key)) fail(where, `same question as ${texts.get(key)}`);
      else texts.set(key, where);
    }
    if (!isText(q.answer)) fail(where, "no reference answer");
    stats.byKind[q.kind] += 1;
    if (q.split in stats.bySplit) stats.bySplit[q.split] += 1;
    if (q.source in stats.bySource) {
      stats.bySource[q.source] += 1;
      if (q.kind === "multi") stats.multiBySource[q.source] += 1;
    }

    const supporting = Array.isArray(q.supporting) ? q.supporting : [];
    if (supporting.length === 0) fail(where, "no supporting documents");
    const distinct = new Set();
    for (const [i, s] of supporting.entries()) {
      const at = `${where} supporting[${i}]`;
      if (!s || !isText(s.doc)) {
        fail(at, "no doc");
        continue;
      }
      distinct.add(s.doc);
      if (!isText(s.section)) fail(at, "no section");
      if (!isText(s.quote)) {
        fail(at, "no quote");
        continue;
      }
      if (q.source === "benchmark") {
        if (!s.doc.startsWith(BENCHMARK_DOC_PREFIX)) {
          fail(at, `a benchmark document is named ${BENCHMARK_DOC_PREFIX}<id>`);
          continue;
        }
        const passage = passages.get(s.doc.slice(BENCHMARK_DOC_PREFIX.length));
        if (!passage) {
          fail(at, `passage ${s.doc} is not in the benchmark sample`);
          continue;
        }
        if (isText(s.section) && normalise(s.section) !== normalise(passage.title)) fail(at, `the section must be the passage title "${passage.title}"`);
        if (!normalise(passage.text).includes(normalise(s.quote))) fail(at, "the quote is not in the passage");
      } else {
        if (s.doc.startsWith(BENCHMARK_DOC_PREFIX)) {
          fail(at, "a platform-docs question names a benchmark passage");
          continue;
        }
        if (!documents.has(s.doc)) fail(at, `${s.doc} is not in the corpus manifest`);
        const text = reader.read(s.doc);
        if (text === null) {
          fail(at, `${s.doc} does not exist at revision ${manifest?.revision}`);
          continue;
        }
        const problem = isText(s.section) ? quoteProblem(text, s.section, s.quote) : null;
        if (problem) fail(at, `${s.doc}: ${problem}`);
      }
    }
    if (q.pool !== undefined) {
      if (!Array.isArray(q.pool)) fail(where, "pool must be a list of passage documents");
      else {
        for (const doc of q.pool) if (!passages.has(String(doc).slice(BENCHMARK_DOC_PREFIX.length))) fail(where, `pool passage ${doc} is not in the benchmark sample`);
        for (const doc of distinct) if (!q.pool.includes(doc)) fail(where, `supporting passage ${doc} is not in the pool`);
      }
    }
    if (q.kind === "multi" && distinct.size < 2) fail(where, "a multi question needs at least two different documents");
    if (q.kind === "simple" && distinct.size !== 1) fail(where, "a simple question has exactly one document");
  }

  if (!options.draft) {
    for (const kind of KINDS) {
      if (stats.byKind[kind] < min) fail("set", `${stats.byKind[kind]} ${kind} questions; at least ${min} are needed`);
    }
    if (stats.multiBySource["platform-docs"] <= stats.multiBySource.benchmark) fail("set", "most multi questions must be about the platform documents");
  }
  return { errors, stats };
}

/** Check the corpus manifest against the tree of its revision and the benchmark sample file. */
export function validateManifest({ manifest, reader, passageRows }) {
  const errors = [];
  if (!manifest || typeof manifest !== "object") return ["manifest is not an object"];
  if (!/^[0-9a-f]{40}$/.test(manifest.revision ?? "")) errors.push("manifest: revision must be a full 40-character commit id");
  if (!Array.isArray(manifest.documents) || manifest.documents.length === 0) errors.push("manifest: no documents");
  const seen = new Set();
  for (const d of manifest.documents ?? []) {
    if (seen.has(d.path)) errors.push(`manifest: duplicate path ${d.path}`);
    seen.add(d.path);
    const blob = reader.tree().get(d.path);
    if (blob === undefined) errors.push(`manifest: ${d.path} does not exist at revision ${manifest.revision}`);
    else if (blob !== d.blob) errors.push(`manifest: ${d.path} has blob ${blob} at the revision, the manifest says ${d.blob}`);
  }
  const b = manifest.benchmark;
  if (!b || !isText(b.name) || !isText(b.licence) || !isText(b.licence_url) || !isText(b.source_url) || !isText(b.file)) {
    errors.push("manifest: benchmark needs name, licence, licence_url, source_url and file");
  }
  const ids = new Set();
  for (const { line, value: p, error } of passageRows ?? []) {
    if (error || !p || !isText(p.id) || !isText(p.title) || !isText(p.text)) errors.push(`benchmark sample line ${line}: needs id, title and text`);
    else if (ids.has(p.id)) errors.push(`benchmark sample line ${line}: duplicate passage ${p.id}`);
    else ids.add(p.id);
  }
  return errors;
}
