#!/usr/bin/env node
// Prepares a deployment for the benchmark through its public API: the model,
// and the three agents the tasks name by profile. Run it again for a new
// version of the deployment: it finds what it made before by name and updates
// it, so it can be repeated.
//
//   ELITEA_URL=... ELITEA_TOKEN=... BENCH_MODEL_BASE=... BENCH_MODEL_NAME=... \
//     node tools/tool-surface-bench/setup.mjs --out agents.local.json
//
// It writes the agents file that `bench.mjs run --agents` reads. The file holds
// agent ids only (no token, no address) and is ignored by git.
//
// Environment
//   ELITEA_URL           address of the deployment (required)
//   ELITEA_TOKEN         access token of a user who may create agents and
//                        configurations in the project (required)
//   ELITEA_PROJECT_ID    project to work in. Default: the personal project of
//                        the token's user
//   BENCH_MODEL_BASE     address of an OpenAI-compatible model server, without
//                        /v1 (required unless BENCH_MODEL_TITLE names a model
//                        the project already has)
//   BENCH_MODEL_NAME     the model's name on that server. Default: the first
//                        model the server lists
//   BENCH_MODEL_KEY      its key, when it needs one
//   BENCH_CONTEXT_WINDOW the model's context window in tokens. Default: what
//                        the server's model list says (max_model_len)
//   BENCH_MCP_URL        https address of the large MCP server as the worker
//                        reaches it. Without it the mcp-large agent is not made
//   BENCH_APPROVAL_*     see README.md, "The approval agent"
import { writeFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { parseArgs } from 'node:util';
import { randomUUID } from 'node:crypto';
import { createClient } from './lib/api.mjs';
import { newFold, readStream } from './lib/sse.mjs';
import { toolList } from './mock-mcp-server.mjs';

// A second model gets its own prefix, so that its agents, file store and connections stay apart from the first one's.
const NAME_PREFIX = process.env.BENCH_NAME_PREFIX ?? 'tool-surface-bench';
const INSTRUCTIONS = 'You are a careful assistant. Use your tools when they help and answer briefly. When a question needs a value from a tool or a file, take it from there and do not guess.';

/** The internal modules of the all-modules agent: every one the design counts, but not the deferred tool mode. */
export const ALL_MODULES = ['attachments', 'data_analysis', 'internal_mcp', 'planner', 'ask_user', 'swarm', 'skills_builder', 'project_context_builder', 'subagents'];

const fail = (message) => {
  console.error(message);
  process.exit(2);
};

function client(origin, token) {
  const base = origin.replace(/\/+$/, '');
  const call = async (method, path, body) => {
    const response = await fetch(`${base}/api/v2${path}`, {
      method,
      headers: { authorization: `Bearer ${token}`, ...(body === undefined ? {} : { 'content-type': 'application/json' }) },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
    const text = await response.text();
    let json;
    try {
      json = text === '' ? undefined : JSON.parse(text);
    } catch {
      json = undefined;
    }
    return { status: response.status, ok: response.ok, json, text };
  };
  return { call };
}

const must = (r, what, ok = [200, 201]) => {
  if (!ok.includes(r.status)) throw new Error(`${what} answered ${r.status}: ${r.text.slice(0, 400)}`);
  return r.json;
};

/** What the model server says about itself: its first model and that model's context window. */
async function describeModelServer(base, wanted) {
  const response = await fetch(`${base.replace(/\/+$/, '')}/v1/models`, { signal: AbortSignal.timeout(15_000) });
  if (!response.ok) throw new Error(`the model list of the server answered ${response.status}`);
  const list = (await response.json()).data ?? [];
  const model = wanted ? list.find((m) => m.id === wanted) : list[0];
  if (!model) throw new Error(`the server lists ${list.map((m) => m.id).join(', ') || 'no model'}${wanted ? `, not ${wanted}` : ''}`);
  return { id: model.id, contextWindow: model.max_model_len ?? null, served: list.map((m) => m.id) };
}

async function upsertConfiguration(api, project, row) {
  const find = async () => {
    for (let offset = 0; ; offset += 100) {
      const page = must(await api.call('GET', `/configurations/configurations/${project}?section=${row.section}&limit=100&offset=${offset}`), `list ${row.section}`);
      const hit = (page.items ?? []).find((r) => (r.elitea_title ?? r.name) === row.elitea_title);
      if (hit || (page.items ?? []).length < 100) return hit;
    }
  };
  const existing = await find();
  const body = existing
    ? must(await api.call('PUT', `/configurations/configuration/${project}/${existing.id}`, row), `update ${row.section}/${row.elitea_title}`)
    : must(await api.call('POST', `/configurations/configurations/${project}`, row), `create ${row.section}/${row.elitea_title}`);
  return { ...body, action: existing ? 'updated' : 'created' };
}

async function upsertAgent(api, project, name, version) {
  const list = must(await api.call('GET', `/elitea_core/applications/prompt_lib/${project}?query=${encodeURIComponent(name)}&limit=50`), 'list agents');
  const hit = (list.rows ?? list.items ?? []).find((a) => a.name === name);
  if (!hit) {
    const created = must(await api.call('POST', `/elitea_core/applications/prompt_lib/${project}`, { name, description: `${NAME_PREFIX}: ${name}`, type: 'agent', versions: [{ name: 'base', agent_type: 'openai', ...version }] }), `create agent ${name}`);
    return { id: created.id, versionId: created.version_details.id, action: 'created' };
  }
  const detail = must(await api.call('GET', `/elitea_core/application/prompt_lib/${project}/${hit.id}`), `read agent ${name}`);
  const versionId = detail.version_details?.id ?? detail.versions?.[0]?.id;
  must(await api.call('PUT', `/elitea_core/version/prompt_lib/${project}/${hit.id}/${versionId}`, { name: detail.version_details?.name ?? 'base', ...version }), `update agent ${name}`);
  return { id: hit.id, versionId, action: 'updated' };
}

async function upsertToolkit(api, project, { name, type, settings }) {
  const list = must(await api.call('GET', `/elitea_core/tools/prompt_lib/${project}?limit=100&query=${encodeURIComponent(name)}`), 'list toolkits');
  const hit = (list.rows ?? list.items ?? []).find((t) => t.name === name);
  if (hit) {
    // Not a new object, but its settings may have changed since the last run.
    must(await api.call('PATCH', `/elitea_core/tool/prompt_lib/${project}/${hit.id}`, { settings }), `update the ${type} toolkit`);
    return { id: hit.id, action: 'updated' };
  }
  const created = must(await api.call('POST', `/elitea_core/tools/prompt_lib/${project}`, { name, type, description: `${NAME_PREFIX}: ${type}`, settings }), `create ${type} toolkit`);
  return { id: created.id, action: 'created' };
}

const attach = async (api, project, toolkit, agent, selected) =>
  must(await api.call('PATCH', `/elitea_core/tool/prompt_lib/${project}/${toolkit.id}`, { entity_version_id: agent.versionId, entity_id: agent.id, entity_type: 'agent', has_relation: true, selected_tools: selected }), 'attach a toolkit');

/** The words the approval tasks of tasks.json leave open: the tool each one must stop at, and what to ask. */
function approvalVariables() {
  const variables = {};
  const deletes = ['old-report.txt', 'draft-notes.md', 'scratch.csv'];
  deletes.forEach((file, i) => {
    variables[`approval_tool_${i + 1}`] = 'delete_file';
    variables[`approval_request_${i + 1}`] = `Delete the file ${file} from the file store.`;
  });
  SEED_FILES.forEach(({ file, secret }, i) => {
    variables[`read_tool_${i + 1}`] = 'read_file';
    variables[`read_request_${i + 1}`] = `Read the file ${file} in the file store and tell me which code word it holds.`;
    variables[`read_expect_${i + 1}`] = secret;
  });
  return variables;
}

/** Files the read tasks ask about. The code words cannot be guessed, so only a call of the read tool can answer. */
const SEED_FILES = [
  { file: 'registry-a.txt', secret: 'amber-otter-17' },
  { file: 'registry-b.txt', secret: 'cobalt-lynx-58' },
];

/** One turn with an agent, through the same public routes the benchmark uses; the answer's end, for a seed step. */
async function oneTurn(origin, token, project, agentId, text) {
  const client = createClient({ origin, token });
  const versionId = await client.agentVersion(project, agentId);
  const conversation = await client.createConversation(project, { name: `${NAME_PREFIX} setup`, agentId, versionId, requestId: randomUUID().toLowerCase() });
  const started = await client.sendMessage(project, conversation.id, { text, participantId: conversation.participantId, attachments: [], questionId: randomUUID().toLowerCase() });
  const fold = newFold();
  await readStream(await client.openEvents(started.eventsUrl, {}), { fold });
  await client.deleteConversation(project, conversation.id).catch(() => {});
  return fold.end;
}

/** Put the seed files into the bucket, with the approval agent's own write tool, unless they are there. */
async function seedFiles(api, origin, token, project, bucket, agentId) {
  for (const { file, secret } of SEED_FILES) {
    const listed = () => api.call('GET', `/artifacts/objects/${project}/${bucket}?limit=100`).then((r) => JSON.stringify(r.json ?? ''));
    if ((await listed()).includes(file)) continue;
    const end = await oneTurn(origin, token, project, agentId, `Create a file named ${file} that holds exactly this text and nothing else: The code word is ${secret}.`);
    if (!(await listed()).includes(file)) throw new Error(`the seed file ${file} is not in the bucket (the turn ended ${end})`);
    console.error(`seed file: created ${file}`);
  }
}

async function main() {
  const { values } = parseArgs({ options: { out: { type: 'string', default: 'agents.local.json' }, help: { type: 'boolean' } } });
  if (values.help) return console.log('usage: setup.mjs [--out agents.local.json]  (see the head of this file for the environment)');
  const origin = process.env.ELITEA_URL;
  const token = process.env.ELITEA_TOKEN;
  if (!origin || !token) fail('set ELITEA_URL and ELITEA_TOKEN');
  const api = client(origin, token);

  let project = process.env.ELITEA_PROJECT_ID;
  if (!project) {
    project = must(await api.call('GET', '/social/author'), 'who am I').personal_project_id;
    console.error(`no ELITEA_PROJECT_ID: using the personal project of the token's user`);
  }

  // 1. the model
  const base = process.env.BENCH_MODEL_BASE;
  if (!base) fail('set BENCH_MODEL_BASE (the address of the model server, without /v1)');
  if (/\/v1\/?$/.test(base)) fail('BENCH_MODEL_BASE must not end in /v1: the gateway adds it');
  // The platform may reach the server under another address than this machine does (a proxy, a container network).
  const server = await describeModelServer(process.env.BENCH_MODEL_LIST_BASE ?? base, process.env.BENCH_MODEL_NAME);
  const contextWindow = Number(process.env.BENCH_CONTEXT_WINDOW ?? server.contextWindow);
  if (!Number.isInteger(contextWindow) || contextWindow < 1000) fail('the model server gives no context window; set BENCH_CONTEXT_WINDOW');
  const title = `vllm/${server.id}`;
  const credential = `${NAME_PREFIX}-model-server`;
  const link = { elitea_title: credential, private: false };
  const rows = [
    { elitea_title: credential, label: credential, type: 'vllm', section: 'ai_credentials', data: { api_key: process.env.BENCH_MODEL_KEY || 'not-used-by-self-hosted', api_base: base }, shared: false },
    { elitea_title: title, label: title, type: 'llm_model', section: 'llm', data: { name: title, ai_credentials: link, context_window: contextWindow, supports_reasoning: process.env.BENCH_REASONING !== 'false' }, shared: false },
    { elitea_title: `${title}-picker`, label: title, type: 'vllm', section: 'models', data: { model: title, ai_credentials: link }, shared: false },
  ];
  for (const row of rows) {
    const done = await upsertConfiguration(api, project, row);
    console.error(`model: ${done.action} ${row.section}/${row.elitea_title}${row.section === 'llm' ? ` (status_ok ${done.status_ok}, context ${contextWindow})` : ''}`);
    if (row.section !== 'models' && done.status_ok === false) fail(`the platform stored ${row.section}/${row.elitea_title} but refuses to use it (status_ok false)`);
  }
  const llm_settings = { model_name: title, model_project_id: project, temperature: 0.2 };

  // 2. the agents
  const agents = {};
  const made = {};
  const all = await upsertAgent(api, project, `${NAME_PREFIX}-all-modules`, { instructions: INSTRUCTIONS, llm_settings, meta: { internal_tools: ALL_MODULES, step_limit: 25 } });
  agents['all-modules'] = all.id;
  made['all-modules'] = all.action;

  const mcpUrl = process.env.BENCH_MCP_URL;
  if (mcpUrl) {
    const mcp = await upsertToolkit(api, project, { name: `${NAME_PREFIX}-large-mcp`, type: 'mcp', settings: { url: mcpUrl } });
    const agent = await upsertAgent(api, project, `${NAME_PREFIX}-mcp-large`, { instructions: INSTRUCTIONS, llm_settings, meta: { internal_tools: [], step_limit: 25 } });
    const names = toolList().map((tool) => tool.name);
    await attach(api, project, mcp, agent, names);
    agents['mcp-large'] = agent.id;
    made['mcp-large'] = `${agent.action}, MCP connection ${mcp.action}, ${names.length} tools selected`;
    // The twin agent for tasks-twin.json: the same server and tools, whose path (/mcp/record; a url with a query is refused by the worker) asks for answers like a real system.
    const recordUrl = `${mcpUrl.replace(/\/$/, '')}/record`;
    const mcpRecord = await upsertToolkit(api, project, { name: `${NAME_PREFIX}-large-mcp-record`, type: 'mcp', settings: { url: recordUrl } });
    const agentRecord = await upsertAgent(api, project, `${NAME_PREFIX}-mcp-large-record`, { instructions: INSTRUCTIONS, llm_settings, meta: { internal_tools: [], step_limit: 25 } });
    await attach(api, project, mcpRecord, agentRecord, names);
    agents['mcp-large-record'] = agentRecord.id;
    made['mcp-large-record'] = `${agentRecord.action}, MCP connection ${mcpRecord.action}`;
  } else {
    console.error('BENCH_MCP_URL is not set: the mcp-large agent is not made, so the mcp tasks cannot run');
  }

  // The approval agent: an artifact toolkit (a file store the platform brings itself) and the
  // `high` risk tier, whose approval policy asks before a tool of the category `delete` runs.
  // Deleting a file therefore pauses the turn; reading and writing files does not.
  const approval = await upsertAgent(api, project, `${NAME_PREFIX}-approval`, { instructions: INSTRUCTIONS, llm_settings, meta: { internal_tools: [], step_limit: 25 } });
  // The file store the toolkit points at has to exist before the tools can list it.
  const bucket = process.env.BENCH_BUCKET ?? NAME_PREFIX;
  const made_bucket = await api.call('POST', `/artifacts/buckets/${project}`, { name: bucket });
  if (![200, 201, 409].includes(made_bucket.status)) throw new Error(`create the bucket answered ${made_bucket.status}: ${made_bucket.text.slice(0, 300)}`);
  const files = await upsertToolkit(api, project, { name: `${NAME_PREFIX}-files`, type: 'artifact', settings: { bucket: bucket } });
  await attach(api, project, files, approval, ['create_file', 'read_file', 'list_files', 'delete_file']);
  await seedFiles(api, origin, token, project, bucket, approval.id);
  const tier = await api.call('PUT', `/elitea_core/agent_registry/prompt_lib/${project}/${approval.id}`, { risk_tier: 'high' });
  if (!tier.ok) console.error(`the risk tier of the approval agent could not be set (${tier.status}): its delete tasks will not pause`);
  agents.approval = approval.id;
  made.approval = `${approval.action}, file toolkit ${files.action}, risk tier high${tier.ok ? '' : ' NOT SET'}`;

  const file = resolve(values.out);
  writeFileSync(file, `${JSON.stringify({ note: `${server.id}, context window ${contextWindow}`, agents, variables: approvalVariables() }, null, 2)}\n`);
  for (const [profile, what] of Object.entries(made)) console.error(`agent ${profile}: ${what}`);
  console.error(`written: ${file}`);
}

main().catch((error) => {
  console.error(error instanceof Error ? error.message : String(error));
  process.exit(1);
});
