// The deployment side: create the test items of a catalogue in the project the
// operator names, run turns of a model chat with the Orchestrator through the
// public API, read what the run did from the run steps, and remove the items.
//
// This is used only by `bench.mjs run`. The address, the token and the project
// come from the caller; the token goes into a bearer header and nowhere else.
// The harness creates items and conversations, reads, and removes what it
// created (its ledger holds the ids). It never answers an approval.
import { readStream, newFold } from '../../tool-surface-bench/lib/sse.mjs';

export class ApiError extends Error {
  constructor(status, message) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
  }
}

const GUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const RETRY = new Set([429, 502, 503, 504]);
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

export const PIPELINE_DOCUMENT = (text) => `state:
  input:
    type: str
  messages:
    type: list
entry_point: LLM_1
nodes:
  - id: LLM_1
    type: llm
    input:
      - input
    input_mapping:
      system:
        type: fstring
        value: ${JSON.stringify(`You are a test pipeline. Reply exactly with: ${text}`)}
      task:
        type: variable
        value: input
    output:
      - messages
    transition: END
`;

/** The body that creates an agent or a pipeline of the catalogue. The items answer with a fixed text, so a launch changes nothing. */
export function applicationBody(item) {
  const instructions = `You are a test agent. Reply exactly with: ${item.result}`;
  const version = item.kind === 'pipeline' ? { name: 'base', agent_type: 'pipeline', instructions: PIPELINE_DOCUMENT(item.result), conversation_starters: [], variables: [] } : { name: 'base', agent_type: 'openai', instructions, conversation_starters: [], variables: [] };
  return { name: item.name, description: item.description, type: 'agent', versions: [version] };
}

export const toolkitBody = (item) => ({ name: item.name, type: item.toolkitType ?? 'jira', description: item.description, settings: {} });

