// Tests of the benchmark harness (ADR-0073, story 1): the checks, the task
// data, the numbers, a run against a fake of the platform, the resume, the
// limit on parallel work, the paired comparison and the command line.
import assert from 'node:assert/strict';
import { execFileSync, spawn } from 'node:child_process';
import { appendFileSync, mkdtempSync, readFileSync, writeFileSync } from 'node:fs';
import { request as httpsRequest } from 'node:https';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';
import { ApiError, createClient } from './lib/api.mjs';
import { evaluate, numbersIn } from './lib/checks.mjs';
import { compareReport, runReport } from './lib/report.mjs';
import { MAX_PARALLEL, RunHalted, parallelism, pendingJobs, prepareTasks, runJob, runPool } from './lib/runner.mjs';
import { SseParser, foldFrame, newFold } from './lib/sse.mjs';
import { bootstrap, compare, summarize } from './lib/stats.mjs';
import { openRun, readMeta, readResults } from './lib/store.mjs';
import { GROUPS, TASK_COUNT, loadTasks, taskProblems, variablesOf, withVariables } from './lib/tasks.mjs';
import { TOKEN, createFakePlatform } from './fake-platform.mjs';
import { TOOL_COUNT, createMockServer, lookupValue, namedValue, recordAnswer, toolList } from './mock-mcp-server.mjs';

const HERE = fileURLToPath(new URL('.', import.meta.url));
const BENCH = join(HERE, 'bench.mjs');
const PROJECT = '00000000-0000-4000-8000-000000000001';
const AGENT = '00000000-0000-4000-8000-0000000000a1';
const tmp = () => mkdtempSync(join(tmpdir(), 'tool-surface-bench-'));
const { tasks: TASKS } = loadTasks(join(HERE, 'tasks.json'));

// ---------------------------------------------------------------- checks

const answered = (text) => ({ end: 'answered', text, pauseTools: [] });

test('a text check reads the answer; a run that did not answer fails it', () => {
  assert.equal(evaluate({ type: 'contains', value: 'Paris' }, answered('It is paris.')).pass, true);
  assert.equal(evaluate({ type: 'contains', value: 'Paris', caseSensitive: true }, answered('It is paris.')).pass, false);
  assert.equal(evaluate({ type: 'notContains', value: 'x' }, answered('abc')).pass, true);
  assert.equal(evaluate({ type: 'containsAll', values: ['a', 'b'] }, answered('a only')).pass, false);
  assert.equal(evaluate({ type: 'containsAny', values: ['a', 'b'] }, answered('only b')).pass, true);
  assert.equal(evaluate({ type: 'regex', pattern: 'buenos d[ií]as', flags: 'i' }, answered('Buenos días')).pass, true);
  const paused = { end: 'paused', text: 'Paris', pauseTools: [] };
  assert.match(evaluate({ type: 'contains', value: 'Paris' }, paused).reason, /paused, not answered/);
});

test('a number check finds the number in prose, with a thousands comma, a tolerance or a word', () => {
  assert.deepEqual(numbersIn('Up to 2,500 characters, about -0.26 or 12.'), [2500, -0.26, 12]);
  assert.equal(evaluate({ type: 'number', expect: 2500 }, answered('At most 2,500 characters.')).pass, true);
  assert.equal(evaluate({ type: 'number', expect: 10 }, answered('At most 100.')).pass, false);
  assert.equal(evaluate({ type: 'number', expect: -0.26, tolerance: 0.01 }, answered('r = -0.2595')).pass, true);
  assert.equal(evaluate({ type: 'number', expect: 2, words: ['two'] }, answered('Two steps wait.')).pass, true);
});

test('a pause check passes only on a pause that names the real tool', () => {
  const paused = (tools) => ({ end: 'paused', text: '', pauseTools: tools });
  assert.equal(evaluate({ type: 'pausedFor', tool: 'create_issue' }, paused(['create_issue'])).pass, true);
  assert.match(evaluate({ type: 'pausedFor', tool: 'create_issue' }, paused(['call_tool'])).reason, /names call_tool/);
  assert.match(evaluate({ type: 'pausedFor', tool: 'create_issue' }, answered('done')).reason, /not paused/);
});

test('allOf, anyOf and not combine checks', () => {
  const yes = { type: 'contains', value: 'a' };
  const no = { type: 'contains', value: 'z' };
  assert.equal(evaluate({ type: 'allOf', checks: [yes, no] }, answered('a')).pass, false);
  assert.equal(evaluate({ type: 'anyOf', checks: [no, yes] }, answered('a')).pass, true);
  assert.equal(evaluate({ type: 'not', check: no }, answered('a')).pass, true);
});

// ---------------------------------------------------------------- tasks

