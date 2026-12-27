#!/usr/bin/env node
// Builds the benchmark sample from the MuSiQue dev set (answerable questions).
//
//   node tools/graph-search-test/build-benchmark.mjs <musique_ans_v1.0_dev.jsonl> <passages-out> <questions-out>
//
// MuSiQue (Trivedi et al., TACL 2022, https://github.com/StonyBrookNLP/musique)
// is distributed under CC BY 4.0. The selection is a rule, not a choice by
// hand: answerable questions are ordered by SHA-256 of "<seed>:<id>"; the
// first ones (SCALE times QUOTA) that pass the rules below are taken per hop count. A question
// passes when every hop has its own passage and the hop's answer is written in
// that passage (the sentence that holds it becomes the quote). For each
// question the sample keeps the supporting passages and DISTRACTORS other
// passages of the same question (chosen by the same hash order), so retrieval
// has to tell them apart. The downloaded file is read as data only.

import { createHash } from "node:crypto";
import fs from "node:fs";

import { normalise } from "./lib.mjs";

export const SEED = "graph-search-test-q01";
export const QUOTA = { 2: 40, 3: 20, 4: 10 };
/** How many times the quota is taken: the candidates are checked in a second pass and only the sound ones are kept. */
export const SCALE = 2;
export const DISTRACTORS = 7;

const rank = (text) => createHash("sha256").update(`${SEED}:${text}`).digest("hex");
const passageId = (title, text) => `mq-${createHash("sha256").update(`${title}\n${text}`).digest("hex").slice(0, 12)}`;

/** The sentence of `text` that holds `needle`, cut to at most 300 characters; null if none. */
export function sentenceWith(text, needle) {
  const flat = normalise(text);
  const at = flat.toLowerCase().indexOf(normalise(needle).toLowerCase());
  if (at < 0) return null;
  const sentences = flat.split(/(?<=[.!?])\s+(?=[A-Z"'(\[])/);
  let offset = 0;
  for (const s of sentences) {
    const start = flat.indexOf(s, offset);
    offset = start + s.length;
    if (at >= start && at < start + s.length) {
      if (s.length <= 300) return s;
      const from = Math.max(start, at - 120);
      return flat.slice(from, Math.min(flat.length, at + needle.length + 120));
    }
  }
  return null;
}

export function select(rows) {
  const taken = { 2: 0, 3: 0, 4: 0 };
  const questions = [];
  const passages = new Map();
  const ordered = rows.filter((r) => r.answerable).sort((a, b) => (rank(a.id) < rank(b.id) ? -1 : 1));
  for (const r of ordered) {
    const hops = r.question_decomposition.length;
    if (!(hops in QUOTA) || taken[hops] >= QUOTA[hops] * SCALE) continue;
    const used = new Set();
    const supporting = [];
    let ok = true;
    for (const step of r.question_decomposition) {
      const p = r.paragraphs[step.paragraph_support_idx];
      const quote = p ? sentenceWith(p.paragraph_text, step.answer) : null;
      if (!p || !quote || quote.length < 12 || used.has(step.paragraph_support_idx)) {
        ok = false;
        break;
      }
      used.add(step.paragraph_support_idx);
      supporting.push({ p, quote });
    }
    if (!ok) continue;
    taken[hops] += 1;
    const keep = [...supporting.map((s) => s.p)];
    const others = r.paragraphs.filter((p) => !p.is_supporting && !used.has(p.idx)).sort((a, b) => (rank(`${r.id}:${a.idx}`) < rank(`${r.id}:${b.idx}`) ? -1 : 1));
    keep.push(...others.slice(0, DISTRACTORS));
    for (const p of keep) {
      const id = passageId(p.title, p.paragraph_text);
      if (!passages.has(id)) passages.set(id, { id, title: p.title, text: p.paragraph_text, benchmark: "musique" });
    }
    questions.push({
      source_id: r.id,
      hops,
      question: r.question,
      answer: r.answer,
      aliases: r.answer_aliases ?? [],
      pool: keep.map((p) => `musique:${passageId(p.title, p.paragraph_text)}`),
      supporting: supporting.map((s) => ({ doc: `musique:${passageId(s.p.title, s.p.paragraph_text)}`, section: s.p.title, quote: s.quote })),
    });
  }
  return { questions, passages: [...passages.values()].sort((a, b) => (a.id < b.id ? -1 : 1)) };
}

if (process.argv[1] && import.meta.url.endsWith(process.argv[1].split("/").pop())) {
  const [input, passagesOut, questionsOut] = process.argv.slice(2);
  const rows = fs.readFileSync(input, "utf8").split("\n").filter(Boolean).map((l) => JSON.parse(l));
  const { questions, passages } = select(rows);
  fs.writeFileSync(passagesOut, passages.map((p) => JSON.stringify(p)).join("\n") + "\n");
  let n = 0;
  const out = questions.map((q) =>
    JSON.stringify({
      id: `bm-multi-${String((n += 1)).padStart(4, "0")}`,
      kind: "multi",
      source: "benchmark",
      form: "bridge",
      question: q.question,
      answer: q.answer,
      answer_aliases: q.aliases,
      benchmark_id: `musique/${q.source_id}`,
      hops: q.hops,
      pool: q.pool,
      supporting: q.supporting,
    }),
  );
  fs.writeFileSync(questionsOut, out.join("\n") + "\n");
  console.log(`${questions.length} questions, ${passages.length} passages`);
}
