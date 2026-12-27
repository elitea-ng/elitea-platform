# Graph search test: the quality run

The runs of ADR-0055 Amendment 2 (phase Q0.5, issue 4713). The question: on
questions that need several documents, does graph search answer better than
today's hybrid search, and is it as good on simple questions? Six variants, one
model, one set of chunks, one answer length, one token budget for the passages
an answer is given:

* A: hybrid search over chunks (today);
* B: the question split into parts by the model, hybrid search per part, fused;
* C: graph search, one hop;
* D: graph search, two hops;
* E: the chunks of A and the chunks of graph search (`merge_hops` hops, 1 unless
  the settings say 2) merged by reciprocal rank in the same budget: the graph
  as a helper to today's search;
* F: the model gets today's search (A's) as a tool and may call it at most
  `agent_searches` (5) times, writing the query itself; everything it reads
  shares the same token budget as the passages of the other variants, and its
  final answer has the same length limit. This is what an agent does today, the
  baseline B, C, D and E must be read against.

The pass marks are those of ADR-0055 Amendment 2 and concern A to D only. E and F
are extra information; the report says plainly whether the best variant also
beats F (a mean difference above zero and a 95% interval above zero).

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
The tuning settings for the repeats are `tune-s1..s3.json`, the frozen ones
`frozen.json` (temperature 0) and `frozen-s1..s3.json` (the three repeats).

* Tune only on the `tune` split. Write every setting tried, with the numbers it
  gave, in `tuning-log.md`.
* Freeze the choice in `settings/frozen.json` (`"frozen": true`) and commit it.
* `run.sh run ... final` (or `all`) refuses unless that file is committed and
  unchanged and has `"frozen": true`, and refuses a second final run unless
  `GQ_FINAL_AGAIN=1`. The binary also refuses the final split without frozen
  settings and records the file's SHA-256 and the commit in `run.json`.

## Known defect found on the tuning split, and what it invalidates

About one extraction answer in five came back from the model inside a copy of the schema (`{"type": "object", "properties": {"entities": [...], ...}}`). The extractor reads the top level, so those chunks had no entities and graph search (C, D, and the graph half of E) could not reach them. The first tuning runs (`tune-1` to `tune-5`) and the answer-level run `tune-2-ans` were made on that graph: **they are not valid for C and D and are kept in `tuning-log.md`, marked invalid, for the record.** A and B do not use extraction and stand. The statement "graph search loses on simple questions" that was drawn from them was wrong: it was this defect. Recall at the level of the chunk is what exposed it: C lost the supporting chunk of 9 of 42 simple questions while document recall was 100%.

The repair is a change made after seeing results, on the tuning split and before the freeze. The rule, exactly: an extraction answer is read from inside `properties` if and only if the text from its first `{` to its last `}` is a JSON object with no top-level `entities` key and with a `properties` object whose `entities` is an array; every other answer is passed on as the model wrote it (unit test `a_normal_answer_is_never_read_differently`). The report counts the answers read this way (`schema_echoes`).

A second rule, for every chunk of every scope alike (made on the tuning split, before the freeze): an extraction answer that holds no records (a copy of the schema without content, or not JSON) is asked again once, at temperature 0.3 under its own cache step (`extract-fix`); the second answer is used if it holds records, else the first stays. An honest `"entities": []` is final. Both answers stay in the cache. The report counts `retried_answers` and `repaired_answers`; a real product would validate and retry in the same way.

A third rule, general and not made for any chunk (the one fix allowed in the reader): the extractor finds a fenced block by the first three backticks in the text, also inside a JSON string, so an answer whose description says "a fenced block marked from ``` to ```" was cut there and read as not JSON (found through the one chunk that failed, `how-to-canvas.mdx#4`: all four of its answers were valid JSON). An answer that is JSON as a whole is now passed on as the same JSON with every backtick written `\u0060` (the same text when decoded); any other text is passed on as it is. Unit test `backticks_inside_a_json_string_do_not_cut_the_answer`.

## Extraction must be complete: the rule for a scope to go on