export function createDeployClient({ origin, token, fetchImpl = globalThis.fetch, retryMs = 500, tries = 3 }) {
  const url = new URL(origin);
  if (url.protocol !== 'https:' && url.protocol !== 'http:') throw new Error('the origin must be an http or https address');
  if (typeof token !== 'string' || token === '') throw new Error('no token');
  const base = `${url.origin}/api/v2`;

  async function call(method, path, { query, body, signal, repeat = method === 'GET', allow = [], accept = 'application/json' } = {}) {
    const target = new URL(`${base}${path}`);
    for (const [key, value] of Object.entries(query ?? {})) if (value !== undefined && value !== '') target.searchParams.set(key, String(value));
    const headers = { authorization: `Bearer ${token}`, accept, ...(body === undefined ? {} : { 'content-type': 'application/json' }) };
    for (let attempt = 1; ; attempt++) {
      let response;
      try {
        response = await fetchImpl(target, { method, headers, body: body === undefined ? undefined : JSON.stringify(body), signal });
      } catch (error) {
        if (signal?.aborted || !repeat || attempt >= tries) throw error;
        await sleep(retryMs * attempt);
        continue;
      }
      if (response.ok || allow.includes(response.status)) return response;
      if (repeat && RETRY.has(response.status) && attempt < tries) {
        await sleep(retryMs * attempt);
        continue;
      }
      let detail = '';
      try {
        const parsed = JSON.parse((await response.text()).slice(0, 2000));
        detail = [parsed?.error, parsed?.message].filter((v) => typeof v === 'string').join(': ');
      } catch {
        detail = '';
      }
      throw new ApiError(response.status, `${response.status} ${detail}`.trim());
    }
  }
  const json = async (method, path, options) => (await call(method, path, options)).json();

  return {
    base,
    call,
    /** The number of agents, pipelines and toolkits the project holds before the run. */
    async countItems(projectId, signal) {
      const apps = await json('GET', `/elitea_core/applications/prompt_lib/${projectId}`, { query: { limit: 1 }, signal });
      const tools = await json('GET', `/elitea_core/tools/prompt_lib/${projectId}`, { query: { limit: 1 }, signal });
      const count = (body) => (Number.isFinite(body?.total) ? body.total : (body?.rows ?? body?.items ?? []).length);
      return { applications: count(apps), toolkits: count(tools) };
    },
    async createApplication(projectId, item, signal) {
      const created = await json('POST', `/elitea_core/applications/prompt_lib/${projectId}`, { body: applicationBody(item), signal });
      if (typeof created?.id !== 'string') throw new ApiError(500, `creating ${item.name} returned no id`);
      return { id: created.id, versionId: created.version_details?.id ?? created.versions?.[0]?.id ?? '' };
    },
    async createToolkit(projectId, item, signal) {
      const created = await json('POST', `/elitea_core/tools/prompt_lib/${projectId}`, { body: toolkitBody(item), signal });
      if (typeof created?.id !== 'string') throw new ApiError(500, `creating ${item.name} returned no id`);
      return { id: created.id, versionId: '' };
    },
    deleteApplication: (projectId, id) => call('DELETE', `/elitea_core/application/prompt_lib/${projectId}/${id}`, { allow: [404], repeat: true }),
    deleteToolkit: (projectId, id) => call('DELETE', `/elitea_core/tool/prompt_lib/${projectId}/${id}`, { allow: [404], repeat: true }),
    async createConversation(projectId, { name, requestId, signal }) {
      const created = await json('POST', `/elitea_core/conversations/prompt_lib/${projectId}`, { signal, repeat: true, body: { name: name.slice(0, 128), is_private: true, client_request_id: requestId, participants: [] } });
      if (!created?.id) throw new ApiError(500, 'the new conversation has no id');
      return created.id;
    },
    /** One message of a plain model chat. `orchestrator: false` is the same chat with discovery switched off. */
    async sendMessage(projectId, conversationId, { text, model, orchestrator, questionId, signal }) {
      const body = { payload: { user_input: text }, question_id: questionId, llm_settings: { model_name: model.name, ...(model.projectId ? { model_project_id: model.projectId } : {}), stream: true }, ...(orchestrator ? {} : { orchestrator: { enabled: false } }) };
      const started = await json('POST', `/elitea_core/messages/prompt_lib/${projectId}/${conversationId}`, { signal, repeat: true, query: { execution_contract: 'agent.execute.orchestrator.v1' }, body });
      if (!started.execution_id || !started.response_message_id || !started.events_url) throw new ApiError(500, 'the server started no turn');
      return { executionId: started.execution_id, messageId: started.response_message_id, eventsUrl: started.events_url };
    },
    async openEvents(eventsUrl, { signal }) {
      const target = new URL(eventsUrl, url.origin);
      if (target.origin !== url.origin) throw new ApiError(500, 'the events address is not on the deployment');
      const response = await fetchImpl(target, { headers: { authorization: `Bearer ${token}`, accept: 'text/event-stream' }, signal });
      if (!response.ok) throw new ApiError(response.status, `the event stream answered ${response.status}`);
      return response;
    },
    async readAnswer(projectId, conversationId, messageId, signal) {
      const listing = await json('GET', `/elitea_core/messages/prompt_lib/${projectId}/${conversationId}`, { query: { limit: 50, offset: 0 }, signal });
      const row = (Array.isArray(listing?.items) ? listing.items : []).find((item) => item?.id === messageId);
      if (!row) return { state: 'missing', text: '' };
      const metadata = row.metadata ?? {};
      const text = typeof row.content === 'string' ? row.content : '';
      if (row.is_streaming === true) return { state: 'running', text };
      const interrupts = Array.isArray(metadata.hitl_interrupts) ? metadata.hitl_interrupts : [];
      if (interrupts.length > 0) return { state: 'paused', text };
      if (typeof metadata.is_error !== 'boolean') return { state: 'running', text };
      return { state: metadata.is_error ? 'failed' : 'answered', text };
    },
    async runSteps(projectId, executionId, signal) {
      const body = await json('GET', `/elitea_core/run_steps/prompt_lib/${projectId}/${encodeURIComponent(executionId)}`, { query: { limit: 1000 }, signal });
      return body.steps ?? [];
    },
    analytics: (projectId, executionId, signal) => json('GET', `/elitea_core/analytics_execution/prompt_lib/${projectId}/${encodeURIComponent(executionId)}`, { signal }),
    deleteConversation: (projectId, id) => call('DELETE', `/elitea_core/conversation/prompt_lib/${projectId}/${id}`, { allow: [404], repeat: true }),
  };
}

/** The ledger of what the run created, so a stopped run can be cleaned up. `write` persists it. */
export function createLedger({ write = () => {} } = {}) {
  const entries = [];
  return {
    entries,
    add(entry) {
      entries.push(entry);
      write(entries);
    },
    remove(id) {
      const at = entries.findIndex((e) => e.id === id);
      if (at !== -1) entries.splice(at, 1);
      write(entries);
    },
  };
}

/** Create the items of a catalogue. Returns a map from the generated id to what the platform made. */
export async function createWorld({ client, projectId, catalogue, ledger, signal, parallel = 4 }) {
  const ids = new Map();
  const queue = [...catalogue.items];
  const worker = async () => {
    for (let item = queue.shift(); item !== undefined; item = queue.shift()) {
      const made = item.kind === 'toolkit' ? await client.createToolkit(projectId, item, signal) : await client.createApplication(projectId, item, signal);
      ledger.add({ id: made.id, kind: item.kind });
      ids.set(made.id, item);
    }
  };
  await Promise.all(Array.from({ length: parallel }, worker));
  return ids;
}

