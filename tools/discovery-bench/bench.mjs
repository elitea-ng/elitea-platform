#!/usr/bin/env node
// The test set of Auto-discovery in chats (ADR-0080, story 0).
//
//   node tools/discovery-bench/bench.mjs check
//   node tools/discovery-bench/bench.mjs plan --kinds agent,pipeline --parallel 8
//   node tools/discovery-bench/bench.mjs recall
//   node tools/discovery-bench/bench.mjs offline --model-class large --out runs/baseline
//   node tools/discovery-bench/bench.mjs run --model-class large --out runs/live     (a deployment)
//   node tools/discovery-bench/bench.mjs score --run runs/baseline [--gate]
//   node tools/discovery-bench/bench.mjs cleanup --run runs/live
//   node tools/discovery-bench/bench.mjs golden [--write]
//
// `offline` needs DISCOVERY_MODEL_URL and DISCOVERY_MODEL_NAME (and
// DISCOVERY_MODEL_KEY if the server wants one). `run` needs ELITEA_URL,
// ELITEA_TOKEN and ELITEA_PROJECT_ID, and DISCOVERY_MODEL_NAME as the model is
// named in the deployment. Nothing is called except by `offline` and `run`.
// See README.md.
import { existsSync, mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { parseArgs } from 'node:util';
import { KINDS } from './lib/catalogue.mjs';
import { CASES } from './lib/cases.mjs';
import { createDeployClient, createLedger, removeLedger } from './lib/deploy.mjs';
import { indexCases, searchCases } from './lib/golden.mjs';
import { governedCases } from './lib/governed-golden.mjs';
import { MARKS, MODEL_CLASSES } from './lib/marks.mjs';
import { createChat, probe } from './lib/model.mjs';
import { DEFAULT_REPEATS, DEFAULT_SIZES, buildJobs, costOf } from './lib/plan.mjs';
import { measureRecall } from './lib/recall.mjs';
import { launchableIn } from './lib/governed.mjs';
import { GOLDEN_DIR, toolkitsLaunchable } from './lib/render.mjs';
import { buildResult, gate, renderReport } from './lib/report.mjs';
import { fileLedger, parallelism, pairedMeasures, pending, runLive, runOffline } from './lib/run.mjs';
import { openRun, readJobs, readMeta, writeText } from './lib/store.mjs';
import { measureTokens, tokenMeasures, tokenSizes } from './lib/tokens.mjs';

const HERE = dirname(fileURLToPath(import.meta.url));
const GUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const DISCOVERY_MODES = ['legacy', 'governed', 'governed_toolkits', 'unknown'];
const GATE_EXIT = 3;

const OPTIONS = {
  out: { type: 'string' },
  run: { type: 'string' },
  kinds: { type: 'string' },
  sizes: { type: 'string' },
  repeats: { type: 'string' },
  parallel: { type: 'string' },
  seed: { type: 'string' },
  cases: { type: 'string' },
  'model-class': { type: 'string' },
  'discovery-mode': { type: 'string' },
  temperature: { type: 'string' },
  'extra-body': { type: 'string' },
  'turn-timeout': { type: 'string' },
  paired: { type: 'string' },
  'seconds-per-call': { type: 'string' },
  'no-tokens': { type: 'boolean' },
  'no-recall': { type: 'boolean' },
  'retry-errors': { type: 'boolean' },
  'keep-conversations': { type: 'boolean' },
  'allow-existing-items': { type: 'boolean' },
  gate: { type: 'boolean' },
  'require-all': { type: 'boolean' },
  write: { type: 'boolean' },
  help: { type: 'boolean' },
};

const USAGE = `usage: bench.mjs <check | plan | recall | offline | run | score | cleanup | golden> [options]
  check                              validate the cases, the marks and the captured files
  plan [options]                     the jobs and the model requests of a run, and what they cost
  recall                             the search recall at 5,000 items (no model)
  offline --model-class large|small --out DIR [options]
                                     run against any OpenAI-compatible endpoint (DISCOVERY_MODEL_URL, DISCOVERY_MODEL_NAME)
  run --model-class large|small --out DIR [options]
                                     run against a deployment (ELITEA_URL, ELITEA_TOKEN, ELITEA_PROJECT_ID, DISCOVERY_MODEL_NAME)
  score --run DIR [--gate]           score the jobs on disk again and write result.json and report.md
  cleanup --run DIR                  remove what a stopped \`run\` left in the project
  golden [--write]                   check, or write again, the files of fixtures/golden/ that the product's tests read
options of plan, offline and run
  --kinds agent,pipeline[,toolkit]   what the catalogue holds (default agent,pipeline)
  --sizes 50[,5,500,5000]            catalogue sizes of the pick and "nothing fits" cases (50 is always run)
  --repeats 3  --parallel 4  --seed N  --cases id,id
  --discovery-mode legacy|governed|governed_toolkits   legacy (default) or the governed list, search and limits; named in the report
                                     (\`run\`: what the deployment is set to; it changes only the search recall)
  --gate                             exit ${GATE_EXIT} when a pass mark is missed (otherwise the exit code does not depend on the marks)
  --require-all                      with --gate: a measure that was not measured fails too
  --no-tokens  --no-recall           leave those measures out
offline only:  --temperature 0.6  --extra-body '{"json":"merged into each request"}'
run only:      --paired N (repeats of the paired time and token runs)  --turn-timeout 300  --keep-conversations  --allow-existing-items`;

const fail = (message, code = 2) => {
  console.error(message);
  process.exit(code);
};

function list(text, fallback) {
  return text === undefined ? fallback : text.split(',').map((s) => s.trim()).filter(Boolean);
}

function common(values) {
  const kinds = list(values.kinds, ['agent', 'pipeline']);
  for (const k of kinds) if (!KINDS.includes(k)) fail(`unknown kind ${k}; the kinds are ${KINDS.join(', ')}`);
  const sizes = list(values.sizes, DEFAULT_SIZES.map(String)).map(Number);
  if (sizes.some((s) => !Number.isInteger(s) || s < 5 || s > 5000)) fail('--sizes are whole numbers from 5 to 5000');
  const repeats = values.repeats === undefined ? DEFAULT_REPEATS : Number(values.repeats);
  if (!Number.isInteger(repeats) || repeats < 1 || repeats > 20) fail('--repeats must be a whole number from 1 to 20');
  let parallel;
  try {
    parallel = parallelism(values.parallel);
  } catch (error) {
    fail(error.message);
  }
  const seed = values.seed === undefined ? 20261231 : Number(values.seed);
  if (!Number.isInteger(seed)) fail('--seed must be a whole number');
  const only = values.cases ? list(values.cases) : undefined;
  for (const id of only ?? []) if (!CASES.some((c) => c.id === id)) fail(`unknown case ${id}`);
  const discoveryMode = values['discovery-mode'] ?? 'unknown';
  if (!DISCOVERY_MODES.includes(discoveryMode)) fail(`--discovery-mode is one of ${DISCOVERY_MODES.join(', ')}`);
  return { kinds, sizes, repeats, parallel, seed, only, discoveryMode };
}

function modelClassOf(values) {
  const modelClass = values['model-class'] ?? process.env.DISCOVERY_MODEL_CLASS;
  if (!MODEL_CLASSES.includes(modelClass)) fail(`--model-class is required: one of ${MODEL_CLASSES.join(', ')}`);
  return modelClass;
}

function plan(values) {
  const c = common(values);
  const built = buildJobs({ kinds: c.kinds, sizes: c.sizes, repeats: c.repeats, toolkitsLaunchable: launchableIn(c.discoveryMode), only: c.only });
  const tokenCalls = values['no-tokens'] ? 0 : tokenSizes(c.discoveryMode).length + 2; // one without the surface, one per size, one for nothing to find
  return { ...c, ...built, tokenCalls, cost: costOf({ jobs: built.jobs, tokenCalls }) };
}

function printPlan(p, secondsPerCall) {
  const { cost } = p;
  const eta = (calls) => `${Math.ceil((calls * secondsPerCall) / p.parallel / 60)} min`;
  console.log(`jobs: ${cost.jobs} (${p.selected.length} cases, sizes ${p.sizes.join(', ')}, ${p.repeats} repeats, kinds ${p.kinds.join(', ')})`);
  console.log(`model requests: at least ${cost.least}, usually about ${cost.usual}, at most ${cost.most} (${p.tokenCalls} of them for the token figures)`);
  console.log(`at ${p.parallel} in parallel and ${secondsPerCall} s a request: about ${eta(cost.usual)} (the usual count), at most ${eta(cost.most)}`);
  for (const s of p.skipped) console.log(`skipped: ${s.id}: ${s.reason}`);
}

function chatFromEnv(values) {
  const address = process.env.DISCOVERY_MODEL_URL;
  const model = process.env.DISCOVERY_MODEL_NAME;
  if (!address || !model) fail('set DISCOVERY_MODEL_URL and DISCOVERY_MODEL_NAME (and DISCOVERY_MODEL_KEY if the server wants a key)');
  let extraBody = {};
  if (values['extra-body']) {
    try {
      extraBody = JSON.parse(values['extra-body']);
    } catch {
      fail('--extra-body must be a JSON object');
    }
  }
  const temperature = values.temperature === undefined ? 0.6 : Number(values.temperature);
  if (!Number.isFinite(temperature) || temperature < 0 || temperature > 2) fail('--temperature is a number from 0 to 2');
  try {
    return createChat({ address, model, key: process.env.DISCOVERY_MODEL_KEY, temperature, extraBody });
  } catch (error) {
    return fail(error.message);
  }
}

function emitResult(out, meta, jobs, extras, skipped, values) {
  const result = buildResult({ meta, jobs, extra: extras.figures, tokens: extras.tokens ?? null, paired: extras.paired ?? null, skipped });
  writeText(out, 'result.json', `${JSON.stringify(result, null, 2)}\n`);
  writeText(out, 'report.md', renderReport(result));
  console.error(`written: ${join(out, 'result.json')} and ${join(out, 'report.md')}`);
  const verdict = gate(result, { requireAll: values['require-all'] === true });
  if (values.gate) {
    if (!verdict.pass) {
      for (const reason of verdict.reasons) console.error(`gate: ${reason}`);
      process.exitCode = GATE_EXIT;
    } else {
      console.error('gate: every pass mark that was measured is met');
    }
  }
  return result;
}

async function offline(values) {
  if (!values.out) fail('offline needs --out');
  const modelClass = modelClassOf(values);
  const p = plan(values);
  const chat = chatFromEnv(values);
  try {
    await probe(chat);
  } catch (error) {
    fail(`the model endpoint does not answer, nothing was run: ${error.message}`);
  }
  const out = resolve(values.out);
  const meta = { mode: 'offline', modelClass, discoveryMode: p.discoveryMode, kinds: p.kinds, sizes: p.sizes, repeats: p.repeats, seed: p.seed, caseIds: p.selected.map((c) => c.id), startedAt: new Date().toISOString() };
  const store = openRun(out, meta);
  const done = readJobs(out);
  const todo = pending(p.jobs, done, values['retry-errors'] === true);
  console.error(`${p.jobs.length - todo.length} of ${p.jobs.length} jobs are on disk; ${todo.length} to run, ${p.parallel} at a time`);
  const abort = new AbortController();
  process.once('SIGINT', () => {
    console.error('stopping; run the same command again to resume');
    abort.abort();
  });
  await runOffline({ chat, jobs: todo, kinds: p.kinds, seed: p.seed, mode: p.discoveryMode, store, parallel: p.parallel, signal: abort.signal, log: (line) => console.error(line) });
  if (abort.signal.aborted) process.exit(130);
  const failed = readJobs(out).filter((job) => job.error !== undefined).length;
  if (failed > 0) {
    console.error(`${failed} of ${p.jobs.length} jobs ended with an error and are not in the figures; run again with --retry-errors`);
    process.exitCode = 1;
  }
  const figures = {};
  let tokens = null;
  if (!values['no-tokens']) {
    tokens = await measureTokens({ chat, seed: p.seed, mode: p.discoveryMode, kinds: p.kinds });
    Object.assign(figures, tokenMeasures(tokens));
  }
  if (!values['no-recall']) Object.assign(figures, measureRecall({ seed: p.seed, mode: p.discoveryMode }));
  emitResult(out, meta, readJobs(out), { figures, tokens }, p.skipped, values);
}

async function live(values) {
  if (!values.out) fail('run needs --out');
  const modelClass = modelClassOf(values);
  const p = plan(values);
  const origin = process.env.ELITEA_URL;
  const token = process.env.ELITEA_TOKEN;
  const projectId = process.env.ELITEA_PROJECT_ID;
  const modelName = process.env.DISCOVERY_MODEL_NAME;
  if (!origin || !token || !projectId || !GUID.test(projectId) || !modelName) fail('set ELITEA_URL, ELITEA_TOKEN, ELITEA_PROJECT_ID (a GUID) and DISCOVERY_MODEL_NAME (the model as the deployment names it)');
  const modelProject = process.env.DISCOVERY_MODEL_PROJECT_ID;
  if (modelProject && !GUID.test(modelProject)) fail('DISCOVERY_MODEL_PROJECT_ID must be a GUID');
  const turnSeconds = values['turn-timeout'] === undefined ? 300 : Number(values['turn-timeout']);
  if (!Number.isFinite(turnSeconds) || turnSeconds < 10) fail('--turn-timeout is in seconds, at least 10');
  const pairedRepeats = values.paired === undefined ? 0 : Number(values.paired);
  if (!Number.isInteger(pairedRepeats) || pairedRepeats < 0 || pairedRepeats > 20) fail('--paired is a whole number from 0 to 20');
  const client = createDeployClient({ origin, token });
  const out = resolve(values.out);
  const meta = { mode: 'deployment', modelClass, discoveryMode: p.discoveryMode, kinds: p.kinds, sizes: p.sizes, repeats: p.repeats, seed: p.seed, caseIds: p.selected.map((c) => c.id), startedAt: new Date().toISOString() };
  mkdirSync(out, { recursive: true });
  // The project must hold nothing else that could be found: a model chat sees every item of it.
  const existing = await client.countItems(projectId);
  if (existing.applications + existing.toolkits > 0 && !values['allow-existing-items']) fail(`the project already holds ${existing.applications} agents or pipelines and ${existing.toolkits} toolkits; a model chat sees them too. Use an empty project, or --allow-existing-items if you accept that they take part.`, 1);
  const store = openRun(out, meta);
  const done = readJobs(out);
  const todo = pending(p.jobs, done, values['retry-errors'] === true);
  console.error(`${p.jobs.length - todo.length} of ${p.jobs.length} jobs are on disk; ${todo.length} to run, ${p.parallel} at a time`);
  const abort = new AbortController();
  process.once('SIGINT', () => {
    console.error('stopping; the items are removed and the same command resumes');
    abort.abort();
  });
  const ledger = fileLedger(out);
  const ctx = { client, projectId, ledger, model: { name: modelName, projectId: modelProject }, signal: abort.signal, options: { turnTimeoutMs: turnSeconds * 1000, pollMs: 1500, settleTries: 10, keepConversations: values['keep-conversations'] === true } };
  const pairedPrompts = CASES.filter((c) => c.group === 'nothing').flatMap((c) => c.requests.slice(0, 1));
  const ran = await runLive({ ctx, jobs: todo, kinds: p.kinds, seed: p.seed, store, parallel: p.parallel, signal: abort.signal, log: (line) => console.error(line), pairedPrompts, pairedRepeats });
  if (abort.signal.aborted) process.exit(130);
  const measured = pairedMeasures(ran.paired);
  const figures = { ...measured.figures };
  if (!values['no-recall']) Object.assign(figures, measureRecall({ seed: p.seed, mode: p.discoveryMode }));
  emitResult(out, meta, readJobs(out), { figures, paired: measured.summary }, p.skipped, values);
}

function score(values) {
  if (!values.run) fail('score needs --run');
  const out = resolve(values.run);
  const meta = readMeta(out);
  const figures = {};
  let tokens = null;
  const resultPath = join(out, 'result.json');
  if (existsSync(resultPath)) {
    // Figures that no job feeds (tokens, paired times) are kept from the result that the run wrote.
    const old = JSON.parse(readFileSync(resultPath, 'utf8'));
    tokens = old.tokens ?? null;
    for (const m of old.measures) if (m.measured && ['added_tokens_on', 'added_tokens_idle', 'ttft_p50', 'ttft_p95'].includes(m.id)) figures[m.id] = m.measured;
  }
  if (!values['no-recall']) Object.assign(figures, measureRecall({ seed: meta.seed, mode: meta.discoveryMode }));
  const { skipped } = buildJobs({ kinds: meta.kinds, sizes: meta.sizes, repeats: meta.repeats, toolkitsLaunchable: launchableIn(meta.discoveryMode), only: meta.caseIds });
  emitResult(out, meta, readJobs(out), { figures, tokens }, skipped, values);
}

async function cleanup(values) {
  if (!values.run) fail('cleanup needs --run');
  const out = resolve(values.run);
  const path = join(out, 'created.json');
  if (!existsSync(path)) {
    console.error('nothing to clean up: no created.json');
    return;
  }
  const origin = process.env.ELITEA_URL;
  const token = process.env.ELITEA_TOKEN;
  const projectId = process.env.ELITEA_PROJECT_ID;
  if (!origin || !token || !projectId || !GUID.test(projectId)) fail('set ELITEA_URL, ELITEA_TOKEN and ELITEA_PROJECT_ID (a GUID)');
  const ledger = createLedger({ write: (entries) => writeFileSync(path, `${JSON.stringify(entries, null, 2)}\n`) });
  ledger.entries.push(...JSON.parse(readFileSync(path, 'utf8')));
  const result = await removeLedger({ client: createDeployClient({ origin, token }), projectId, ledger });
  console.error(`removed ${result.removed}; ${result.left} left`);
  if (result.left > 0) process.exitCode = 1;
}

function recall(values) {
  const { seed, discoveryMode: mode } = common(values);
  console.log(JSON.stringify(measureRecall({ seed, mode }), null, 2));
}

function golden(values) {
  const files = { 'index-cases.json': indexCases(), 'search-cases.json': searchCases(), 'governed-cases.json': governedCases() };
  let stale = 0;
  for (const [name, content] of Object.entries(files)) {
    const text = `${JSON.stringify(content, null, 2)}\n`;
    const path = join(GOLDEN_DIR, name);
    if (values.write) {
      writeFileSync(path, text);
      console.log(`written: ${path}`);
    } else if (!existsSync(path) || readFileSync(path, 'utf8') !== text) {
      console.error(`${name} is not what the port makes; run \`golden --write\` (and see that the product's test still passes)`);
      stale++;
    }
  }
  if (!values.write && stale === 0) console.log('the golden files match the port');
  if (stale > 0) process.exitCode = 1;
}

function check() {
  const seen = new Set();
  const problems = [];
  for (const c of CASES) {
    if (seen.has(c.id)) problems.push(`case ${c.id} is listed twice`);
    seen.add(c.id);
    if (c.requests.length === 0) problems.push(`case ${c.id} has no request`);
  }
  if (new Set(MARKS.map((m) => m.id)).size !== MARKS.length) problems.push('a measure is listed twice');
  const surfaceFile = join(GOLDEN_DIR, 'surface.json');
  if (!existsSync(surfaceFile)) problems.push('fixtures/golden/surface.json is missing');
  if (!existsSync(join(GOLDEN_DIR, 'governed-surface.json'))) problems.push('fixtures/golden/governed-surface.json is missing');
  if (problems.length > 0) {
    for (const p of problems) console.error(p);
    process.exit(1);
  }
  console.log(`${CASES.length} cases, ${MARKS.length} measures; toolkits launchable by the captured surface: ${toolkitsLaunchable()}`);
}

async function main() {
  const { positionals, values } = parseArgs({ options: OPTIONS, allowPositionals: true });
  const [command] = positionals;
  if (values.help || !command) {
    console.log(USAGE);
    return;
  }
  if (command === 'check') check();
  else if (command === 'plan') printPlan(plan(values), values['seconds-per-call'] === undefined ? 10 : Number(values['seconds-per-call']));
  else if (command === 'recall') recall(values);
  else if (command === 'offline') await offline(values);
  else if (command === 'run') await live(values);
  else if (command === 'score') score(values);
  else if (command === 'cleanup') await cleanup(values);
  else if (command === 'golden') golden(values);
  else fail(`unknown command ${command}\n${USAGE}`);
}

main().catch((error) => {
  console.error(error instanceof Error ? error.message : String(error));
  process.exit(1);
});