Fixed before any result of it was seen. A scope (`core`, `tune`) goes on to the graph and the questions only if its extraction has `transient_failures` 0 and `failed_chunks` at most 0.5% of its chunks. The report states the exact numbers per scope (`extract-<scope>-final-report.json` of the run, and the Extraction section of `report.md`). A chunk that stays failed is not edited by hand; it has no entities in the graph. The final split is not run on a scope that does not meet this rule.

## Design changes after the first review (before any final run)

* **Recall at the level of the chunk.** A document in the prompt is not yet the
  supporting passage. Each question's supporting quote is looked for in the chunks:
  a chunk holds it when the quote's words stand in it in order, or nine in ten of
  its distinct words do. Only quotes that some chunk of their own document holds
  can be judged (the report counts how many); recall is then the share of those a
  chunk of the prompt holds, beside the share a returned chunk holds, the rank of
  the first such chunk and whether the token budget cut it. The report cross-tabs
  that with the points of the answer, per variant, for simple and multi-document
  questions.
* **Variant E and variant F** as above. F's passages are numbered across its
  searches, added from the top of each search until one does not fit the
  budget, and then it may no longer search. A search is the same hybrid search as
  A's, with an embedding of the query it wrote; the facts of the graph are not
  shown to the model in any variant.
* **The protocol of F (a fault found and fixed on the tuning split).** The
  test does not use the tool-call mechanism of the server: every turn of F is
  an ordinary chat request whose prompt asks for one JSON line, either
  `{"action": "search", "query": "..."}` or `{"action": "answer", "answer": "..."}`,
  the same text for every question. The first tuning repeats scored F at 0%
  because the reader accepted only that exact shape, while the model, which is
  trained to call tools, wrote the same step as `{"name":"search","query":"..."}`
  (often with an extra closing brace) or `{"name":"search","args":{"query":"..."}}`:
  all 195 stored first turns were a search, 159 of them unreadable. The server
  parses real tool calls correctly (checked with single requests), so the
  cause was the reader, not the model or the server. The reader now takes the
  first JSON object of the reply and reads the step from `action` or `name`
  and its text from the key itself or from `args` / `arguments`; this is one
  rule for every question and every turn. A reply that holds no step is asked
  again (up to `json_attempts` times, temperature 0.3). **Guard:** if in any
  repeat fewer than half of the F answers made a search, the report says
  "F not measured", gives F no score and compares nothing with it. All earlier
  F numbers are void.
* **Noise.** `run.sh repeat` runs the whole set three times with other sampling
  seeds (`sample_seed` 1, 2, 3 in `settings/*-s1..s3.json`, temperature
  `sample_temperature` 0.3 for the answers, the verdicts and F's turns; the
  searches and the split of B do not change). The score of a cell (a question and
  a variant) is the mean of its three verdicts; the bootstrap is over questions
  of those means. The report shows, per group and variant, the mean of each
  repeat with the lowest, the highest and the standard deviation, the share of
  cells whose verdict differed between repeats, and each repeat's own result for
  the pass marks. The run at temperature 0 (settings without `sample_seed`) stays
  as the reference of the tuning log.
* **One judge.** No second model can be reached from the test (only the two model
  addresses may be used), so the judge is still the model that answers. The
  sample of 40 verdicts for a person now starts with the cells whose verdicts
  differed between repeats (the least stable answers or judgements), then a
  seeded random pick.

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

* The judge is the same model as the one that answers (no second model was
  reachable). `verdict-sample.md` holds 40 verdicts, the variant hidden, for a
  person to check: the cells whose verdicts differed between repeats first.
* A quote that no single chunk holds cannot be judged at the level of the chunk;
  the report says how many these are.
* Questions and reference answers are model work, checked by models; a person has
  reviewed a sample.
* Token budgets are counted in cl100k, not in the chat model's own tokens.
* The chat model is shared. The runner uses at most 8 requests at a time and holds
  half of them back when a token takes twice as long as at the start.

## Result of the final run

The report of the final split (359 questions, three repeats) is in [final-report.md](final-report.md).
