#!/usr/bin/env node
// The copy of a Helm chart that is published: the same chart, without the Go
// template comments of its templates/ folder.
//
//   node scripts/ci/pack-chart.mjs deploy/helm/elitea /tmp/packed
//
// writes /tmp/packed/elitea (the folder keeps its name). Helm stores every
// template of a chart in the Secret of each release, and a Secret holds 1 MiB
// at most; the comments of the elitea chart are about a sixth of what is
// stored (#4995). The source keeps them: they are the documentation of the
// chart, and Argo CD and a clone install from the source.
//
// WHAT IS REMOVED. Only whole Go template comment actions,
//
//     {{/* ... */}}   {{- /* ... */}}   {{/* ... */ -}}   {{- /* ... */ -}}
//
// in every file of templates/ (.yaml, .tpl, NOTES.txt), `define` blocks
// included. Nothing else: not YAML `#` comments (they are text and render into
// the manifests), not a file outside templates/, not a comment-like text
// inside a string of another action.
//
// WHY IT IS SAFE. Go's template lexer reads a template as text and actions. A
// comment renders nothing, but its trim markers (`{{-` and `-}}`) cut the
// white space of the text before and after it. The packer reads the file the
// way the lexer does (strings, raw strings and character constants inside an
// action are skipped, so a `{{/*` inside a string is no comment), and for
// every stretch of text between two real actions it computes what the text
// renders as, with the comments and without them. Where the two differ (a
// comment without trim markers between text and an action that trims) the
// comments of that stretch are emptied and counted: they cannot be removed
// without changing a byte of the manifests. A file that the packer cannot read
// as a template (an unterminated action or comment) is an error, not a guess.
//
// check-packed-chart.mjs renders both copies for every values file that
// helm-lint.yml renders and compares the bytes.

