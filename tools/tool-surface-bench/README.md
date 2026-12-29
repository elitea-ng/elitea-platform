# Tool surface benchmark

This tool measures what the tool definitions cost an agent, and whether the
agent still does its work. It is the benchmark of
ADR-0073 (tools on demand,
story 1). It runs 40 tasks against an Elitea deployment through its public API,
once for each way the deployment sends tools, and compares the two runs task by
task.

It calls a deployment, and so a model, only when you run `bench.mjs run`. The
tests in this folder call no model and no deployment.

## What it needs

- A deployment, and an access token for it (a personal token is enough).
- A project in that deployment, and three agents in it (see "The agents").
- Node.js 22 or newer. No other package.

Set these in the environment. The token is read from the environment only. It
is sent only as a bearer header, and it is not written to any file or log.

```
ELITEA_URL=<address of the deployment>
ELITEA_TOKEN=<access token>
ELITEA_PROJECT_ID=<id of the project that holds the agents>
```

## The agents

The tasks do not create agents. They use agents you made, named by profile in
an agents file. Either copy `agents.example.json` and fill it in, or let
`setup.mjs` make the model, the three agents and the agents file (see below).

| Profile | What the agent must have |
| --- | --- |
| `all-modules` | Every built-in module on: data analysis, the builder, the planner, attachments, sub-agents. It must be able to run code for the data tools. |
| `approval` | A file toolkit whose delete tool needs an approval (an agent of the risk tier `high`), with read tools that need none. The tool names and the requests go in `variables` of the agents file. |
| `mcp-large` | The mock MCP server of this folder as an MCP server, with all its 132 tools selected. |

Start the mock server where the deployment can reach it:
`node tools/tool-surface-bench/mock-mcp-server.mjs --listen <host>:<port>`.
A worker only connects to an MCP server over https with a certificate it
trusts. The mock serves https itself when it is given a certificate and key
(PEM files) that the worker trusts:
`node tools/tool-surface-bench/mock-mcp-server.mjs --listen <host>:<port> --cert cert.pem --key key.pem`.
The address the worker uses, `https://<host>:<port>/mcp`, goes in `BENCH_MCP_URL`.

### Setting the agents up

`setup.mjs` makes the same setup again for another version of the platform. It
is idempotent: it finds what it made before by name and updates it. Everything
it needs comes from the environment:

| Variable | Meaning |
| --- | --- |
| `ELITEA_URL`, `ELITEA_TOKEN` | The deployment and a personal token |
| `ELITEA_PROJECT_ID` | Optional; the token owner's personal project by default |
| `BENCH_MODEL_BASE`, `BENCH_MODEL_NAME`, `BENCH_MODEL_KEY` | An OpenAI-compatible model server; the name defaults to the first model it lists |
| `BENCH_CONTEXT_WINDOW` | Optional; the server's own `max_model_len` by default |
| `BENCH_MODEL_LIST_BASE` | Optional; where this machine lists the models when the platform reaches the server under another address |
| `BENCH_NAME_PREFIX` | Optional; `tool-surface-bench` by default. Use another prefix for a second model: its agents, file store and connections are then separate |
| `BENCH_REASONING` | Optional; `false` for a model that is not a reasoning model |
| `BENCH_MCP_URL` | Optional; the https address of the mock MCP server, as the worker sees it. Without it there is no `mcp-large` agent |

`node setup.mjs --out agents.local.json`. The approval agent gets a file toolkit
on a bucket the script creates, two seed files the read tasks ask about, and the
risk tier `high` (setting a tier needs the owner of the agent). It never changes
the platform-wide approval policy.

### Counting tokens

`measure-tokens.mjs` sends one captured request with only one group of tool
definitions at a time (one token of output) and reads the prompt tokens the
server reports, minus the same request without tools. It compares them with
bytes x 3/8, the estimate to use for definitions (about 2.7 bytes per token was
measured on the first model tried; bytes/4 was 1.5 times too low). With
`--index FILE` and `--extra-tools FILE` it measures an index text and a list of
extra tool definitions (the two tools of ADR-0073) in the same way.

