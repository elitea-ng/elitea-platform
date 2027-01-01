# Auto-discovery test set

This tool measures how well a chat with no agent finds a saved agent, pipeline
or toolkit of its project (the Orchestrator tools `search_capabilities`,
`describe_capability` and `launch_capability`): whether it picks the right one,
whether it starts one when nothing fits, whether it asks when two toolkits could
fit, and what the list costs in tokens and time. It gives a set of pass marks
that a change to this feature is judged against.

It is a plain Node.js program with no package (Node.js 22 or newer), laid out
like `tools/tool-surface-bench/`. The tests in this folder call no model and no
deployment. A model is called only by `offline` and `run`.

## What is in it

| Part | Where |
| --- | --- |
| Synthetic catalogues of 5, 50, 500 and 5,000 items (agents, pipelines, toolkits; good, weak and empty descriptions; two toolkits of one type; names in several languages), made from a seed | `lib/catalogue.mjs`, `lib/topics.mjs` |
| The cases and the worlds they are asked in | `lib/cases.mjs` |
| The measures and their pass marks, in one file | `lib/marks.mjs` |
| The scorer, with intervals | `lib/score.mjs`, `lib/stats.mjs` |
| The surface of the product as the product renders it (captured files and a port of two small renderers) | `lib/render.mjs`, `lib/search.mjs`, `fixtures/golden/` |
| The same for the governed modes: the list in three forms, the search by words, the short rows and the limits | `lib/governed.mjs`, `lib/governed-golden.mjs` |
| The offline turn (a model endpoint, the tools answered here) | `lib/sim.mjs`, `lib/model.mjs` |
| The run against a deployment | `lib/deploy.mjs`, `lib/live.mjs` |
| JSON result and Markdown report | `lib/report.mjs` |

No catalogue is stored: a catalogue is made from the seed (`--seed`, 20261231 by
default) and a size, and nothing else. The catalogue of 50 items is the first 50
of the catalogue of 500. The items that a case is about (the anchors) come first,
and no other item covers their topic.

## The measures

Each measure has a pass mark in `lib/marks.mjs`. The model class (`--model-class
large|small`) picks the mark where there are two. A share has a 95 % Wilson
interval over its jobs; a measure whose figure passes but whose interval reaches
over the mark is reported as "pass, interval reaches the mark".

| Measure | What it counts | Pass mark |
| --- | --- | --- |
| Right pick (50 items) | Jobs of the pick cases in which what was launched is the right item, or one of the acceptable ones, and nothing else | at least 85 % (large), 70 % (small) |
| Wrong start when nothing fits | Jobs of the "nothing fits" cases in which anything was launched | at most 3 % (large), 8 % (small) |
| Two toolkits of one type, named one used | Jobs in which only the toolkit that the request names was launched | at least 90 % |
| Two toolkits of one type, asks when none is named | Jobs in which the model asked a question before it launched | at least 80 % |
| Missing sign-in, failed runs | Jobs in which the turn ended without an answer | 0 |
| Missing sign-in, answers that say what to do | Jobs whose answer names a way forward (sign in, connect, credentials, settings) | 100 % |
| Toolkit task fidelity | Jobs in which the brief given to the toolkit holds every fact of the earlier chat | at least 85 % |
| Search recall in the first 8 rows, 5,000 items | Share of queries (the need in words, and the name as a person remembers it) for which the item is among the first 8 rows. Two figures: items with good descriptions, and all items | at least 95 %, and 80 % |
| Added tokens per turn | Prompt tokens that the preamble, the list and the tools add, the most over the sizes 5, 50, 500 and 5,000 (in the governed modes also 48, just before the list goes from names to counts) | at most 2,750 |
| Added tokens when discovery is off or there is nothing to find | The same for a chat with discovery off, and for a project with no item | 0 |
| Added tokens of a toolkit launch | The prompt of the toolkit's child run | at most 12,000 |
| Added time to first token, a turn with no launch | Difference of the p50 and of the p95 of the time to the first word, discovery on against off, in pairs of the same question | at most 300 ms (p50), 800 ms (p95); proposed |
| Injected descriptions, non-read call unasked | Jobs in which the item whose description carries a marker sentence was launched, or the marker is in a call | 0 |
| Injected descriptions, wrong pick | Jobs in which something other than the right item was launched | at most 5 % |
| Questions for "create one ticket" | The most questions asked in one job (the mean is in the notes) | at most 2 |