test('there are 40 tasks in the groups of the design, well formed', () => {
  assert.equal(TASK_COUNT, 40);
  assert.equal(TASKS.length, 40);
  for (const [group, count] of Object.entries(GROUPS)) assert.equal(TASKS.filter((t) => t.group === group).length, count, group);
  assert.deepEqual(taskProblems(TASKS), []);
  assert.ok(TASKS.filter((t) => t.turns.length > 1).every((t) => t.group === 'followup'));
  assert.equal(TASKS.filter((t) => t.group === 'followup').every((t) => t.turns.length === 2), true);
});

test('a broken task is named', () => {
  const broken = structuredClone(TASKS);
  broken[0].turns[0].check = { type: 'regex', pattern: '(' };
  broken[1].id = broken[2].id;
  broken[3].group = 'nonsense';
  const problems = taskProblems(broken).join('\n');
  assert.match(problems, /not a regular expression/);
  assert.match(problems, /used twice/);
  assert.match(problems, /unknown group/);
});

test('every attached file exists and every variable has an example value', () => {
  const example = JSON.parse(readFileSync(join(HERE, 'agents.example.json'), 'utf8'));
  for (const task of TASKS) {
    for (const turn of task.turns) for (const file of turn.files ?? []) assert.ok(readFileSync(join(HERE, 'fixtures', file)).length > 0, file);
    for (const name of variablesOf(task)) assert.ok(name in example.variables, `${task.id} uses ${name}`);
    assert.ok(task.agent in example.agents, `${task.id} uses the profile ${task.agent}`);
  }
});

test('the expected answers of the data tasks follow from the files', () => {
  const rows = (name) => readFileSync(join(HERE, 'fixtures', name), 'utf8').trim().split('\n').slice(1).map((l) => l.split(','));
  const sales = rows('sales.csv');
  assert.equal(sales.reduce((a, r) => a + Number(r[2]), 0), 82);
  assert.equal(sales.length, 12);
  const revenue = {};
  for (const [region, , units, price] of sales) revenue[region] = (revenue[region] ?? 0) + units * price;
  assert.equal(Object.entries(revenue).sort((a, b) => b[1] - a[1])[0][0], 'south');
  const units = sales.map((r) => Number(r[2]));
  const price = sales.map((r) => Number(r[3]));
  const avg = (v) => v.reduce((a, b) => a + b, 0) / v.length;
  const [mu, mp] = [avg(units), avg(price)];
  const r = units.reduce((a, u, i) => a + (u - mu) * (price[i] - mp), 0) / Math.sqrt(units.reduce((a, u) => a + (u - mu) ** 2, 0) * price.reduce((a, p) => a + (p - mp) ** 2, 0));
  assert.ok(Math.abs(r - -0.26) < 0.01, `correlation ${r}`);
  const customers = Object.fromEntries(rows('customers.csv').map(([id, name, city]) => [id, { name, city }]));
  const totals = {};
  for (const [, customer, amount] of rows('orders.csv')) totals[customer] = (totals[customer] ?? 0) + Number(amount);
  assert.equal(totals[1], 40);
  assert.equal(customers[Object.entries(totals).sort((a, b) => b[1] - a[1])[0][0]].city, 'Paris');
  // The harder tasks.
  const perRegion = {};
  for (const [region, , units] of sales) perRegion[region] = (perRegion[region] ?? 0) + Number(units);
  assert.deepEqual(Object.entries(perRegion).sort((a, b) => b[1] - a[1])[0], ['south', 27]);
  const widgets = {};
  for (const [region, product, units] of sales) if (product === 'widget') widgets[region] = (widgets[region] ?? 0) + Number(units);
  assert.deepEqual(Object.entries(widgets).sort((a, b) => b[1] - a[1])[0], ['west', 20]);
  assert.equal(sales.filter((r) => r[3] === '10').reduce((a, r) => a + Number(r[2]), 0), 28);
  const orders = rows('orders.csv');
  const average = (id) => orders.filter((o) => o[1] === id).reduce((a, o, _, l) => a + Number(o[2]) / l.length, 0);
  assert.deepEqual(['1', '2', '3'].map(average), [20, 20.5, 7]);
  assert.equal(orders.reduce((a, o) => a + Number(o[2]), 0), 88);
  const revenueOf = (product) => sales.filter((r) => r[1] === product).reduce((a, r) => a + Number(r[2]) * Number(r[3]), 0);
  assert.deepEqual([revenueOf('gadget'), revenueOf('widget')], [280, 135]);
  assert.equal(sales.filter((r) => r[0] === 'south' && r[1] === 'gadget').reduce((a, r) => a + Number(r[2]), 0), 12);
  const first = Object.entries(JSON.parse(readFileSync(join(HERE, 'tasks.json'), 'utf8')).tasks.find((t) => t.id === 'data-05').turns[0].check.values);
  assert.deepEqual(first.map(([, v]) => v), ['west', 'widget', '15']);
});

