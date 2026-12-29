#!/usr/bin/env node
// The benchmark of the tool surface of an agent (ADR-0073, story 1).
//
//   node tools/tool-surface-bench/bench.mjs check
//   node tools/tool-surface-bench/bench.mjs run --label full --agents agents.json --out runs/full
//   node tools/tool-surface-bench/bench.mjs report --run runs/full
//   node tools/tool-surface-bench/bench.mjs compare --a runs/full --b runs/deferred
//
// `run` needs ELITEA_URL, ELITEA_TOKEN and ELITEA_PROJECT_ID in the environment
// (the names of the last two can be changed). See README.md.
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { parseArgs } from 'node:util';
import { createClient } from './lib/api.mjs';
import { compareReport, runReport } from './lib/report.mjs';
import { DEFAULT_REPEATS, parallelism, pendingJobs, prepareTasks, runJob, runPool } from './lib/runner.mjs';
import { openRun, readMeta, readResults } from './lib/store.mjs';
import { GROUPS, loadTasks } from './lib/tasks.mjs';

const HERE = dirname(fileURLToPath(import.meta.url));
const GUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

const OPTIONS = {
  label: { type: 'string' },
  agents: { type: 'string' },
  out: { type: 'string' },
  run: { type: 'string' },
  a: { type: 'string' },
  b: { type: 'string' },
  repeats: { type: 'string' },
  parallel: { type: 'string' },
  groups: { type: 'string' },
  tasks: { type: 'string' },
  'tasks-file': { type: 'string' },
  note: { type: 'string' },
  project: { type: 'string' },
  'url-env': { type: 'string' },
  'token-env': { type: 'string' },
  'project-env': { type: 'string' },
  'turn-timeout': { type: 'string' },
  'time-tolerance': { type: 'string' },
  'retry-errors': { type: 'boolean' },
  'keep-conversations': { type: 'boolean' },
  help: { type: 'boolean' },
};

const USAGE = `usage: bench.mjs <check | run | report | compare> [options]
  check                              validate tasks.json and list the groups
  run --label NAME --agents FILE --out DIR [--repeats 5] [--parallel 4]
      [--groups data,plain] [--tasks id,id] [--tasks-file tasks-twin.json] [--turn-timeout 300] [--note TEXT]
      [--retry-errors] [--keep-conversations]
  report --run DIR [--out FILE]
  compare --a DIR --b DIR [--out FILE] [--time-tolerance 0.05]
The deployment address, the token and the project come from ELITEA_URL,
ELITEA_TOKEN and ELITEA_PROJECT_ID (--url-env, --token-env, --project-env
name other variables). Running the same command again resumes a stopped run.`;

const fail = (message) => {
  console.error(message);
  process.exit(2);
};

function selectTasks(all, values) {
  const groups = values.groups?.split(',').map((g) => g.trim()).filter(Boolean);
  const ids = values.tasks?.split(',').map((g) => g.trim()).filter(Boolean);
  for (const g of groups ?? []) if (!(g in GROUPS)) fail(`unknown group ${g}; the groups are ${Object.keys(GROUPS).join(', ')}`);
  const chosen = all.filter((t) => (!groups || groups.includes(t.group)) && (!ids || ids.includes(t.id)));
  for (const id of ids ?? []) if (!all.some((t) => t.id === id)) fail(`unknown task ${id}`);
  if (chosen.length === 0) fail('no task is selected');
  return chosen;
}

function readAgents(path) {
  const file = JSON.parse(readFileSync(path, 'utf8'));
  for (const [profile, id] of Object.entries(file.agents ?? {})) if (typeof id !== 'string' || !GUID.test(id)) fail(`the agent of profile ${profile} is not a GUID`);
  return file;
}

