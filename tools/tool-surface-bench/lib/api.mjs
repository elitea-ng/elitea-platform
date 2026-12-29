// The public API of an Elitea deployment, as far as the benchmark needs it:
// one conversation per task, a message per turn, the answer and what the
// platform recorded for the run. Every path is a route of the published
// contract (services/elitea-main/api/openapi/v2.yaml). The token comes from
// the caller and is only ever sent as a bearer header; no message, log line or
// result file holds it.

export class ApiError extends Error {
  constructor(status, message) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
  }
}

const RETRY_STATUSES = new Set([429, 502, 503, 504]);

const sleep = (ms, signal) =>
  new Promise((resolve) => {
    const timer = setTimeout(resolve, ms);
    signal?.addEventListener(
      'abort',
      () => {
        clearTimeout(timer);
        resolve();
      },
      { once: true },
    );
  });

/** A short, safe description of a refused request. */
async function refusal(response) {
  let detail = '';
  try {
    const body = JSON.parse((await response.text()).slice(0, 4000));
    detail = [body?.error, body?.message ?? body?.error_description].filter((v) => typeof v === 'string').join(': ');
  } catch {
    detail = '';
  }
  return new ApiError(response.status, `${response.status} ${detail}`.trim());
}

export function createClient({ origin, token, fetchImpl = globalThis.fetch, retryMs = 500, tries = 3 }) {
  const url = new URL(origin);
  if (url.protocol !== 'https:' && url.protocol !== 'http:') throw new Error('the origin must be an http or https address');
  if (typeof token !== 'string' || token === '') throw new Error('no token');
  const base = `${url.origin}/api/v2`;

  /** One request. `repeat` marks a request the server recognises when it is sent again. */
  async function call(method, path, { query, body, form, signal, repeat = method === 'GET', accept = 'application/json', allow = [] } = {}) {
    const target = new URL(`${base}${path}`);
    for (const [key, value] of Object.entries(query ?? {})) if (value !== undefined && value !== '') target.searchParams.set(key, String(value));
    const headers = { authorization: `Bearer ${token}`, accept };
    let payload;
    if (body !== undefined) {
      headers['content-type'] = 'application/json';
      payload = JSON.stringify(body);
    } else if (form !== undefined) {
      payload = form;
    }
    for (let attempt = 1; ; attempt++) {
      let response;
      try {
        response = await fetchImpl(target, { method, headers, body: payload, signal });
      } catch (error) {
        if (signal?.aborted || !repeat || attempt >= tries) throw error;
        await sleep(retryMs * attempt, signal);
        continue;
      }
      if (response.ok || allow.includes(response.status)) return response;
      if (repeat && RETRY_STATUSES.has(response.status) && attempt < tries) {
        const after = Number(response.headers.get('retry-after'));
        await sleep(Number.isFinite(after) && after > 0 ? Math.min(after * 1000, 5000) : retryMs * attempt, signal);
        continue;
      }
      throw await refusal(response);
    }
  }
  const json = async (method, path, options) => (await call(method, path, options)).json();

  return {
    base,

    /** The id of the version of an agent that a conversation should run: the one the agent page shows. */
    async agentVersion(projectId, agentId, signal) {
      const agent = await json('GET', `/elitea_core/application/prompt_lib/${projectId}/${agentId}`, { signal });
      const id = agent.version_details?.id ?? agent.versions?.[0]?.id;
      if (typeof id !== 'string') throw new ApiError(500, `the agent ${agentId} has no version to run`);
      return id;
    },

    async createConversation(projectId, { name, agentId, versionId, requestId, signal }) {
      const created = await json('POST', `/elitea_core/conversations/prompt_lib/${projectId}`, {
        signal,
        repeat: true,
        body: {
          name: name.slice(0, 128),
          is_private: true,
          client_request_id: requestId,
          participants: [{ entity_name: 'application', entity_meta: { id: agentId, project_id: projectId }, ...(versionId === undefined ? {} : { entity_settings: { version_id: versionId } }) }],
        },
      });
      const participant = (created.participants ?? []).find((p) => p.entity_name === 'application' && p.entity_meta?.id === agentId);
      if (!created.id || !participant?.id) throw new ApiError(500, 'the new conversation does not hold the agent');
      return { id: created.id, participantId: participant.id };
    },

    async uploadFile(projectId, conversationId, { name, bytes, signal }) {
      const form = new FormData();
      form.set('file', new Blob([bytes]), name);
      form.set('file_name', name);
      const stored = await json('POST', `/elitea_core/attachments/prompt_lib/${projectId}/${conversationId}`, { form, signal });
      const filepath = Array.isArray(stored) ? stored[0]?.filepath : undefined;
      if (typeof filepath !== 'string') throw new ApiError(500, `the upload of ${name} returned no file path`);
      return filepath;
    },

    async sendMessage(projectId, conversationId, { text, participantId, attachments, questionId, signal }) {
      const started = await json('POST', `/elitea_core/messages/prompt_lib/${projectId}/${conversationId}`, {
        signal,
        repeat: true,
        query: { execution_contract: 'agent.execute.application.v1' },
        body: {
          payload: { user_input: text, ...(attachments.length > 0 ? { attachments: attachments.map((filepath) => ({ filepath })) } : {}) },
          participant_id: participantId,
          question_id: questionId,
        },
      });
      if (!started.execution_id || !started.response_message_id || !started.events_url) throw new ApiError(500, 'the server started no turn');
      return { executionId: started.execution_id, messageId: started.response_message_id, eventsUrl: started.events_url };
    },

    /** The event stream of a turn. `eventsUrl` is the server's own same-origin path. */
    async openEvents(eventsUrl, { cursor, signal }) {
      const target = new URL(eventsUrl, url.origin);
      if (target.origin !== url.origin) throw new ApiError(500, 'the events address is not on the deployment');
      const headers = { authorization: `Bearer ${token}`, accept: 'text/event-stream', ...(cursor ? { 'last-event-id': cursor } : {}) };
      const response = await fetchImpl(target, { headers, signal });
      if (!response.ok) throw await refusal(response);
      return response;
    },

    /** The state of one answer in the transcript: running, answered, failed, paused or missing. */
    async readAnswer(projectId, conversationId, messageId, signal) {
      for (let page = 0; page < 4; page++) {
        const listing = await json('GET', `/elitea_core/messages/prompt_lib/${projectId}/${conversationId}`, { query: { limit: 50, offset: page * 50 }, signal });
        const items = Array.isArray(listing?.items) ? listing.items : [];
        const row = items.find((item) => item?.id === messageId);
        if (row) {
          const metadata = row.metadata ?? {};
          const text = typeof row.content === 'string' ? row.content : '';
          if (row.is_streaming === true) return { state: 'running', text };
          const interrupts = Array.isArray(metadata.hitl_interrupts) ? metadata.hitl_interrupts : [];
          if (interrupts.length > 0) return { state: 'paused', text, pauseTools: interrupts.map((i) => i?.tool_name).filter((n) => typeof n === 'string') };
          if (typeof metadata.is_error !== 'boolean') return { state: 'running', text };
          return { state: metadata.is_error ? 'failed' : 'answered', text };
        }
        if (items.length < 50) break;
      }
      return { state: 'missing', text: '' };
    },

    /** What the platform recorded for an execution: tokens, cached tokens, model calls. */
    executionAnalytics: (projectId, executionId, signal) => json('GET', `/elitea_core/analytics_execution/prompt_lib/${projectId}/${encodeURIComponent(executionId)}`, { signal }),

    /** The step records of a run (needs the permission to read run evidence). */
    async runSteps(projectId, executionId, signal) {
      const steps = [];
      let after;
      for (let page = 0; page < 20; page++) {
        const body = await json('GET', `/elitea_core/run_steps/prompt_lib/${projectId}/${encodeURIComponent(executionId)}`, { query: { limit: 1000, after_seq: after }, signal });
        steps.push(...(body.steps ?? []));
        if (body.next_after_seq === null || body.next_after_seq === undefined) break;
        after = body.next_after_seq;
      }
      return steps;
    },

    async cancel(projectId, messageId) {
      await call('DELETE', `/elitea_core/task/prompt_lib/${projectId}/${messageId}`, { allow: [409] });
    },

    async deleteConversation(projectId, conversationId) {
      await call('DELETE', `/elitea_core/conversation/prompt_lib/${projectId}/${conversationId}`, { allow: [404] });
    },
  };
}