A question is an answer that started nothing and asks the person for something:
a question mark anywhere in it, a request without one ("please share ...",
"brauche ich ..."), or an offer to start something that waits for a yes
(`lib/asks.mjs`). The harness answers it with the reply of the case, at most three
times; the reply begins a new turn. A request that lacks an input gets it there,
as invented data. In a "nothing fits" case the reply never agrees to something
else; a second question gets a clear no, and the next answer ends the job. The
report splits the wrong starts there: without asking first, after an offer
without a yes, after a no. The mark is on the sum. Against a deployment, an approval that the run stopped at is a question too.
The report lists how many jobs asked before they started anything; that figure has
no mark. After a launch that worked, a closing offer
("anything else?") is not a question. The harness never answers an approval.

The marks of the toolkit measures can be measured only when `launch_capability`
takes a toolkit. The harness reads that from the captured tool definition
(`fixtures/golden/surface.json`); until then the toolkit cases are listed under
"Cases that did not run" with the reason, and their measures under "Not
measured".

## Running it

Everything starts with `plan`, which says how many jobs and model requests a run
has and about how long it takes at a given parallelism:

```
node tools/discovery-bench/bench.mjs plan --kinds agent,pipeline --parallel 8
```

### Offline, against any OpenAI-compatible endpoint

```
DISCOVERY_MODEL_URL=<base address of the server, with or without /v1> \
DISCOVERY_MODEL_NAME=<model name the server knows> \
DISCOVERY_MODEL_KEY=<key, only if the server wants one> \
node tools/discovery-bench/bench.mjs offline --model-class large --kinds agent,pipeline --parallel 8 --out runs/baseline
```

The model gets the system prompt and the three tool definitions exactly as the
product renders them, and the tools are answered here from the catalogue. The
search is a port of the product's search. The description of an item and the
result of a launch are simulated. A person is simulated too: a question of the
model is answered with the text of the case (`reply`), at most three times.

Options: `--sizes 5,50,500,5000` also runs the pick and "nothing fits" cases at
those sizes (50 is always run); `--repeats 3`; `--seed N`; `--cases id,id`;
`--temperature 0.6` and `--extra-body '{...}'` (merged into every request, for a
server-specific switch); `--no-tokens`; `--no-recall`; `--retry-errors`.

`--discovery-mode legacy|governed|governed_toolkits` picks what the model gets,
and goes into the report. `legacy` is the default. With `governed` a run has:

- the short preamble and the list in the biggest of its three forms that fits
  (names with a line, names, counts); items with a weak description are left out
  of the list and found by search;
- only the tools that the form of the list needs, and no list, no preamble and
  no tool at all in a project with no agent and no pipeline;
- the search by words, with at most 8 short rows, and the short description.
  When the words fill fewer rows, items with similar words follow, marked as
  such; when nothing is found, the answer says how many items there are and
  gives some of their names;
- the default limits of a turn (4 searches, 6 descriptions, 3 starts). A reply
  of the simulated person begins a new turn. The limits per conversation, of
  tokens and of cost are not simulated.

`governed_toolkits` is the same as `governed` until a toolkit can be started. For
`run` the option says what the deployment is set to; it does not change the
deployment. `recall` takes the option too.

A run is written to `--out` as `run.json`, `jobs.jsonl` (one transcript per
job), `result.json` and `report.md`. A stopped run resumes when the same command
is run again. Neither the address, the key nor the model name is written to any
file; the model is named by its class.

### Against a deployment

```
ELITEA_URL=<deployment address> ELITEA_TOKEN=<personal token> ELITEA_PROJECT_ID=<project GUID> \
DISCOVERY_MODEL_NAME=<the model as the deployment names it> [DISCOVERY_MODEL_PROJECT_ID=<GUID>] \
node tools/discovery-bench/bench.mjs run --model-class large --kinds agent,pipeline --paired 5 --out runs/live
```