async function run(values) {
  if (!values.label || !values.agents || !values.out) fail('run needs --label, --agents and --out');
  const repeats = values.repeats === undefined ? DEFAULT_REPEATS : Number(values.repeats);
  if (!Number.isInteger(repeats) || repeats < 1 || repeats > 20) fail('--repeats must be a whole number from 1 to 20');
  let parallel;
  try {
    parallel = parallelism(values.parallel);
  } catch (error) {
    fail(error.message);
  }
  const turnSeconds = values['turn-timeout'] === undefined ? 300 : Number(values['turn-timeout']);
  if (!Number.isFinite(turnSeconds) || turnSeconds < 10) fail('--turn-timeout is in seconds, at least 10');
  const env = (name, fallback) => process.env[values[name] ?? fallback];
  const origin = env('url-env', 'ELITEA_URL');
  const token = env('token-env', 'ELITEA_TOKEN');
  const projectId = values.project ?? env('project-env', 'ELITEA_PROJECT_ID');
  if (!origin || !token || !projectId || !GUID.test(projectId)) fail('set ELITEA_URL, ELITEA_TOKEN and ELITEA_PROJECT_ID (a GUID), or name other variables with --url-env, --token-env and --project-env');

  const { tasks: all, digest } = values['tasks-file'] ? loadTasks(resolve(values['tasks-file']), { partial: true }) : loadTasks(resolve(HERE, 'tasks.json'));
  const agentsFile = readAgents(values.agents);
  let tasks;
  try {
    tasks = prepareTasks(selectTasks(all, values), agentsFile);
  } catch (error) {
    fail(error.message);
  }
  const out = resolve(values.out);
  const store = openRun(out, { label: values.label, startedAt: new Date().toISOString(), tasksDigest: digest, repeats, taskIds: tasks.map((t) => t.id), note: values.note ?? agentsFile.note ?? '' });
  const jobs = pendingJobs(tasks, repeats, readResults(out), values['retry-errors'] === true);
  const planned = tasks.length * repeats;
  console.error(`${planned - jobs.length} of ${planned} jobs are on disk; ${jobs.length} to run, ${parallel} at a time`);

  const abort = new AbortController();
  process.once('SIGINT', () => {
    console.error('stopping; run the same command again to resume');
    abort.abort();
  });
  const client = createClient({ origin, token });
  const options = { label: values.label, fixtures: resolve(HERE, 'fixtures'), turnTimeoutMs: turnSeconds * 1000, usageWaitMs: 20_000, usagePollMs: 1000, pollMs: 2000, keepConversations: values['keep-conversations'] === true };
  const ctx = { client, projectId, agents: agentsFile.agents, versions: new Map(), options, signal: abort.signal };
  let finished = planned - jobs.length;
  await runPool(jobs, parallel, async ({ task, repeat }) => {
    const result = await runJob(ctx, task, repeat);
    store.append(result);
    finished++;
    console.error(`[${finished}/${planned}] ${task.id} #${repeat} ${result.solved ? 'solved' : result.error ? `error: ${result.error}` : 'not solved'}`);
  }, abort.signal);
  if (abort.signal.aborted) process.exit(130);
  console.error(`done: ${out}`);
}

function emit(text, out) {
  if (out) {
    mkdirSync(dirname(resolve(out)), { recursive: true });
    writeFileSync(out, text);
    console.error(`written: ${out}`);
  } else {
    process.stdout.write(text);
  }
}

async function main() {
  const { positionals, values } = parseArgs({ options: OPTIONS, allowPositionals: true });
  const [command] = positionals;
  if (values.help || !command) {
    console.log(USAGE);
    return;
  }
  if (command === 'check') {
    const { tasks, digest } = loadTasks(resolve(HERE, 'tasks.json'));
    console.log(`${tasks.length} tasks (digest ${digest}): ${Object.keys(GROUPS).map((g) => `${g} ${tasks.filter((t) => t.group === g).length}`).join(', ')}`);
  } else if (command === 'run') {
    await run(values);
  } else if (command === 'report') {
    if (!values.run) fail('report needs --run');
    emit(runReport(readMeta(values.run), readResults(values.run)), values.out);
  } else if (command === 'compare') {
    if (!values.a || !values.b) fail('compare needs --a and --b');
    const timeTolerance = values['time-tolerance'] === undefined ? undefined : Number(values['time-tolerance']);
    emit(compareReport(readMeta(values.a), readResults(values.a), readMeta(values.b), readResults(values.b), { timeTolerance }), values.out);
  } else {
    fail(`unknown command ${command}\n${USAGE}`);
  }
}

main().catch((error) => {
  console.error(error instanceof Error ? error.message : String(error));
  process.exit(1);
});