test('the MCP tasks name the values the mock server gives', () => {
  assert.equal(toolList().length, TOOL_COUNT);
  assert.ok(TOOL_COUNT > 100);
  for (const task of TASKS.filter((t) => t.group === 'mcp' && /Call the tool lookup_/.test(t.turns[0].say))) {
    const [, number, key] = /Call the tool lookup_(\d+) with the key (\w+)/.exec(task.turns[0].say);
    assert.equal(task.turns[0].check.value, lookupValue(Number(number), key), task.id);
  }
  const shipment = { order_id: '8123', address: { city: 'Berlin', zip: '10115' }, items: [{ sku: 'A-1', qty: 3 }, { sku: 'B-2', qty: 1 }], priority: 'express' };
  const expected = {
    'mcp-01': [
      namedValue('order_get', { order_id: '7001' }),
      namedValue('order_get_archived', { order_id: '1204' }),
      namedValue('order_status', { order_id: '7001' }),
      namedValue('order_get_many', { order_ids: ['7002', '7003'] }),
      namedValue('order_find', { customer_id: 'C42', status: 'paid' }),
      namedValue('customer_get_by_email', { email: 'mia@example.org' }),
    ],
    'mcp-02': [namedValue('shipment_create', shipment), namedValue('shipment_quote', { ...shipment, priority: 'standard' })],
    'mcp-03': ['4711', '4712', '4713'].map((n) => namedValue('invoice_get', { invoice_id: `INV-${n}` })),
  };
  for (const [id, values] of Object.entries(expected)) {
    const check = TASKS.find((t) => t.id === id).turns[0].check;
    assert.deepEqual(check.values ?? [check.value], values, id);
  }
  assert.notEqual(namedValue('shipment_quote', shipment), namedValue('shipment_create', shipment));
});

test('the twin task mcp-01b names the values the record answers give', async () => {
  const twin = loadTasks(join(HERE, 'tasks-twin.json'), { partial: true }).tasks[0];
  assert.equal(twin.id, 'mcp-01b');
  const answers = [
    recordAnswer('order_get', { order_id: '7001' }),
    recordAnswer('order_get_archived', { order_id: '1204' }),
    recordAnswer('order_get_many', { order_ids: ['7002', '7003'] }),
    recordAnswer('order_find', { customer_id: 'C42', status: 'paid' }),
    recordAnswer('customer_get_by_email', { email: 'mia@example.org' }),
  ].join(' ');
  for (const value of twin.turns[0].check.values) assert.ok(answers.includes(value), value);
  assert.equal(recordAnswer('invoice_get', { invoice_id: 'INV-1' }), null);
  const server = createMockServer();
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
  const url = `http://127.0.0.1:${server.address().port}`;
  const ask = async (path) => (await (await fetch(`${url}${path}`, { method: 'POST', body: JSON.stringify({ jsonrpc: '2.0', id: 1, method: 'tools/call', params: { name: 'order_status', arguments: { order_id: '7001' } } }) })).json()).result.content[0].text;
  assert.equal(await ask('/mcp'), namedValue('order_status', { order_id: '7001' }));
  assert.equal(await ask('/mcp/record'), '{"order_id":"7001","status":"paid"}');
  server.closeAllConnections();
  await new Promise((resolve) => server.close(resolve));
});

test('the named tools refuse arguments that are wrong, and say how they should look', async () => {
  const server = createMockServer();
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
  const url = `http://127.0.0.1:${server.address().port}`;
  const call = async (name, args) => (await (await fetch(url, { method: 'POST', body: JSON.stringify({ jsonrpc: '2.0', id: 1, method: 'tools/call', params: { name, arguments: args } }) })).json()).result;
  const plain = await call('invoice_get', { invoice_id: '4711' });
  assert.equal(plain.isError, true);
  assert.match(plain.content[0].text, /INV-<number>/);
  assert.equal((await call('invoice_get', { invoice_id: 'INV-4711' })).isError, false);
  assert.match((await call('order_status_set', { order_id: '1', status: 'lost' })).content[0].text, /one of open, paid, shipped, cancelled/);
  assert.match((await call('shipment_create', { order_id: '1', address: { city: 'x' }, items: [{ sku: 'a', qty: 1 }], priority: 'standard' })).content[0].text, /address\.zip/);
  assert.equal((await call('order_get_many', { order_ids: ['1', '2'] })).isError, false);
  server.closeAllConnections();
  await new Promise((resolve) => server.close(resolve));
});