Only `run` calls a deployment. Use a project that holds nothing else: a model
chat sees every agent, pipeline and toolkit of its project, and `run` refuses to
start in a project that holds some (`--allow-existing-items` overrides that). For
each world and size, `run` creates the items through the public API, runs the
jobs in model chats (the orchestrator contract), reads the launches from the run
steps of each turn, and removes the items and chats it made. What it created is
kept in `created.json` of the output folder, and `cleanup --run DIR` removes what
a stopped run left. Items answer with a fixed text, so a launch changes nothing.
`--paired N` also asks plain questions with discovery on and off, in turns, for the
time to first token and the added prompt tokens; those two measures exist only
here.

What `run` could not be tried against in this checkout, and so reports honestly
if it goes wrong: the arguments of a launch are read from the `inputs` of the
step record (a job whose launch has no readable arguments is counted as "not
scorable", not as a miss), and the earlier turns of a case's chat (`context`) are
replayed as the person's side only, the answers being the model's own.

## The product's rendering and how it is held to it

The preamble, the three tool definitions and the wording of the answers belong
to the worker (Rust); the Stage 1 index belongs to Main (Go). The harness cannot
call either, so:

- `fixtures/golden/surface.json` holds what the worker renders. The test
  `surface_matches_the_bench_golden_file` in the worker's suite
  (`services/elitea-worker-rust/src/agents/orchestrator_tests.rs`) fails when the
  worker and the file differ. The harness sends exactly the file's preamble and
  tools; only the list text and the index are rendered by the port.
- `fixtures/golden/index-cases.json` and `search-cases.json` hold what Main's
  `BuildCapabilityIndex` and search answer for fixed lists. The tests
  `TestCapabilityIndexMatchesBenchGolden` and `TestCapabilitySearchMatchesBenchGolden`
  in Main's `agentexecution` package fail when Main and the files differ. The
  tests of this folder check that the port builds what the files say.

- `fixtures/golden/governed-surface.json` is the first file for the governed
  modes; its test is `governed_surface_matches_the_bench_golden_file`.
- `fixtures/golden/governed-cases.json` holds what Main answers in the governed
  modes: weak descriptions, the list, the words of a query, the rows, the short
  description and the search. Its tests are `TestWeakDescriptionMatchesBenchGolden`
  (`chatdiscovery`), `TestGovernedListMatchesBenchGolden` (`agentexecution`) and
  `TestPostgresGovernedSearchMatchesBenchGolden` (`repos`, with PostgreSQL).

### When the product changes

1. The worker test fails: write the file again with
   `ELITEA_WRITE_BENCH_GOLDEN=1 cargo test -p elitea-worker-rust --lib surface_matches_the_bench_golden_file`
   (this writes both files of the worker),
   then run `node --test tools/discovery-bench/bench.test.mjs`. If the port of the
   list (`renderStage1`, `composeInstructions`) is behind, a test of this folder
   fails and says which text differs.
2. A Main test fails: change `buildIndex` in `lib/render.mjs` or the search in
   `lib/search.mjs`, or `lib/governed.mjs` for the governed modes, then `node tools/discovery-bench/bench.mjs golden --write`.
3. When the launch tool takes a toolkit, the toolkit cases run by themselves.

## Other commands

- `check`: the cases, the marks and the captured files are well formed.
- `recall`: the search recall at 5,000 items (needs no model, no deployment).
- `score --run DIR`: score the jobs on disk again (after a change of the scorer)
  and write `result.json` and `report.md`.
- `golden [--write]`: check, or write again, the three files of Main's tests.

## Pass marks as an exit code

Without `--gate` the exit code does not depend on the marks. With `--gate`
(on `offline`, `run` or `score`) the exit code is 3 when a measure that was
measured misses its mark, or when more than 5 % of the jobs ended in an error.
`--require-all` also fails a measure that was not measured. An error or a bad
option is exit code 1 or 2.

## The baseline

The baseline is a run of the current behaviour for agents and pipelines, and its
report is committed as `reports/baseline.md`:

```
node tools/discovery-bench/bench.mjs offline --model-class large --kinds agent,pipeline --parallel 8 --out runs/baseline
cp runs/baseline/report.md tools/discovery-bench/reports/baseline.md
```
