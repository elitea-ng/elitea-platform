// A fake of the platform's public API for the tests of the benchmark: the
// routes the benchmark calls, with a script that says how each prompt is
// answered. It checks the bearer token on every request and keeps a log of
// what it was asked, so a test can see what the benchmark did.
import { randomUUID } from 'node:crypto';
import { createServer } from 'node:http';

export const TOKEN = 'fake-token-for-tests';

/** The default script: the prompt is the answer's text, with nothing special about it. */
const plain = (prompt) => ({ text: `answer to: ${prompt}` });

export function createFakePlatform({ behave = plain, delayMs = 0 } = {}) {
  const log = [];
  const conversations = new Map();
  const executions = new Map();
  let inFlight = 0;
  let peak = 0;

  const send = (res, status, body) => {
    res.writeHead(status, { 'content-type': 'application/json' });
    res.end(body === undefined ? '' : JSON.stringify(body));
  };
  const readBody = (req) => new Promise((resolve) => {
    const chunks = [];
    req.on('data', (c) => chunks.push(c));
    req.on('end', () => resolve(Buffer.concat(chunks).toString('utf8')));
  });
  const frame = (event, data, id) => `id: ${id}\nevent: ${event}\ndata: ${JSON.stringify(data)}\n\n`;

  async function events(res, execution, behaviour) {
    res.writeHead(200, { 'content-type': 'text/event-stream' });
    if (behaviour.mode === 'hang') {
      res.write(': heartbeat\n\n');
      return;
    }
    if (delayMs > 0) await new Promise((r) => setTimeout(r, delayMs));
    const half = Math.ceil(behaviour.text.length / 2);
    for (const [i, piece] of [behaviour.text.slice(0, half), behaviour.text.slice(half)].entries()) {
      await new Promise((r) => setTimeout(r, 10));
      res.write(frame('execution.node_event', { type: 'agent_llm_chunk', content: piece }, i + 1));
    }
    if (behaviour.mode === 'close') {
      execution.settled = true;
      res.end();
      return;
    }
    if (behaviour.pause) {
      res.write(frame('execution.node_event', { type: 'agent_hitl_interrupt', response_metadata: { hitl_interrupts: behaviour.pause.map((tool_name) => ({ interrupt_id: randomUUID(), tool_name })) } }, 3));
    } else if (behaviour.mode === 'fail') {
      res.write(frame('execution.failed', { code: 'MODEL_ERROR', safe_message: 'the model failed' }, 3));
    } else {
      res.write(frame('execution.node_event', { type: 'agent_response', content: behaviour.text, response_metadata: { finish_reason: 'stop' } }, 3));
    }
    execution.settled = true;
    res.end();
  }

  const server = createServer(async (req, res) => {
    const url = new URL(req.url, 'http://fake');
    const path = url.pathname.replace(/^\/api\/v2/, '');
    log.push({ method: req.method, path });
    if (req.headers.authorization !== `Bearer ${TOKEN}`) return send(res, 401, { error: 'unauthenticated' });
    let m;
    if (req.method === 'POST' && (m = /^\/elitea_core\/conversations\/prompt_lib\/([^/]+)$/.exec(path))) {
      const body = JSON.parse(await readBody(req));
      const id = randomUUID();
      const participants = body.participants.map((p) => ({ id: randomUUID(), entity_name: p.entity_name, entity_meta: p.entity_meta }));
      conversations.set(id, { id, participants, messages: [], deleted: false });
      inFlight++;
      peak = Math.max(peak, inFlight);
      return send(res, 201, { id, project_id: m[1], name: body.name, participants });
    }
    if (req.method === 'GET' && (m = /^\/elitea_core\/application\/prompt_lib\/[^/]+\/([^/]+)$/.exec(path))) {
      return send(res, 200, { id: m[1], version_details: { id: `00000000-0000-4000-8000-${m[1].slice(-12)}` } });
    }
    if (req.method === 'POST' && (m = /^\/elitea_core\/attachments\/prompt_lib\/[^/]+\/([^/]+)$/.exec(path))) {
      await readBody(req);
      return send(res, 201, [{ filepath: `/bucket/${m[1]}/file.csv`, file_size: 1 }]);
    }
    if (req.method === 'POST' && (m = /^\/elitea_core\/messages\/prompt_lib\/([^/]+)\/([^/]+)$/.exec(path))) {
      const body = JSON.parse(await readBody(req));
      const conversation = conversations.get(m[2]);
      if (!conversation) return send(res, 404, { error: 'not_found' });
      const prompt = body.payload.user_input;
      const behaviour = { ...plain(prompt), ...behave(prompt, body) };
      const executionId = randomUUID();
      const messageId = randomUUID();
      executions.set(executionId, { id: executionId, messageId, conversation, behaviour, settled: false, attachments: body.payload.attachments ?? [] });
      conversation.messages.push(messageId);
      return send(res, 200, { task_id: executionId, execution_id: executionId, command_id: randomUUID(), response_message_id: messageId, events_url: `/api/v2/executions/${m[1]}/${executionId}/events`, created: true });
    }
    if (req.method === 'GET' && (m = /^\/executions\/[^/]+\/([^/]+)\/events$/.exec(path))) {
      const execution = executions.get(m[1]);
      return execution ? events(res, execution, execution.behaviour) : send(res, 404, {});
    }
    if (req.method === 'GET' && (m = /^\/elitea_core\/messages\/prompt_lib\/[^/]+\/([^/]+)$/.exec(path))) {
      const items = [...executions.values()].filter((e) => e.conversation.id === m[1]).map((e) => ({
        id: e.messageId,
        content: e.behaviour.text,
        is_streaming: !e.settled,
        metadata: e.behaviour.pause ? { hitl_interrupts: e.behaviour.pause.map((tool_name) => ({ interrupt_id: 'x', tool_name })) } : { is_error: e.behaviour.mode === 'fail' },
      }));
      return send(res, 200, { items });
    }
    if (req.method === 'GET' && (m = /^\/elitea_core\/analytics_execution\/prompt_lib\/[^/]+\/([^/]+)$/.exec(path))) {
      const execution = executions.get(m[1]);
      if (!execution) return send(res, 404, {});
      const usage = execution.behaviour.usage ?? { llm_calls: 2, prompt_tokens: 1000, completion_tokens: 50, cache_read_tokens: 400, avg_duration_ms: 120 };
      if (usage === 'unavailable') return send(res, 200, { execution_id: m[1], available: false, unavailable_reason: 'log_pruned' });
      if (usage === 'forbidden') return send(res, 403, { error: 'forbidden' });
      return send(res, 200, { execution_id: m[1], available: true, totals: usage });
    }
    if (req.method === 'GET' && (m = /^\/elitea_core\/run_steps\/prompt_lib\/[^/]+\/([^/]+)$/.exec(path))) {
      const execution = executions.get(m[1]);
      if (execution?.behaviour.steps === 'forbidden') return send(res, 403, { error: 'forbidden' });
      const tools = execution?.behaviour.tools ?? [];
      const usage = execution?.behaviour.usage;
      const modelCalls = typeof usage === 'object' && usage !== null ? usage.llm_calls : 2;
      const steps = [
        ...Array.from({ length: Math.max(modelCalls, 1) }, (_, i) => ({ seq: i + 1, kind: 'model_call', name: 'model', summary: {} })),
        ...tools.map((t, i) => ({ seq: modelCalls + i + 1, kind: 'tool_call', name: t.name, summary: t.error ? { error: 'bad arguments' } : {} })),
      ];
      return send(res, 200, { run: {}, steps, next_after_seq: null });
    }
    if (req.method === 'DELETE' && (m = /^\/elitea_core\/task\/prompt_lib\/[^/]+\/([^/]+)$/.exec(path))) {
      return send(res, 204);
    }
    if (req.method === 'DELETE' && (m = /^\/elitea_core\/conversation\/prompt_lib\/[^/]+\/([^/]+)$/.exec(path))) {
      const conversation = conversations.get(m[1]);
      if (conversation && !conversation.deleted) {
        conversation.deleted = true;
        inFlight--;
      }
      return send(res, 204);
    }
    return send(res, 404, { error: 'no such route' });
  });

  return {
    log,
    conversations,
    get peakConversations() {
      return peak;
    },
    start: () => new Promise((resolve) => server.listen(0, '127.0.0.1', () => resolve(`http://127.0.0.1:${server.address().port}`))),
    stop: () =>
      new Promise((resolve) => {
        server.closeAllConnections();
        server.close(resolve);
      }),
  };
}
