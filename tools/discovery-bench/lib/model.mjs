// An OpenAI-compatible chat endpoint: the address, the model name and the key
// come from the caller (the environment), and are never written to a file or a
// log. Also the parsers of what such a server answers: tool calls in the
// standard field or, for a server that leaves them in the text, as a tagged
// JSON block; and the reasoning text, which is not an answer.

// Room for the reasoning of a model that thinks before it answers.
const MAX_ANSWER_TOKENS = 4096;

const RETRY = new Set([408, 429, 500, 502, 503, 504]);

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

/** The base address with /v1 at its end, whichever of the two forms the operator gave. */
export function chatBase(address) {
  const url = new URL(address);
  if (url.protocol !== 'http:' && url.protocol !== 'https:') throw new Error('the model address must be an http or https address');
  const path = url.pathname.replace(/\/+$/, '');
  return `${url.origin}${/\/v1$/.test(path) ? path : `${path}/v1`}`;
}

/** Remove reasoning blocks (<think>…</think>, or an unclosed one) from a text. */
export function stripReasoning(text) {
  return text.replace(/<think>[\s\S]*?<\/think>/gi, '').replace(/<think>[\s\S]*$/i, '').trim();
}

/** The arguments of a tool call as an object, or an error text when they are not one. */
export function parseArguments(raw) {
  if (raw !== null && typeof raw === 'object' && !Array.isArray(raw)) return { value: raw };
  if (typeof raw !== 'string') return { error: 'the arguments are not a JSON object' };
  const text = raw.trim() === '' ? '{}' : raw.trim();
  try {
    const value = JSON.parse(text);
    if (value !== null && typeof value === 'object' && !Array.isArray(value)) return { value };
    return { error: 'the arguments are not a JSON object' };
  } catch (error) {
    return { error: `the arguments are not valid JSON (${error.message})` };
  }
}

const TAGGED = /<tool_call>\s*([\s\S]*?)\s*<\/tool_call>/gi;

/** Tool calls from the message of a completion: the standard field, else tagged blocks in the text. */
export function toolCallsOf(message) {
  const standard = Array.isArray(message?.tool_calls) ? message.tool_calls : [];
  if (standard.length > 0) {
    return standard.map((call, i) => ({ id: typeof call.id === 'string' && call.id !== '' ? call.id : `call_${i}`, name: String(call.function?.name ?? ''), raw: call.function?.arguments ?? '{}' }));
  }
  const text = typeof message?.content === 'string' ? message.content : '';
  const calls = [];
  for (const match of text.matchAll(TAGGED)) {
    try {
      const body = JSON.parse(match[1]);
      if (typeof body?.name === 'string') calls.push({ id: `tagged_${calls.length}`, name: body.name, raw: body.arguments ?? {} });
    } catch {
      // A block that is not JSON is not a call.
    }
  }
  return calls;
}

/** The text of a message without reasoning and without tagged tool blocks. */
export const textOf = (message) => stripReasoning(typeof message?.content === 'string' ? message.content : '').replace(TAGGED, '').trim();

/**
 * A function `chat({ messages, tools, seed, maxTokens })` that answers
 * { message, usage, finish, ms }. `extraBody` is merged into every request (a
 * server-specific switch, for example). `fetchImpl` is for tests.
 */
export function createChat({ address, model, key, temperature = 0.6, extraBody = {}, timeoutMs = 180_000, tries = 3, retryMs = 1000, fetchImpl = globalThis.fetch }) {
  const url = `${chatBase(address)}/chat/completions`;
  if (typeof model !== 'string' || model === '') throw new Error('no model name');
  return async function chat({ messages, tools = [], seed, maxTokens = MAX_ANSWER_TOKENS }) {
    const body = { model, messages, temperature, max_tokens: maxTokens, stream: false, ...(tools.length > 0 ? { tools, tool_choice: 'auto' } : {}), ...(seed === undefined ? {} : { seed }), ...extraBody };
    const headers = { 'content-type': 'application/json', ...(key ? { authorization: `Bearer ${key}` } : {}) };
    for (let attempt = 1; ; attempt++) {
      const started = performance.now();
      let response;
      try {
        response = await fetchImpl(url, { method: 'POST', headers, body: JSON.stringify(body), signal: AbortSignal.timeout(timeoutMs) });
      } catch (error) {
        if (attempt >= tries) throw new Error(`the model request failed (${error.name === 'TimeoutError' ? 'timeout' : (error.cause?.code ?? error.cause?.message ?? error.message)})`);
        await sleep(retryMs * attempt);
        continue;
      }
      if (!response.ok) {
        if (RETRY.has(response.status) && attempt < tries) {
          await sleep(retryMs * attempt);
          continue;
        }
        throw new Error(`the model server answered ${response.status}`);
      }
      const json = await response.json();
      const choice = json.choices?.[0];
      if (!choice?.message) throw new Error('the model server answered no message');
      return { message: choice.message, finish: choice.finish_reason ?? null, usage: json.usage ?? null, ms: performance.now() - started };
    }
  };
}

/** One small request before a run, so that a wrong address or key stops it at once and not after every job has failed. */
export async function probe(chat) {
  await chat({ messages: [{ role: 'user', content: 'Answer with OK.' }], maxTokens: 16 });
}
