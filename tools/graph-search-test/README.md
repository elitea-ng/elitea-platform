# Graph search test: questions and corpus

The question set and corpus for the test of graph search on Qdrant
(ADR-0055 Amendment 2, phase Q0.1, issue 4710). The test asks one thing: on
questions that join facts from several documents, does graph search answer
better than today's hybrid search, and does it stay as good on simple
questions? The runs (Q0.5) read this folder; nothing here changes a service,
the contract or a database.

Why `tools/`: it already holds stand-alone Node tools with their own tests
(`tools/audit-export-verify`). `scripts/` is CI glue and `scripts/eval` is the
agent-loop evaluation of another ADR; a data set with its check belongs next to
the first kind.

## What is in it

| File | Content |
| --- | --- |
| `corpus.json` | The corpus manifest: the repository, one pinned commit, and every document by path and blob id (288 files: the user documentation under `apps/elitea-docs/src/content/docs`, READMEs, `CONTRIBUTING.md`, the notes of `docs/`), plus the benchmark block with its licence. The documents are **not copied**; read one with `git show <revision>:<path>`. |
| `benchmark/musique-sample.jsonl` | The benchmark passages (about 270 KB): the supporting passages of the benchmark questions and distractor passages of the same questions. |
| `questions.jsonl` | The questions, one JSON object per line. |
| `review-sample.md` | 30 questions (20 multi, 10 simple), a seeded random sample for a person to review. |
| `check.mjs`, `check.test.mjs`, `lib.mjs` | The check and its tests (Node standard library only). |
| `build-manifest.mjs`, `build-benchmark.mjs`, `sample.mjs` | How the manifest, the benchmark candidates and the review sample are made. |

Left out of the corpus on purpose: `docs/upgrading` (one file per release),
`docs/plans`, `docs/source-mapping` and fixture or test-data READMEs (working
notes), and any private repository. The corpus is public text only.

## The questions

At the pinned revision: 423 questions.

| Kind | Source | Count |
| --- | --- | --- |
| multi | platform docs | 154 |
| multi | benchmark (MuSiQue) | 53 |
| simple | platform docs | 216 |

A **multi** question needs facts from two or more different documents and
cannot be answered from one of them (2 or 3 supporting documents; for the
benchmark, 2 to 4 passages). A **simple** question is answered by exactly one
document. Forms of multi questions: bridge (a fact in one document leads to a
fact in another), comparison, list (items spread over documents) and condition
(a rule in one document applies given a setting in another). The benchmark
questions are all bridge (MuSiQue composes single-hop questions).

Fields: `id` (stable text: `pd-multi-0001`, `pd-simple-0001`, `bm-multi-0001`),
`kind` (`multi` or `simple`), `split` (`tune` or `final`), `source`
(`platform-docs` or `benchmark`), `form`, `question`, `answer` (the reference
answer), and `supporting`: a list of `{doc, section, quote}`. For platform
documents `doc` is a repository path, `section` is the heading that holds the
quote (or an ancestor heading, or `(intro)`), and `quote` is verbatim text that
proves the fact. For the benchmark `doc` is `musique:<passage id>` and `section`
is the passage title. Optional: `needs` (what each document contributes),
`answer_aliases`, `benchmark_id`, `hops`, `pool` (the passages of that question
in the sample: the supporting ones and the distractors).

### The split

About 15% of the questions are for tuning (the search settings, prompts, hop
cap) and the rest only for the final run. The split is a rule of the id, never
a choice by hand: the first four bytes of the SHA-256 of the id, modulo 100,
below 15 is `tune`. It lives in `splitFor` (`lib.mjs`), the check refuses any
other value, and a question keeps its split for ever. Result: 64 tune and 359
final.

## How it was made

1. **Draft by a model.** Three model runs each read a part of the documents
   (getting started, how-tos and reference; menus and integrations; admin,
   deployment, development and READMEs) and wrote questions from what they read,
   with verbatim quotes, and ran `check.mjs --draft` until every quote was
   found in its document under the named section.
2. **Second pass by a model.** Other model runs got each multi question
   *without* its reference answer, read the listed documents, decided for each
   document alone whether it answers the question, searched the whole corpus for
   a single other document that does, answered the question themselves, and
   only then saw the reference answer and quotes. Result of this pass:
   - platform multi questions: 156 drafted; 28 dropped (one document answered
     it alone, or the answer was unsupported), 4 reworded (kept); 30
     replacements written by a model and checked the same way, 4 of them
     dropped; 154 kept. The reworded ones also went through the second
     check again.
   - benchmark multi questions: 140 candidates; 87 dropped (answer not in the
     given passages, ambiguous or time-dependent answer, one passage enough);
     53 kept.
   - in all, **119 multi questions were dropped or replaced** (and 4 reworded).
   The simple questions have one document by construction and one quote
   checked by `check.mjs`; they had no separate model pass.