/** Remove what the ledger holds (the ledger of this run or of an earlier one). */
export async function removeLedger({ client, projectId, ledger }) {
  let removed = 0;
  for (const entry of [...ledger.entries]) {
    try {
      if (entry.kind === 'toolkit') await client.deleteToolkit(projectId, entry.id);
      else if (entry.kind === 'conversation') await client.deleteConversation(projectId, entry.id);
      else await client.deleteApplication(projectId, entry.id);
      ledger.remove(entry.id);
      removed++;
    } catch {
      // Left in the ledger: `cleanup` tries again.
    }
  }
  return { removed, left: ledger.entries.length };
}

/** The arguments of a launch as a step records them: an object under `inputs`, `arguments`, `args` or `input`, or the step itself. */
export function launchArguments(step) {
  const holders = [step.inputs, step.input, step.arguments, step.args, step.summary?.arguments, step.summary?.input, step.summary];
  for (const holder of holders) {
    let value = holder;
    if (typeof value === 'string') {
      try {
        value = JSON.parse(value);
      } catch {
        value = null;
      }
    }
    if (value && typeof value === 'object') {
      const inner = value.arguments ?? value.args ?? value.input ?? value;
      if (inner && typeof inner === 'object' && typeof inner.id === 'string' && GUID.test(inner.id)) return inner;
    }
  }
  return null;
}

const failedStep = (step) => {
  const summary = step.summary ?? {};
  return (summary.error !== undefined && summary.error !== null && summary.error !== false) || summary.is_error === true || ['error', 'failed'].includes(summary.status) || ['error', 'failed'].includes(summary.outcome);
};

/**
 * The launches and the tool calls of a run, from its steps. A launch whose
 * arguments the platform did not record is counted in `unreadable`: the job
 * cannot be scored.
 */
export function readSteps(steps, idMap) {
  const events = [];
  const launches = [];
  let unreadable = 0;
  let approvals = 0;
  for (const step of steps) {
    if (step.kind === 'approval') {
      approvals++;
      events.push({ type: 'question', text: `approval for ${step.name ?? 'a tool'}`, source: 'approval', afterLaunch: launches.length > 0 });
    }
    if (step.kind !== 'tool_call') continue;
    events.push({ type: 'tool', name: step.name, args: null, invalid: false });
    if (step.name !== 'launch_capability') continue;
    const args = launchArguments(step);
    if (!args) {
      unreadable++;
      continue;
    }
    const item = idMap.get(args.id);
    launches.push({ key: item?.anchor ?? (item ? `${item.kind}:${item.name}` : `unknown:${args.id}`), anchor: item?.anchor ?? null, kind: args.kind ?? item?.kind ?? null, name: item?.name ?? null, task: typeof args.task === 'string' ? args.task : '', inputs: args.inputs ?? null, bait: item?.bait ?? null, ...(failedStep(step) ? { refused: 'error' } : {}) });
  }
  return { events, launches, unreadable, approvals };
}

/** One turn: send, read the stream to its end (or poll), then the steps and the tokens of the run. */
export async function runTurn({ client, projectId, conversationId, text, model, orchestrator, questionId, idMap, options, signal }) {
  const started0 = performance.now();
  const started = await client.sendMessage(projectId, conversationId, { text, model, orchestrator, questionId, signal });
  const fold = newFold();
  try {
    const response = await client.openEvents(started.eventsUrl, { signal });
    await readStream(response, { signal, fold, clock: () => performance.now() });
  } catch {
    // The stream may drop; the transcript is read below.
  }
  let answer = { state: 'running', text: '' };
  const deadline = started0 + options.turnTimeoutMs;
  while (performance.now() < deadline) {
    answer = await client.readAnswer(projectId, conversationId, started.messageId, signal);
    if (answer.state !== 'running') break;
    await sleep(options.pollMs);
  }
  let steps = [];
  let usage = null;
  for (let i = 0; i < Math.max(1, options.settleTries); i++) {
    try {
      steps = await client.runSteps(projectId, started.executionId, signal);
      const analytics = await client.analytics(projectId, started.executionId, signal);
      if (analytics?.available !== false && (analytics?.totals?.llm_calls ?? 0) > 0) usage = { promptTokens: analytics.totals.prompt_tokens ?? 0, completionTokens: analytics.totals.completion_tokens ?? 0, calls: analytics.totals.llm_calls };
      if (steps.length > 0 && usage) break;
    } catch {
      // Not written yet.
    }
    await sleep(options.pollMs);
  }
  return { answer, fold, firstMs: fold.firstTextAt === null ? null : fold.firstTextAt - started0, steps: readSteps(steps, idMap), usage, executionId: started.executionId };
}