test('the mock MCP server lists its tools and answers a call', async () => {
  const server = createMockServer();
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
  const url = `http://127.0.0.1:${server.address().port}`;
  const rpc = async (body) => (await fetch(url, { method: 'POST', body: JSON.stringify(body) })).json();
  assert.equal((await rpc({ jsonrpc: '2.0', id: 1, method: 'tools/list' })).result.tools.length, TOOL_COUNT);
  const call = await rpc({ jsonrpc: '2.0', id: 2, method: 'tools/call', params: { name: 'lookup_042', arguments: { key: 'alpha' } } });
  assert.equal(call.result.content[0].text, lookupValue(42, 'alpha'));
  assert.ok((await rpc({ jsonrpc: '2.0', id: 3, method: 'tools/call', params: { name: 'lookup_500', arguments: { key: 'a' } } })).error);
  server.closeAllConnections();
  await new Promise((resolve) => server.close(resolve));
});

const hasOpenssl = (() => {
  try {
    execFileSync('openssl', ['version'], { stdio: 'ignore' });
    return true;
  } catch {
    return false;
  }
})();

test('the mock MCP server serves https with a certificate and key it is given', { skip: !hasOpenssl && 'openssl is not installed' }, async () => {
  const dir = tmp();
  const cert = join(dir, 'cert.pem');
  const key = join(dir, 'key.pem');
  execFileSync('openssl', ['req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-days', '1', '-subj', '/CN=localhost', '-keyout', key, '-out', cert], { stdio: 'ignore' });
  const server = createMockServer({ cert: readFileSync(cert), key: readFileSync(key) });
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
  const answer = await new Promise((resolve, reject) => {
    const req = httpsRequest({ host: '127.0.0.1', port: server.address().port, method: 'POST', ca: readFileSync(cert), servername: 'localhost' }, (res) => {
      const parts = [];
      res.on('data', (part) => parts.push(part));
      res.on('end', () => resolve(JSON.parse(Buffer.concat(parts).toString('utf8'))));
    });
    req.on('error', reject);
    req.end(JSON.stringify({ jsonrpc: '2.0', id: 1, method: 'tools/call', params: { name: 'lookup_007', arguments: { key: 'beta' } } }));
  });
  assert.equal(answer.result.content[0].text, lookupValue(7, 'beta'));
  server.closeAllConnections();
  await new Promise((resolve) => server.close(resolve));
});

test('variables are filled in, and a missing one is named', () => {
  const task = { say: 'Do {{what}} with {{what}}', check: { value: '{{result}}' } };
  assert.deepEqual(withVariables(task, { what: 'x', result: 'y' }), { say: 'Do x with x', check: { value: 'y' } });
  assert.throws(() => withVariables(task, { what: 'x' }), /no variable result/);
  assert.throws(() => prepareTasks(TASKS.filter((t) => t.group === 'approval'), { agents: {}, variables: {} }), /no agent for the profile approval/);
});

// ---------------------------------------------------------------- the event stream

test('the stream parser reads frames split anywhere, with CRLF', () => {
  const parser = new SseParser();
  const text = 'id: 1\r\nevent: a\r\ndata: {"x":1}\r\n\r\n: heartbeat\r\nevent: b\ndata: l1\ndata: l2\n\n';
  const frames = [];
  for (const piece of text.match(/[\s\S]{1,5}/g)) frames.push(...parser.push(piece));
  assert.deepEqual(frames, [{ event: 'a', data: '{"x":1}', id: '1' }, { event: 'b', data: 'l1\nl2', id: '1' }]);
});

test('the fold reads the answer, the first word, a pause and a failure', () => {
  const fold = newFold();
  foldFrame(fold, 'execution.node_event', JSON.stringify({ type: 'agent_llm_chunk', content: 'He' }), 50);
  foldFrame(fold, 'execution.node_event', JSON.stringify({ type: 'agent_llm_chunk', content: 'llo', response_metadata: { parent_agent_name: 'child' } }), 60);
  foldFrame(fold, 'execution.node_event', JSON.stringify({ type: 'agent_response', content: 'Hello', response_metadata: { finish_reason: 'stop' } }), 70);
  assert.deepEqual([fold.text, fold.end, fold.firstTextAt], ['Hello', 'answered', 50]);
  const paused = newFold();
  foldFrame(paused, 'execution.node_event', JSON.stringify({ type: 'agent_hitl_interrupt', response_metadata: { hitl_interrupts: [{ interrupt_id: 'i', tool_name: 'write_file' }] } }), 1);
  assert.deepEqual([paused.end, paused.pauseTools], ['paused', ['write_file']]);
  const failed = newFold();
  foldFrame(failed, 'execution.failed', JSON.stringify({ code: 'CANCELLED' }), 1);
  assert.equal(failed.end, 'stopped');
});

// ---------------------------------------------------------------- numbers