import { cpSync, existsSync, mkdirSync, readFileSync, readdirSync, rmSync, statSync, writeFileSync } from "node:fs";
import { basename, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const SPACE = /[ \t\r\n]/;

const trimStart = (s) => s.replace(/^[ \t\r\n]+/, "");
const trimEnd = (s) => s.replace(/[ \t\r\n]+$/, "");

/**
 * Splits a template into text and action nodes, as Go's lexer does.
 * Node: {text} or {action: raw source, comment, ltrim, rtrim}.
 */
export function parseTemplate(src, name = "template") {
  const nodes = [];
  let i = 0;
  const fail = (at, what) => {
    const line = src.slice(0, at).split("\n").length;
    throw new Error(`${name}:${line}: ${what}`);
  };
  while (i < src.length) {
    const open = src.indexOf("{{", i);
    if (open < 0) {
      nodes.push({ text: src.slice(i) });
      break;
    }
    if (open > i) nodes.push({ text: src.slice(i, open) });
    let p = open + 2;
    const ltrim = src[p] === "-" && p + 1 < src.length && SPACE.test(src[p + 1]);
    if (ltrim) p += 2;
    if (src.startsWith("/*", p)) {
      const close = src.indexOf("*/", p + 2);
      if (close < 0) fail(open, "a comment is never closed");
      const q = close + 2;
      let rtrim = false;
      let end;
      if (src.startsWith(" -}}", q)) {
        rtrim = true;
        end = q + 4;
      } else if (src.startsWith("}}", q)) {
        end = q + 2;
      } else {
        fail(open, "a comment is not closed by `*/}}` or `*/ -}}`");
      }
      nodes.push({ action: src.slice(open, end), comment: true, ltrim, rtrim });
      i = end;
      continue;
    }
    // An ordinary action: it ends at the first `}}` outside a string.
    let j = p;
    for (;;) {
      if (j >= src.length) fail(open, "an action is never closed");
      const c = src[j];
      if (c === '"' || c === "'") {
        j++;
        while (j < src.length && src[j] !== c) j += src[j] === "\\" ? 2 : 1;
        if (j >= src.length) fail(open, "a string in an action is never closed");
        j++;
      } else if (c === "`") {
        const close = src.indexOf("`", j + 1);
        if (close < 0) fail(open, "a raw string in an action is never closed");
        j = close + 1;
      } else if (src.startsWith("}}", j)) {
        break;
      } else {
        j++;
      }
    }
    const rtrim = j - 2 >= p && src.startsWith(" -", j - 2);
    nodes.push({ action: src.slice(open, j + 2), comment: false, ltrim, rtrim });
    i = j + 2;
  }
  return nodes;
}

/** A comment with no words and the same trim markers. */
const emptyComment = (c) => `{{${c.ltrim ? "- " : ""}/**/${c.rtrim ? " -" : ""}}}`;

/** What a text renders as between two actions, given their trim markers. */
function rendered(text, prev, next) {
  let t = text;
  if (prev?.rtrim) t = trimStart(t);
  if (next?.ltrim) t = trimEnd(t);
  return t;
}

/** The first word of an ordinary action: `if`, `range`, `with`, `define`, `block`, `end`, ... */
function keyword(action) {
  const m = /^\{\{-?[ \t\r\n]*([a-z]+)/.exec(action);
  return m ? m[1] : "";
}

/**
 * Removes the comments that can go. Returns {text, removed, emptied, bytes}:
 * the packed template, how many comments were removed, how many were emptied
 * (left as an empty comment with their trim markers), and the bytes saved.
 *
 * `partial`: the file's name starts with `_`. Helm never renders such a file
 * as a manifest, only its `define` blocks, so the text outside every block
 * (the blank lines between two defines) renders nowhere and its white space
 * does not have to be kept byte for byte.
 */
export function packTemplate(src, name = "template", { partial = false } = {}) {
  const nodes = parseTemplate(src, name);
  // Slots: the stretches between two real (non-comment) actions hold text and
  // comments only. A slot is replaced by one text node, or left as it is.
  const out = [];
  let removed = 0;
  let emptied = 0;
  let bytes = 0;
  let before = null; // the real action that opens the slot
  let depth = 0; // blocks open at the start of the slot
  let slot = [];
  const closeSlot = (after) => {
    const comments = slot.filter((n) => n.comment);
    if (!comments.length) {
      out.push(...slot.map((n) => n.text ?? n.action));
      return;
    }
    let original = "";
    let merged = "";
    slot.forEach((n, k) => {
      if (n.text === undefined) return;
      const prev = k === 0 ? before : slot[k - 1];
      const next = k === slot.length - 1 ? after : slot[k + 1];
      original += rendered(n.text, prev, next);
      // The trims of the comments are applied here; those of the real actions
      // at the ends of the slot are applied by Helm to the merged text.
      let t = n.text;
      if (k > 0 && slot[k - 1].rtrim) t = trimStart(t);
      if (k < slot.length - 1 && slot[k + 1].ltrim) t = trimEnd(t);
      merged += t;
    });
    if (partial && depth === 0 ? true : rendered(merged, before, after) === original) {
      out.push(merged);
      removed += comments.length;
      bytes += comments.reduce((n, c) => n + c.action.length, 0);
    } else {
      // Not equal: the comment cuts white space that its neighbours would
      // not cut once it is gone. It stays as an EMPTY comment with the same
      // trim markers, which cuts the same and renders nothing.
      out.push(...slot.map((n) => n.text ?? emptyComment(n)));
      emptied += comments.length;
      bytes += comments.reduce((n, c) => n + c.action.length - emptyComment(c).length, 0);
    }
  };
  for (const n of nodes) {
    if (n.action !== undefined && !n.comment) {
      closeSlot(n);
      out.push(n.action);
      slot = [];
      before = n;
      const word = keyword(n.action);
      if (["if", "range", "with", "define", "block"].includes(word)) depth++;
      else if (word === "end") depth = Math.max(0, depth - 1);
    } else {
      slot.push(n);
    }
  }
  closeSlot(null);
  return { text: out.join(""), removed, emptied, bytes };
}

function* walk(dir) {
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) yield* walk(path);
    else if (entry.isFile()) yield path;
  }
}

/**
 * Copies the chart at `source` to `<out>/<its name>` and packs its templates.
 * The source is only read. Returns the folder of the copy and the counts.
 */
export function packChart(source, out) {
  const src = resolve(source);
  if (!existsSync(join(src, "Chart.yaml"))) throw new Error(`${src} has no Chart.yaml: not a chart`);
  const templates = join(src, "templates");
  if (!existsSync(templates)) throw new Error(`${src} has no templates/ folder`);
  const dest = join(resolve(out), basename(src));
  if (dest === src || dest.startsWith(src + "/")) throw new Error(`the output ${dest} is inside the chart`);
  rmSync(dest, { recursive: true, force: true });
  mkdirSync(resolve(out), { recursive: true });
  cpSync(src, dest, { recursive: true });
  // A partial that another template names (an `include` by file name) is
  // rendered whole, and so is packed like a manifest.
  const files = [...walk(join(dest, "templates"))];
  // Only the text of real actions counts: a comment that says "see _x.tpl" names nothing.
  const actions = files
    .flatMap((f) => parseTemplate(readFileSync(f, "utf8"), f.slice(dest.length + 1)))
    .filter((n) => n.action !== undefined && !n.comment)
    .map((n) => n.action)
    .join("\n");
  const named = new Set(files.map((f) => basename(f)).filter((n) => n.startsWith("_") && actions.includes(n)));
  const stats = { dest, files: 0, changed: 0, removed: 0, emptied: 0, bytesBefore: 0, bytesAfter: 0, emptiedIn: [] };
  for (const file of files) {
    const buf = readFileSync(file);
    stats.files++;
    stats.bytesBefore += buf.length;
    const rel = file.slice(dest.length + 1);
    let result;
    try {
      result = packTemplate(buf.toString("utf8"), rel, { partial: basename(file).startsWith("_") && !named.has(basename(file)) });
    } catch (e) {
      throw new Error(`cannot pack ${rel}: ${e.message}`);
    }
    // A file that is not valid UTF-8 would not survive the round trip.
    if (Buffer.from(buf.toString("utf8"), "utf8").compare(buf) !== 0) throw new Error(`cannot pack ${rel}: it is not UTF-8`);
    if (result.removed || result.emptied) {
      writeFileSync(file, result.text);
      stats.changed++;
    }
    stats.removed += result.removed;
    stats.emptied += result.emptied;
    stats.bytesAfter += Buffer.byteLength(result.text);
    if (result.emptied) stats.emptiedIn.push(`${rel} (${result.emptied})`);
  }
  if (!stats.files) throw new Error(`${templates} holds no file: nothing to pack`);
  return stats;
}

function main() {
  const [source, out] = process.argv.slice(2);
  if (!source || !out || process.argv.length > 4) {
    process.stderr.write("usage: pack-chart.mjs <chart dir> <output dir>\n");
    process.exit(2);
  }
  if (!statSync(source, { throwIfNoEntry: false })?.isDirectory()) {
    process.stderr.write(`${source} is not a directory\n`);
    process.exit(2);
  }
  const s = packChart(source, out);
  console.log(`packed ${s.dest}`);
  console.log(`  templates: ${s.files} files, ${s.changed} changed`);
  console.log(`  comments:  ${s.removed} removed, ${s.emptied} emptied (a comment whose trim markers the manifests depend on stays as an empty comment)`);
  console.log(`  bytes:     ${s.bytesBefore} -> ${s.bytesAfter}`);
  if (s.emptiedIn.length) console.log(`  emptied in: ${s.emptiedIn.join(", ")}`);
}

if (process.argv[1] === fileURLToPath(import.meta.url)) main();
