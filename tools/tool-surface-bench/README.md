# Tool surface benchmark

This tool measures what the tool definitions cost an agent, and whether the
agent still does its work. It is the benchmark of
[ADR-0073](https://github.com/elitea-ng/elitea-docs) (tools on demand,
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
an agents file. Copy `agents.example.json` and fill it in.

| Profile | What the agent must have |
| --- | --- |
| `all-modules` | Every built-in module on: data analysis, the builder, the planner, attachments, sub-agents. It must be able to run code for the data tools. |
| `approval` | A toolkit with write tools that need an approval, and one with read tools that need none. The tool names and the requests go in `variables` of the agents file. |
| `mcp-large` | The mock MCP server of this folder as an MCP server, with all its 120 tools selected. |

Start the mock server where the deployment can reach it:
`node tools/tool-surface-bench/mock-mcp-server.mjs --listen <host>:<port>`.

All agents of one run should use the same model. Write the model in `note`
(in the agents file, or with `--note`). The report prints it.

The tasks that ask for an approval (group `approval`) end when the agent waits
for the approval. The benchmark does not approve. It checks that the wait names
the real tool.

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
  platform (not the jobs that were solved or not solved).
- `--keep-conversations`: keep the conversations. By default each one is
  deleted when its job ends. They are named `tool-surface-bench <label> <task> #<repeat>`.

### Stop and resume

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
| `data` | 8 | Questions about attached CSV files |
| `builder` | 8 | Facts that the builder tools and references hold. Nothing is created |
| `planner` | 5 | Make and follow a plan |
| `approval` | 5 | Write tools that need an approval, and read tools that need none |
| `mcp` | 5 | One call to a tool among more than 100 |
| `followup` | 4 | Two questions in one conversation |
| `plain` | 5 | Questions that need no tool |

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
| `fixtures/` | Files the tasks attach |
| `agents.example.json` | The agents file to copy |
| `mock-mcp-server.mjs` | An MCP server with 120 tools, for group `mcp` |
| `lib/` | Checks, task loading, API client, event stream, runner, store, numbers, report |
| `fake-platform.mjs`, `bench.test.mjs` | The tests |