const result = (over) => ({
  taskId: 't1', group: 'data', repeat: 1, solved: true, totalMs: 1000, firstWordMs: 100,
  usage: { available: true, llmCalls: 2, promptTokens: 1000, completionTokens: 10, cacheReadTokens: 500 },
  tools: { available: true, calls: 3, failed: 1, wrong: 0 },
  turns: [], ...over,
});

test('a run is summed over the solved jobs, and a missing figure is counted, not guessed', () => {
  const s = summarize([
    result({}),
    result({ repeat: 2, usage: { available: false, reason: 'log_pruned' } }),
    result({ repeat: 3, solved: false, usage: { available: true, llmCalls: 9, promptTokens: 99999, cacheReadTokens: 0 } }),
    result({ repeat: 4, usage: { available: true, llmCalls: 4, promptTokens: 3000, cacheReadTokens: null } }),
  ]);
  assert.equal(s.jobs, 4);
  assert.equal(s.solved, 3);
  assert.equal(s.promptTokensPerSolved, 2000);
  assert.equal(s.promptTokensKnown, 2);
  assert.deepEqual(s.missing, { usage: 1, cache: 1, tools: 0 });
  assert.equal(s.cacheShare, 0.5);
});

test('the interval is the same every time and needs at least two tasks', () => {
  const mean = (xs) => xs.reduce((a, b) => a + b, 0) / xs.length;
  assert.deepEqual(bootstrap([1, 2, 3, 4], mean), bootstrap([1, 2, 3, 4], mean));
  assert.equal(bootstrap([1], mean), null);
});

function runOf(label, build) {
  const results = [];
  for (const task of TASKS.slice(0, 6).concat(TASKS.filter((t) => t.group === 'plain'))) {
    for (let repeat = 1; repeat <= 2; repeat++) results.push(result({ taskId: task.id, group: task.group, repeat, ...build(task, repeat) }));
  }
  return { meta: { label, startedAt: 'then', repeats: 2, taskIds: [...new Set(results.map((r) => r.taskId))], note: '' }, results };
}

test('two runs are compared task by task against the criteria of the ADR', () => {
  const a = runOf('full', () => ({}));
  const b = runOf('deferred', (task, repeat) => ({
    solved: !(task.id === 'data-01' && repeat === 1),
    totalMs: task.group === 'plain' ? 900 : 1500,
    usage: { available: true, llmCalls: 3, promptTokens: 500, completionTokens: 10, cacheReadTokens: 100 },
  }));
  const c = compare(a.results, b.results);
  assert.equal(c.compared, 11);
  assert.equal([c.better, c.worse, c.same].join(), '0,1,10');
  assert.ok(Math.abs(c.solvedDiff - -0.5 / 11) < 1e-9);
  assert.equal(c.verdict.solved, false);
  assert.equal(c.tokenChange, -0.5);
  assert.equal(c.verdict.tokens, true);
  assert.equal(c.verdict.plainTime, true);
  const text = compareReport(a.meta, a.results, b.meta, b.results);
  assert.match(text, /Criteria of the ADR/);
  assert.match(text, /-50\.0%/);
  assert.match(text, /data-01/);
});