All agents of one run should use the same model. Write the model in `note`
(in the agents file, or with `--note`). The report prints it.

The tasks that ask for an approval (group `approval`) end when the agent waits
for the approval. The benchmark does not approve. It checks that the wait names
the real tool.

### The model server and cached tokens

The platform records the cached tokens the model server reports. A server that
sends no `prompt_tokens_details` reads as zero, which cannot be told apart from
"nothing was cached". When every job reads zero, the report says so and prints
`0 (not reported?)`.

## Running

Check the tasks first. This calls nothing:

```
node tools/tool-surface-bench/bench.mjs check
```

Run all 40 tasks, 5 times each, four at a time:

```
node tools/tool-surface-bench/bench.mjs run --label full --agents agents.json --out tools/tool-surface-bench/runs/full
```

Useful options:

- `--parallel N`: jobs at the same time. The default is 4. The most is 8.
- `--repeats N`: repeats of each task. The default is 5.
- `--groups data,plain` or `--tasks data-01,plain-02`: run a part.
- `--turn-timeout SECONDS`: how long one answer may take. The default is 300.
  A turn that takes longer is stopped on the server and counts as not solved.
- `--retry-errors`: run again the jobs that ended with an error of the
  platform, and the jobs whose run failed because the model service or the
  platform gave up (not the jobs that were solved or not solved).
- `--keep-conversations`: keep the conversations. By default each one is
  deleted when its job ends. They are named `tool-surface-bench <label> <task> #<repeat>`.

### Stop and resume

If the platform refuses the agent itself (HTTP 409, the agent is suspended, for example by the circuit breaker after a run of failing tool calls), the run stops with that reason at once and writes no job for it. Resume the agent, or switch the breaker off in the deployment you benchmark, and run the same command again.

Each finished job is written to `results.jsonl` in the run directory at once.
Stop the run any time (Ctrl+C), then run the same command again. Jobs that are
on disk are not run again. The repeats go round by round, so a stop leaves each
task with about the same number of results. A directory can only be resumed
with the same tasks, the same selection and the same number of repeats.

### Two sides

The benchmark compares two runs. Make each run against a deployment (or a
deployment setting) that sends tools in the way you want to measure, with the
same agents, model and tasks:

```
bench.mjs run --label full     --agents agents.json --out runs/full
bench.mjs run --label deferred --agents agents.json --out runs/deferred
bench.mjs compare --a runs/full --b runs/deferred --out comparison.md
bench.mjs report  --run runs/full --out full.md
```

`compare` takes run A as the reference. It uses only the tasks that both runs
have results for, and each task counts once.

## What a task is

`tasks.json` holds the tasks as data. Each task has a group, an agent profile,
one or two turns, a list of the tools that fit it, and an automatic check for
each turn. There is no judge model. A check reads the final answer, with these
kinds: text it must or must not contain, a regular expression, a number (with a
tolerance), a combination of checks, and, for an approval, the tool that the
wait names. A turn passes a text check only if the agent answered, and passes
the approval check only if it waited. A task is solved when every turn passes.

| Group | Tasks | What it asks |
| --- | --- | --- |
| `data` | 8 | Questions about attached CSV files; four of them need several tools in a row, a join, or the planner as well |
| `builder` | 8 | Facts that the builder tools and references hold. Nothing is created. Two ask for three facts from different places |
| `planner` | 5 | Make and follow a plan; two change or throw away a plan on the way |
| `approval` | 5 | A delete that must wait for an approval after two reads, and reads that need none |
| `mcp` | 5 | Tools among more than 100; three use tools with close names, nested arguments and enums, and a tool that refuses a wrong argument and says how it should look |
| `followup` | 4 | Two questions in one conversation; two need a tool the first turn did not use |
| `plain` | 5 | Questions that need no tool |

