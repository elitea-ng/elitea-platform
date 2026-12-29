#!/usr/bin/env node
// What the tool definitions really cost in tokens, against what the size test
// assumes (bytes * 3 / 8). ADR-0073, story 2.
//
// It takes one captured model request (the JSON body a worker sent to the model,
// with `messages` and `tools`), a file that names the groups of tools, and an
// OpenAI-compatible model server. For each group it sends the request with only
// that group's tools and asks for one token, then reads `usage.prompt_tokens`;
// the cost of the group is that number minus the number for the same request
// without tools. The server's own chat template does the rendering, so this is
// what a request really costs on that model.
//
//   node tools/tool-surface-bench/measure-tokens.mjs --request capture.json \
//     --groups groups.json --server <address of the server, without /v1> [--model NAME]
//
// groups.json: { "builder": ["builder_find", ...], "data": [...], "worker modules": [...] }
//
// The size test estimates the cost of definitions as bytes * 3 / 8 (measured: about 2.7 bytes per
// token on the first model tried). Two more things can be measured in the same way, for the design
// of ADR-0073 (an index of the tools, and the two tools that read a definition and call a tool):
//   --index FILE         a text (the index of tool names) added as one more system message
//   --extra-tools FILE   a JSON list of tool definitions (OpenAI function form), sent alone
// Each is a row of its own, with its bytes and its real tokens.
// A tool that is in no group is reported as "ungrouped". When the server has a
// /tokenize route, the plain JSON of each group is tokenized as well.
import { readFileSync, writeFileSync } from 'node:fs';
import { parseArgs } from 'node:util';

const { values } = parseArgs({
  options: { index: { type: 'string' }, 'extra-tools': { type: 'string' }, request: { type: 'string' }, groups: { type: 'string' }, server: { type: 'string' }, model: { type: 'string' }, out: { type: 'string' }, help: { type: 'boolean' } },
});
if (values.help || !values.request || !values.groups || !values.server) {
  console.log('usage: measure-tokens.mjs --request FILE --groups FILE --server ADDRESS [--model NAME] [--out FILE.json]');
  process.exit(values.help ? 0 : 2);
}

const request = JSON.parse(readFileSync(values.request, 'utf8'));
const groups = JSON.parse(readFileSync(values.groups, 'utf8'));
const server = values.server.replace(/\/+$/, '');
const nameOf = (tool) => tool.function?.name ?? tool.name;
const grouped = new Set(Object.values(groups).flat());
const all = request.tools ?? [];
const sets = Object.fromEntries(Object.entries(groups).map(([group, names]) => [group, all.filter((t) => names.includes(nameOf(t)))]));
const rest = all.filter((t) => !grouped.has(nameOf(t)));
if (rest.length > 0) sets.ungrouped = rest;

async function post(path, body) {
  const response = await fetch(`${server}${path}`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify(body), signal: AbortSignal.timeout(120_000) });
  if (!response.ok) throw new Error(`${path} answered ${response.status}: ${(await response.text()).slice(0, 200)}`);
  return response.json();
}

async function model() {
  if (values.model) return values.model;
  const list = await (await fetch(`${server}/v1/models`, { signal: AbortSignal.timeout(15_000) })).json();
  return list.data[0].id;
}

const name = await model();
const promptTokens = async (tools, extraMessages = []) => {
  const body = { model: name, messages: [...request.messages, ...extraMessages], max_tokens: 1, stream: false, temperature: 0 };
  if (tools.length > 0) {
    body.tools = tools;
    body.tool_choice = 'auto';
  }
  const answer = await post('/v1/chat/completions', body);
  return answer.usage.prompt_tokens;
};
const rawTokens = async (tools) => {
  try {
    return (await post('/tokenize', { model: name, prompt: JSON.stringify(tools) })).count;
  } catch {
    return null;
  }
};
const wire = (tool) => Buffer.byteLength(JSON.stringify(tool), 'utf8');
// The estimate of the size test.
const estimate = (bytes) => Math.round((bytes * 3) / 8);

const base = await promptTokens([]);
const rows = [];
for (const [group, tools] of Object.entries(sets)) {
  const withGroup = await promptTokens(tools);
  const bytes = tools.reduce((sum, t) => sum + wire(t), 0);
  rows.push({ group, tools: tools.length, bytes, estimate: estimate(bytes), tokens: withGroup - base, rawJsonTokens: await rawTokens(tools) });
}
const everything = await promptTokens(all);
const totalBytes = all.reduce((sum, t) => sum + wire(t), 0);
rows.push({ group: 'all together', tools: all.length, bytes: totalBytes, estimate: estimate(totalBytes), tokens: everything - base, rawJsonTokens: await rawTokens(all) });

if (values['extra-tools']) {
  const extra = JSON.parse(readFileSync(values['extra-tools'], 'utf8'));
  const bytes = extra.reduce((sum, t) => sum + wire(t), 0);
  rows.push({ group: 'extra tools', tools: extra.length, bytes, estimate: estimate(bytes), tokens: (await promptTokens(extra)) - base, rawJsonTokens: await rawTokens(extra) });
}
if (values.index) {
  const text = readFileSync(values.index, 'utf8');
  const bytes = Buffer.byteLength(text, 'utf8');
  const withIndex = await promptTokens([], [{ role: 'system', content: text }]);
  rows.push({ group: 'index text', tools: 0, bytes, estimate: estimate(bytes), tokens: withIndex - base, rawJsonTokens: null });
}

const result = { model: name, requestWithoutTools: base, requestWithAllTools: everything, groups: rows.map((r) => ({ ...r, bytesPerToken: Number((r.bytes / r.tokens).toFixed(2)) })) };
console.log(`model ${name}: the request without tools is ${base} prompt tokens, with all ${all.length} tools ${everything}\n`);
console.log('| Group | Tools | Bytes | Bytes x 3/8 | Real tokens | Bytes per token | Raw JSON tokens |');
console.log('| --- | --- | --- | --- | --- | --- | --- |');
for (const r of result.groups) console.log(`| ${r.group} | ${r.tools} | ${r.bytes} | ${r.estimate} | ${r.tokens} | ${r.bytesPerToken} | ${r.rawJsonTokens ?? 'n/a'} |`);
if (values.out) writeFileSync(values.out, `${JSON.stringify(result, null, 2)}\n`);
