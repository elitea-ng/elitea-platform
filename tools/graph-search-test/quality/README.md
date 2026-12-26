# Graph search test: the quality run

The runs of ADR-0055 Amendment 2 (phase Q0.5, issue 4713). The question: on
questions that need several documents, does graph search answer better than
today's hybrid search, and is it as good on simple questions? Four variants, one
model, one set of chunks, one answer length:

* A: hybrid search over chunks (today);
* B: the question split into parts by the model, hybrid search per part, fused;
* C: graph search, one hop;
* D: graph search, two hops.

The runner is `graph-quality` in `libs/rust/graph-search-test`. It uses the
code of the crates for everything that matters (the chunks of `elitea-doc-chunk`
with the product's default settings, the extraction and entity resolution of
`elitea-graph-extract`, the layout and the four searches of this test tool) and
adds only plumbing: HTTP to the two models, a cache of every model answer, the
prompts of the answer and of the judge, and the rows. Statistics and the report
are Node (`stats.mjs`, `report.mjs`) with tests.

## Where it runs

The models are on a private network that CI cannot reach, so the runner is built
by CI and run on a Mac in a Linux container:

1. `trial-build.sh` pushes the branch `trial/graph-quality` (HEAD plus the
   workflow `graph-quality-build.yml`; nothing else changes) and downloads the
   linux arm64 binary the workflow builds. The workflow also runs the unit tests
   and clippy of the crate.
2. `run.sh` runs the binary in a container beside a Qdrant container of the
   version CI uses. Both are named `graphtest-*`; Qdrant keeps its data in the
   volume `graphtest-qdrant`.

State (the cache of model answers, the documents, every run) is outside the
repository, in `GQ_DATA` (default `~/graphtest-data`).

## Commands

```bash
GQ_DATA=~/graphtest-data
tools/graph-search-test/quality/run.sh prepare tune        # documents of a scope: smoke | tune | core | full
tools/graph-search-test/quality/run.sh corpus tune         # chunks and tokens (no model)
tools/graph-search-test/quality/run.sh extract tune tune-1 # read every chunk, detached; resumes where it stopped
tools/graph-search-test/quality/run.sh run tune tune-1 tune my-run   # the questions; detached
tools/graph-search-test/quality/run.sh report my-run       # report.md, analysis.json, verdict-sample.md
tools/graph-search-test/quality/run.sh status              # progress of what is running
tools/graph-search-test/quality/run.sh down                # remove the containers (volume and cache stay)
```

`run.sh all SCOPE SETTINGS SPLIT [NAME]` does prepare, extract, run and report in
one go. Everything is cached by a hash of (step, model, settings of the call,
prompt), so a stopped run starts again where it stopped and never pays twice. A
question that was corrected is asked again by itself (its text is in the
prompt), and `--ids pd-multi-0001,pd-simple-0007` redoes only those questions.

A run folder (`$GQ_DATA/runs/NAME/`) holds `progress.json` (phase, done, total,
per hour, eta, tokens: read it with `cat`), `results.jsonl` (one row per question
and variant), `run.json`, `extract-report.json` (cost of extraction),
`extract-failures.json`, `settings.json` (the settings used), `index-*.json` and,
after `report`, `report.md`, `analysis.json` and `verdict-sample.md`.

## Settings, tuning and the final split

Every setting is in one file of `settings/`. The questions are split by a rule of
their ids (`../README.md`): 15% for tuning, the rest only for the final run.

* Tune only on the `tune` split. Write every setting tried, with the numbers it
  gave, in `tuning-log.md`.
* Freeze the choice in `settings/frozen.json` (`"frozen": true`) and commit it.
* `run.sh run ... final` (or `all`) refuses unless that file is committed and
  unchanged and has `"frozen": true`, and refuses a second final run unless
  `GQ_FINAL_AGAIN=1`. The binary also refuses the final split without frozen
  settings and records the file's SHA-256 and the commit in `run.json`.

## What the statistics do

Correct is 1 point, partly 0.5, wrong 0 (the strict reading, only correct counts,
is reported too). The differences between variants are paired over the questions
and bootstrapped (seed and number of resamples in `report.mjs`). For multi-document
questions the better of A and B is the one with the higher mean on those questions;
C or D must be 10 points above it with the 95% interval above zero. For simple
questions C and D must be at most 2 points below A. The search time and the
visibility marks are measured elsewhere (`graph-search-latency.yml`, the layout's
integration tests) and are not part of this run.

## Limits to keep in mind

* The judge is the same model as the one that answers. `verdict-sample.md` holds
  40 random verdicts, the variant hidden, for a person to check.
* Questions and reference answers are model work, checked by models; a person has
  reviewed a sample.
* Token budgets are counted in cl100k, not in the chat model's own tokens.
* The chat model is shared. The runner uses at most 8 requests at a time and holds
  half of them back when a token takes twice as long as at the start.