Fifteen tasks are hard (several modules in one task, four or more tools in a row,
tools that look alike, nested arguments, a tool error to be corrected, a follow-up
that needs a new tool). The others are the control: a model that solves those and
not the hard ones shows what the tool surface costs it. Their marks are in the `note` of each task. The first model they were tried on
(a strong one) still solved nearly all of them in three repeats, so the hard
tasks do not separate it from itself; a smaller model or a smaller context window
is where they are expected to cost something.

The files the tasks attach are in `fixtures/`. A test checks that the answers
the tasks expect follow from those files.

## What it measures

For each job the platform's own records are read after the run:

- Prompt tokens, cached tokens, completion tokens and model calls: from
  `GET /elitea_core/analytics_execution/...` (the gateway's request log).
  Calls of sub-agents are included.
- Tool calls, by name, and which of them failed: from
  `GET /elitea_core/run_steps/...`. This needs the permission to read run
  evidence.
- Time to the first word and total time: measured by the benchmark itself,
  from the send to the first text and to the end of the answer.

The report gives, per group and for all tasks: the share solved, prompt tokens
per solved task, the share of prompt tokens read from the provider's cache,
model calls, times, tool calls and wrong tool calls. The comparison adds the
three criteria of the ADR, with a 95% interval made by resampling the tasks:

- the share of solved tasks is not lower by more than 3 points,
- prompt tokens per solved task fall by at least 40%,
- plain questions are not slower (a 5% tolerance, `--time-tolerance` changes it).

## A comparison with 9.0.1

The numbers below compare the new tool surface (an index and `read_tools` /
`call_tool` instead of every definition) with 9.0.1, on a 27B-class model and on
a 12B-class model, both self-hosted. Each pair of arms ran in alternating blocks
in the same hours (except the build 1 block, which ran on the same day), so the
model server's load is about the same for both. A task is
taken from the newest block in which both arms ran it, and the build of the new
version that block used is named: the builds were improved while the
measurements went on, so the early ones are not the final one. Intervals are
95% Wilson intervals on the jobs; the whole-set line weighs every task equally
(its interval is a bootstrap over the tasks). Tokens are prompt tokens: per
solved job (solved jobs only / all jobs of the block), and for the whole set the
tokens of one job of each of the 40 tasks.

**27B-class model**

| Build (tasks) | Jobs | Solved, new | Solved, 9.0.1 | Tokens per solved job, new | 9.0.1 |
| --- | --- | --- | --- | --- | --- |
| 9 (28 tasks) | 62 / 62 | 59/62, 95% (87-98) | 60/62, 97% (89-99) | 20k / 54k | 75k / 87k |
| 7 (mcp-04, mcp-05) | 2 / 2 | 2/2 | 2/2 | 3k / 3k | 40k / 40k |
| 1 (plain and approval, 10 tasks) | 50 / 50 | 50/50, 100% (93-100) | 50/50, 100% (93-100) | 5k / 5k | 11k / 11k |
| Whole set, 40 tasks | | 98.8% (96-100) | 99.6% (99-100) | 896k | 2,078k |

Step-limit runs in the build 9 block: 3 (new) against 1 (9.0.1); all three are the task `mcp-01`, below.

**12B-class model**

| Build (tasks) | Jobs | Solved, new | Solved, 9.0.1 | Tokens per solved job, new | 9.0.1 |
| --- | --- | --- | --- | --- | --- |
| 8 (26 tasks) | 39 / 39 | 35/39, 90% (76-96) | 33/39, 85% (70-93) | 39k / 54k | 56k / 88k |
| 7 (followup-01) | 3 / 3 | 1/3 | 2/3 | 39k / 106k | 55k / 218k |
| 6 (plain, approval, followup-02..04, 13 tasks) | 26 / 26 | 25/26, 96% (81-99) | 25/26, 96% (81-99) | 8k / 12k | 15k / 17k |
| Whole set, 40 tasks | | 89.6% (80-96) | 86.7% (76-95) | 1,779k | 2,761k |

Step-limit runs in the build 8 block: 1 (new) against 3 (9.0.1). The median time
of a solved job was 12.7 s (new) and 13.7 s (9.0.1).

**Where the new version does worse: a lookup that never ends**

The task `mcp-01` asks for six values from six tools and the 120 other tools of
the server are registry lookups. The mock answers every call with a bare
8-digit hex value. A model sometimes takes the hex values for keys and goes to
the lookup tools to resolve them; each lookup answers with another hex key, so
there is nothing to find. Over three blocks on the 27B-class model (builds 7, 8
and 9) the new version solved 20 of 30 runs (67%, 49-81) and 9.0.1 solved 28 of
30 (93%, 79-98; Fisher exact test p = 0.02). Nine of the ten misses of the new
version are runs that went on with lookups until the step limit, one gave a wrong
answer. 9.0.1 explores too (3 of 12 runs in a block), but a lookup is one step
for it, and it stopped sooner. The new version needs two steps per lookup
(read the definition, then call) until it sends all definitions; from build 8 on
it does that after the third definition it has read, and the model then calls
the lookup tools directly. In the long runs the model stops reasoning after
about ten steps and repeats its calls. The captures show the same history in
the runs that answered and in the ones that did not: only the model's own
thinking after the six values differs.

The twin task `mcp-01b` has tools that answer with JSON records, as a real
system does. It did not loop: 8 of 10 runs were solved on an early build (the
two misses were not loops) and 10 of 10 on build 5, all with 5 model calls or
fewer and none at the step limit; with all definitions sent, 10 of 10 with 2
model calls. So the loop
needs answers that look like keys, and the benchmark's hex answers are part of
the cause, but a server that answers like that would meet it.

**A small model saves less**

The 12B-class model needs 36% fewer prompt tokens with the new surface (1,779k
against 2,761k), the 27B-class model 57% fewer (896k against 2,078k), and the
median time of a job is the same for the small one. The intervals of the
solved-rate overlap for both sizes, so the benchmark shows no difference in
quality for the small model either way. Where speed counts with a small model,
the setting that sends all definitions ("Send all") is the choice.

## What it cannot measure

The report says so too.

- A figure the platform does not give is shown as not available, with the
  reason. It is left out of the averages and is never estimated. This happens
  when the request log no longer holds the run, when a call was logged before
  cached tokens were recorded, and when the token cannot read run steps.
- "Wrong tool" is a call to a tool that is not in the task's list of tools that
  fit it. It is only as good as that list.
- The platform records no cause for a failed tool call. The report counts the
  steps whose summary reports an error. It cannot tell invalid arguments from
  other failures.
- The checks read the final answer. They do not prove what a tool did. The
  approval tasks do not approve, so they do not show that an approved call runs
  with the same arguments.
- Times include the network between the benchmark and the deployment.
- The effect of prompt caching on cost is not measured. Only the share of cached
  prompt tokens is.
- Small samples are noisy: 5 repeats of 40 tasks. Read the intervals.

## Tests

```
node --test tools/tool-surface-bench/bench.test.mjs
```

The tests use a fake of the platform's API (`fake-platform.mjs`). They run in CI
with the other tool checks.

## Files

| File | What it is |
| --- | --- |
| `bench.mjs` | The command line: `check`, `run`, `report`, `compare` |
| `tasks.json` | The 40 tasks |
| `tasks-twin.json` | One extra task, `mcp-01b`, run on request with `--tasks-file tasks-twin.json`: the twin of `mcp-01` whose tools answer with JSON records instead of bare hex values. It needs the agent `mcp-large-record`, which `setup.mjs` makes when `BENCH_MCP_URL` is set (the same server at the path `/mcp/record`) |
| `fixtures/` | Files the tasks attach |
| `agents.example.json` | The agents file to copy |
| `setup.mjs` | Makes the model, the agents and the agents file in a deployment |
| `measure-tokens.mjs` | Real tokens per group of tool definitions, against bytes x 3/8 |
| `mock-mcp-server.mjs` | An MCP server with 132 tools, for group `mcp`; http, or https with `--cert` and `--key` |
| `lib/` | Checks, task loading, API client, event stream, runner, store, numbers, report |
| `fake-platform.mjs`, `bench.test.mjs` | The tests |