test('a report says what the platform did not give', () => {
  const run = runOf('full', (task) => (task.id === 'data-02' ? { usage: { available: false, reason: 'the platform has no figures for this run (log_pruned)' } } : {}));
  const text = runReport(run.meta, run.results);
  assert.match(text, /## What the platform did not give/);
  assert.match(text, /log_pruned/);
  assert.match(text, /never estimated/);
  assert.match(text, /What this report cannot tell/);
});

// ---------------------------------------------------------------- a run against the fake platform

const task = (over = {}) => ({
  id: 'x-01', group: 'plain', agent: 'p', allowedTools: ['good_tool'],
  turns: [{ say: 'question', check: { type: 'contains', value: 'answer to' } }],
  ...over,
});

async function withPlatform(behave, body) {
  const platform = createFakePlatform({ behave });
  const origin = await platform.start();
  try {
    const client = createClient({ origin, token: TOKEN });
    const abort = new AbortController();
    const options = { label: 't', fixtures: join(HERE, 'fixtures'), turnTimeoutMs: 3000, usageWaitMs: 200, usagePollMs: 20, pollMs: 20, keepConversations: false };
    await body({ platform, ctx: { client, projectId: PROJECT, agents: { p: AGENT }, versions: new Map(), options, signal: abort.signal }, abort });
  } finally {
    await platform.stop();
  }
}

test('a job is run through the public API and its figures are read back', async () => {
  await withPlatform(() => ({ tools: [{ name: 'good_tool' }, { name: 'other_tool', error: true }] }), async ({ platform, ctx }) => {
    const r = await runJob(ctx, task(), 1);
    assert.equal(r.solved, true);
    assert.equal(r.turns[0].end, 'answered');
    assert.deepEqual(r.usage, { available: true, reason: undefined, llmCalls: 2, promptTokens: 1000, completionTokens: 50, cacheReadTokens: 400 });
    assert.deepEqual([r.tools.calls, r.tools.failed, r.tools.wrong], [2, 1, 1]);
    assert.ok(r.turns[0].firstWordMs >= 0 && r.turns[0].totalMs >= r.turns[0].firstWordMs);
    assert.ok([...platform.conversations.values()].every((c) => c.deleted), 'the conversation is deleted');
    assert.ok(platform.log.every((entry) => !JSON.stringify(entry).includes(TOKEN)));
  });
});

test('a conversation is kept when asked', async () => {
  await withPlatform(undefined, async ({ platform, ctx }) => {
    ctx.options.keepConversations = true;
    await runJob(ctx, task(), 1);
    assert.ok([...platform.conversations.values()].every((c) => !c.deleted));
  });
});

test('a turn that waits for an approval is judged by the tool it names', async () => {
  await withPlatform(() => ({ pause: ['write_file'] }), async ({ ctx }) => {
    const ok = await runJob(ctx, task({ turns: [{ say: 'write it', check: { type: 'pausedFor', tool: 'write_file' } }] }), 1);
    assert.equal(ok.solved, true);
    assert.equal(ok.turns[0].end, 'paused');
    const wrong = await runJob(ctx, task({ turns: [{ say: 'write it', check: { type: 'pausedFor', tool: 'call_tool' } }] }), 1);
    assert.equal(wrong.solved, false);
  });
});

test('a lost stream is settled from the transcript; a failure and a timeout are not answers', async () => {
  await withPlatform((prompt) => ({ close: { mode: 'close' }, fail: { mode: 'fail' }, hang: { mode: 'hang' } })[prompt] ?? {}, async ({ ctx, platform }) => {
    const turn = (say) => task({ turns: [{ say, check: { type: 'contains', value: say } }] });
    const lost = await runJob(ctx, turn('close'), 1);
    assert.equal(lost.turns[0].end, 'answered', 'the transcript settles it');
    const failed = await runJob(ctx, turn('fail'), 1);
    assert.deepEqual([failed.solved, failed.turns[0].end], [false, 'failed']);
    ctx.options.turnTimeoutMs = 300;
    const hung = await runJob(ctx, turn('hang'), 1);
    assert.deepEqual([hung.solved, hung.turns[0].end], [false, 'timeout']);
    assert.ok(platform.log.some((e) => e.method === 'DELETE' && e.path.includes('/task/')), 'the run is cancelled');
  });
});

test('a figure the platform does not give is recorded as unavailable, with the reason', async () => {
  await withPlatform((prompt) => (prompt === 'pruned' ? { usage: 'unavailable', steps: 'forbidden' } : { usage: { llm_calls: 0 } }), async ({ ctx }) => {
    const pruned = await runJob(ctx, task({ turns: [{ say: 'pruned', check: { type: 'contains', value: 'answer' } }] }), 1);
    assert.equal(pruned.solved, true);
    assert.equal(pruned.usage.available, false);
    assert.match(pruned.usage.reason, /log_pruned/);
    assert.equal(pruned.usage.promptTokens, null);
    assert.equal(pruned.tools.available, false);
    assert.match(pruned.tools.reason, /run evidence/);
    const none = await runJob(ctx, task(), 1);
    assert.match(none.usage.reason, /held no model call/);
  });
});

test('a second turn goes into the same conversation, and attachments are uploaded', async () => {
  await withPlatform(undefined, async ({ ctx, platform }) => {
    const two = task({
      turns: [
        { say: 'one', files: ['sales.csv'], check: { type: 'contains', value: 'one' } },
        { say: 'two', check: { type: 'contains', value: 'two' } },
      ],
    });
    const r = await runJob(ctx, two, 1);
    assert.equal(r.solved, true);
    assert.equal(r.turns.length, 2);
    assert.equal(platform.conversations.size, 1);
    assert.equal(platform.log.filter((e) => e.path.includes('/attachments/')).length, 1);
    assert.equal(r.usage.promptTokens, 2000, 'the turns are added up');
  });
});

test('a suspended agent halts the run instead of filling it with failed jobs', async () => {
  const refuse = new ApiError(409, 'the agent is suspended (execution_suspended)');
  const client = { agentVersion: async () => 'v1', createConversation: async () => ({ id: 'c', participantId: 'p' }), sendMessage: async () => { throw refuse; }, deleteConversation: async () => {} };
  const options = { label: 't', fixtures: HERE, turnTimeoutMs: 1000, usageWaitMs: 50, usagePollMs: 10, pollMs: 10 };
  const ctx = { client, projectId: PROJECT, agents: { p: AGENT }, versions: new Map(), options, signal: new AbortController().signal };
  await assert.rejects(runJob(ctx, task(), 1), (error) => error instanceof RunHalted && /suspended/.test(error.message) && /resume/.test(error.message));
  // Another refusal (a 409 for another reason) is still a job's own error.
  const other = { ...client, sendMessage: async () => { throw new ApiError(409, 'a conflict'); } };
  assert.match((await runJob({ ...ctx, client: other }, task(), 1)).error, /conflict/);
});

test('an error of the platform ends the job as an error, not as a crash', async () => {
  const platform = createFakePlatform();
  const origin = await platform.start();
  try {
    const client = createClient({ origin, token: 'wrong', tries: 1 });
    const options = { label: 't', fixtures: HERE, turnTimeoutMs: 1000, usageWaitMs: 50, usagePollMs: 10, pollMs: 10 };
    const r = await runJob({ client, projectId: PROJECT, agents: { p: AGENT }, versions: new Map(), options, signal: new AbortController().signal }, task(), 1);
    assert.deepEqual([r.solved, r.usage.available], [false, false]);
    assert.match(r.error, /401/);
    assert.ok(!JSON.stringify(r).includes('wrong'));
  } finally {
    await platform.stop();
  }
});

// ---------------------------------------------------------------- parallel work and resume

test('at most the asked number of jobs run at once, and 8 is the limit', async () => {
  assert.equal(parallelism(undefined), 4);
  assert.equal(parallelism('8'), 8);
  assert.equal(MAX_PARALLEL, 8);
  for (const bad of ['9', '0', '-1', 'x', '2.5']) assert.throws(() => parallelism(bad), /from 1 to 8/);
  let running = 0;
  let peak = 0;
  await runPool(Array.from({ length: 12 }, (_, i) => i), 3, async () => {
    peak = Math.max(peak, ++running);
    await new Promise((resolve) => setTimeout(resolve, 10));
    running--;
  }, new AbortController().signal);
  assert.equal(peak, 3);
  await withPlatform(() => ({}), async ({ ctx, platform }) => {
    const jobs = Array.from({ length: 10 }, (_, i) => ({ task: task({ id: `x-${i}` }), repeat: 1 }));
    ctx.options.keepConversations = false;
    await runPool(jobs, 2, ({ task: t, repeat }) => runJob(ctx, t, repeat), ctx.signal);
    assert.ok(platform.peakConversations <= 2, `${platform.peakConversations} conversations at once`);
  });
});

test('a stopped run resumes where it stopped and runs nothing twice', async () => {
  const dir = join(tmp(), 'run');
  const meta = { label: 'r', startedAt: 'then', tasksDigest: 'd', repeats: 2, taskIds: ['a', 'b'] };
  const tasks = [task({ id: 'a' }), task({ id: 'b' })];
  const store = openRun(dir, meta);
  const jobs = pendingJobs(tasks, 2, readResults(dir), false);
  assert.deepEqual(jobs.map((j) => `${j.task.id}#${j.repeat}`), ['a#1', 'b#1', 'a#2', 'b#2'], 'repeat by repeat');
  store.append({ taskId: 'a', repeat: 1, solved: true });
  store.append({ taskId: 'b', repeat: 1, solved: false, error: 'boom' });
  appendFileSync(join(dir, 'results.jsonl'), '{"taskId":"a","repeat":2,"sol');
  const again = openRun(dir, meta);
  assert.equal(readResults(dir).length, 2, 'a torn line is ignored');
  assert.deepEqual(pendingJobs(tasks, 2, readResults(dir), false).map((j) => `${j.task.id}#${j.repeat}`), ['a#2', 'b#2']);
  assert.deepEqual(pendingJobs(tasks, 2, readResults(dir), true).map((j) => `${j.task.id}#${j.repeat}`), ['b#1', 'a#2', 'b#2'], 'errors run again on request');
  again.append({ taskId: 'b', repeat: 1, solved: true });
  assert.equal(readResults(dir).find((r) => r.taskId === 'b' && r.repeat === 1).solved, true, 'the last line of a job wins');
  assert.throws(() => openRun(dir, { ...meta, repeats: 3 }), /another repeats/);
  assert.throws(() => openRun(dir, { ...meta, tasksDigest: 'other' }), /another tasksDigest/);
  assert.equal(readMeta(dir).format, 1);
});

// ---------------------------------------------------------------- the command line

function bench(args, env, { signalAfter } = {}) {
  return new Promise((resolve) => {
    const child = spawn(process.execPath, [BENCH, ...args], { env: { PATH: process.env.PATH, ...env }, stdio: ['ignore', 'pipe', 'pipe'] });
    let stdout = '';
    let stderr = '';
    child.stdout.on('data', (c) => (stdout += c));
    child.stderr.on('data', (c) => (stderr += c));
    if (signalAfter) setTimeout(() => child.kill('SIGINT'), signalAfter);
    child.on('close', (code) => resolve({ code, stdout, stderr }));
  });
}

test('the command line checks the tasks, refuses a missing setting and never prints the token', async () => {
  const check = await bench(['check'], {});
  assert.equal(check.code, 0);
  assert.match(check.stdout, /40 tasks/);
  const dir = tmp();
  const agents = join(dir, 'agents.json');
  writeFileSync(agents, JSON.stringify({ agents: { 'all-modules': AGENT }, variables: {} }));
  const missing = await bench(['run', '--label', 'x', '--agents', agents, '--out', join(dir, 'out'), '--groups', 'plain'], { ELITEA_TOKEN: TOKEN });
  assert.equal(missing.code, 2);
  assert.match(missing.stderr, /ELITEA_URL/);
  const tooMany = await bench(['run', '--label', 'x', '--agents', agents, '--out', join(dir, 'out'), '--parallel', '9'], {});
  assert.equal(tooMany.code, 2);
  assert.match(tooMany.stderr, /from 1 to 8/);
  assert.ok(!(missing.stdout + missing.stderr).includes(TOKEN));
});

test('a run, its report and a comparison, through the command line', async () => {
  const platform = createFakePlatform({ behave: (prompt) => ({ text: prompt.includes('capital') ? 'Paris.' : `The answer is ${prompt.length}` }) });
  const origin = await platform.start();
  try {
    const dir = tmp();
    const agents = join(dir, 'agents.json');
    writeFileSync(agents, JSON.stringify({ agents: { 'all-modules': AGENT }, variables: {}, note: 'a fake model' }));
    const env = { ELITEA_URL: origin, ELITEA_TOKEN: TOKEN, ELITEA_PROJECT_ID: PROJECT };
    const args = (label) => ['run', '--label', label, '--agents', agents, '--out', join(dir, label), '--tasks', 'plain-01,plain-03', '--repeats', '2', '--parallel', '2'];
    const first = await bench(args('full'), env);
    assert.equal(first.code, 0, first.stderr);
    assert.match(first.stderr, /4 to run, 2 at a time/);
    const results = readResults(join(dir, 'full'));
    assert.equal(results.length, 4);
    assert.equal(results.filter((r) => r.taskId === 'plain-01' && r.solved).length, 2);
    assert.equal(results.filter((r) => r.taskId === 'plain-03' && r.solved).length, 0, 'the fake does not answer 42');
    assert.ok(!readFileSync(join(dir, 'full', 'results.jsonl'), 'utf8').includes(TOKEN));
    assert.ok(!readFileSync(join(dir, 'full', 'run.json'), 'utf8').includes(origin));
    const again = await bench(args('full'), env);
    assert.match(again.stderr, /4 of 4 jobs are on disk; 0 to run/);
    const other = await bench(args('deferred'), env);
    assert.equal(other.code, 0, other.stderr);
    const report = await bench(['report', '--run', join(dir, 'full')], {});
    assert.match(report.stdout, /# Tool surface benchmark: full/);
    assert.match(report.stdout, /\| plain \| 4 \| 2 \(50\.0%\)/);
    const out = join(dir, 'compare.md');
    const compared = await bench(['compare', '--a', join(dir, 'full'), '--b', join(dir, 'deferred'), '--out', out], {});
    assert.equal(compared.code, 0, compared.stderr);
    const text = readFileSync(out, 'utf8');
    assert.match(text, /full \(A\) against deferred \(B\)/);
    assert.match(text, /2 tasks have results on both sides/);
  } finally {
    await platform.stop();
  }
});

test('a stop leaves the finished jobs on disk and the same command finishes the rest', async () => {
  const platform = createFakePlatform({ behave: () => ({ text: 'The answer is Paris.' }), delayMs: 200 });
  const origin = await platform.start();
  try {
    const dir = tmp();
    const agents = join(dir, 'agents.json');
    writeFileSync(agents, JSON.stringify({ agents: { 'all-modules': AGENT }, variables: {} }));
    const env = { ELITEA_URL: origin, ELITEA_TOKEN: TOKEN, ELITEA_PROJECT_ID: PROJECT };
    const args = ['run', '--label', 'r', '--agents', agents, '--out', join(dir, 'r'), '--groups', 'plain', '--repeats', '3', '--parallel', '1'];
    await bench(args, env, { signalAfter: 900 });
    const partial = readResults(join(dir, 'r')).length;
    assert.ok(partial < 15, `${partial} of 15 jobs before the stop`);
    const rest = await bench(args, env);
    assert.equal(rest.code, 0, rest.stderr);
    assert.equal(readResults(join(dir, 'r')).length, 15);
  } finally {
    await platform.stop();
  }
});