3. **Sample for a person.** `review-sample.md` is a seeded random sample of 30
   (20 multi, 10 simple, seed `graph-search-test-review-1`). Reviewed on
   2026-12-26: a model checked the 30 against their whole source documents and
   the project owner agreed with the result. 28 were right and two were
   reworded. The other questions have been checked by models only.
4. **A machine check** (`check.mjs`) runs in the `No Binaries` workflow on
   every pull request.

The benchmark candidates are the first answerable questions of the MuSiQue
dev set in the order of a hash (`build-benchmark.mjs`; 40, 20 and 10 questions
of 2, 3 and 4 hops, taken twice). Only candidates that survived the second pass
are in `questions.jsonl`.

## What the check refuses

`node tools/graph-search-test/check.mjs` (add `--fetch` in a shallow clone):

- a question without a reference answer, or a missing question text;
- a supporting document that is not in the manifest, does not exist at the
  manifest's revision, or whose blob differs from the manifest;
- a quote that is not in its document, is shorter than 12 characters, or is not
  under the named section;
- a multi question with fewer than two different documents; a simple question
  without exactly one;
- a duplicate id or a duplicate question;
- a split that is not the rule's result;
- fewer than 200 multi or fewer than 200 simple questions, or benchmark
  questions that are not the minority of the multi ones;
- a text with a path of a private repository or a local path.

It reads documents with `git` at the pinned revision, never from the working
tree, so a later edit of a document cannot break or change a question. Whether
a multi question is *really* not answerable from one document is a judgement
the check cannot make; that is the second pass and the review sample.

Tests: `node --test tools/graph-search-test/check.test.mjs`.

## Licence notes

- The questions, reference answers and tooling in this folder are part of this
  repository (Apache-2.0). The quotes are short excerpts of this repository's
  own documents.
- The benchmark is **MuSiQue** (answerable questions, dev set, v1.0), Trivedi,
  Balasubramanian, Khot, Sabharwal, "MuSiQue: Multihop Questions via Single-hop
  Question Composition", TACL 2022 (<https://arxiv.org/abs/2108.00573>). It is
  distributed under **CC BY 4.0** (<https://creativecommons.org/licenses/by/4.0/>),
  stated in the dataset's repository,
  <https://github.com/StonyBrookNLP/musique>. `benchmark/musique-sample.jsonl`
  and the `source: benchmark` questions are a small selection of it, with
  attribution here and in `corpus.json`; they were not otherwise altered
  (quotes are sentences cut from the passages). The passages come from English
  Wikipedia, which is under CC BY-SA (3.0 and 4.0); keep that in mind before
  reusing the passages outside this test. MuSiQue's authors ask users of its
  seed single-hop datasets to avoid the single-hop questions listed in their
  `dev_test_singlehop_questions` file; this test trains nothing.
- The benchmark file was downloaded as data from a Hugging Face mirror of the
  dev file and was only read, never run.

## Weak spots

- **Model-made.** Both the questions and the second pass are model work. The
  second pass was uneven: some runs read documents in full, some read the
  relevant sections and grepped the rest. Some multi questions are two loosely
  connected lookups that do need both documents (a stricter reading would drop
  them). Treat a "wrong" result on a single question with care and read the
  review sample.
- **Single-document duplicates.** The docs repeat facts in several places and
  contradict each other in a few (for instance two settings pages disagree about
  one section's visibility); such questions were avoided, not recorded.
- **Benchmark.** MuSiQue is Wikipedia trivia, noisy (about 60% of the
  candidates were rejected), has only bridge questions and only 2 to 4
  hops; the quote of a hop is the sentence that holds the hop's answer, chosen
  by a rule, not always a full proof.
- **Platform docs.** All multi questions are 2 or 3 documents; none needs 4 or
  more, so questions of three or more hops are covered only by the benchmark. Most questions come from small, ordinary pages;
  the very large admin and runbook pages are under-represented.
- **Reference answers** are short and checkable by a person; automatic grading
  needs a model judge, which is a decision of Q0.5.

## Adding a question

1. Read the documents. Add one line to `questions.jsonl` with the next free id
   (`pd-multi-NNNN`, `pd-simple-NNNN`), `kind`, `source` `platform-docs`,
   `form`, `question`, `answer` and `supporting` (verbatim quotes, the heading
   that holds each). Leave `split` out or write anything.
2. Run `node tools/graph-search-test/check.mjs --write-splits` once: it writes
   the split of every line by the rule.
3. Run `node tools/graph-search-test/check.mjs`. A document that is not in the
   manifest means the manifest has to be rebuilt: `node
   tools/graph-search-test/build-manifest.mjs <full commit id>` pins a newer
   commit; then every quote is checked against the new revision.
4. For a multi question, test it the hard way: read each of its documents alone
   and make sure none answers it, then search the documentation for a single
   other page that does.

To check a file of drafts before they have ids: `node
tools/graph-search-test/check.mjs --draft <file>`.
