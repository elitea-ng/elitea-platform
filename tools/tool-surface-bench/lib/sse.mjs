// The execution event stream of a chat turn (text/event-stream), folded into
// what the benchmark needs: the answer text, when the first word came, and how
// the turn ended. The frame names are the platform's (API_CONTRACT.md,
// "Execution event stream"); the server never closes the stream when a turn
// ends, so the reader stops at a terminal frame.

/** An incremental parser of event-stream text (WHATWG rules, as far as the platform uses them). */
export class SseParser {
  #buffer = '';
  #event = '';
  #data = [];
  #id = null;

  push(chunk) {
    this.#buffer += chunk;
    const frames = [];
    let from = 0;
    for (let i = 0; i < this.#buffer.length; i++) {
      const c = this.#buffer[i];
      if (c !== '\n' && c !== '\r') continue;
      if (c === '\r' && i === this.#buffer.length - 1) break;
      const line = this.#buffer.slice(from, i);
      if (c === '\r' && this.#buffer[i + 1] === '\n') i++;
      from = i + 1;
      const frame = this.#line(line);
      if (frame) frames.push(frame);
    }
    this.#buffer = this.#buffer.slice(from);
    return frames;
  }

  #line(line) {
    if (line === '') {
      if (this.#data.length === 0 && this.#event === '') return null;
      const frame = { event: this.#event || 'message', data: this.#data.join('\n'), id: this.#id };
      this.#event = '';
      this.#data = [];
      return frame;
    }
    if (line.startsWith(':')) return null;
    const colon = line.indexOf(':');
    const field = colon === -1 ? line : line.slice(0, colon);
    let value = colon === -1 ? '' : line.slice(colon + 1);
    if (value.startsWith(' ')) value = value.slice(1);
    if (field === 'event') this.#event = value;
    else if (field === 'data') this.#data.push(value);
    else if (field === 'id' && !value.includes('\0')) this.#id = value;
    return null;
  }
}

const TEXT_DELTAS = new Set(['agent_llm_chunk', 'chunk', 'AIMessageChunk']);
const FAILURES = new Set(['error', 'llm_error', 'agent_exception']);

const record = (v) => (v !== null && typeof v === 'object' && !Array.isArray(v) ? v : null);
const text = (v) => (typeof v === 'string' && v.trim() !== '' ? v : null);

/** A frame of a sub-agent: its text is not the asked agent's answer. */
function childFrame(metadata) {
  return [metadata, record(metadata.metadata), record(record(metadata.tool_meta)?.metadata)].some(
    (owner) => owner !== null && (text(owner.parent_agent_name) !== null || (Array.isArray(owner.parent_agent_path) && owner.parent_agent_path.length > 0)),
  );
}

/** The tools a pause names: what an approval was asked for. */
export function pauseTools(metadata) {
  const entries = [...(Array.isArray(metadata.hitl_interrupts) ? metadata.hitl_interrupts : []), ...(Array.isArray(metadata.authorization_requests) ? metadata.authorization_requests : []), metadata];
  return [...new Set(entries.map((entry) => text(record(entry)?.tool_name)).filter((name) => name !== null))];
}

export function newFold() {
  return { text: '', end: null, failure: null, pauseTools: [], firstTextAt: null };
}

/** Fold one frame into `fold`. `now` is the time of the frame in milliseconds. */
export function foldFrame(fold, event, data, now) {
  if (fold.end !== null) return;
  let frame = null;
  try {
    frame = record(JSON.parse(data));
  } catch {
    frame = null;
  }
  if (event === 'execution.failed') {
    fold.end = frame?.code === 'CANCELLED' ? 'stopped' : 'failed';
    fold.failure = text(frame?.safe_message) ?? text(frame?.code) ?? 'The run failed.';
    return;
  }
  if (event !== 'execution.node_event' || frame === null) return;
  const type = text(frame.type);
  const metadata = record(frame.response_metadata) ?? {};
  const content = typeof frame.content === 'string' ? frame.content : '';
  if (type === null) return;
  if (TEXT_DELTAS.has(type)) {
    if (!childFrame(metadata) && content !== '') {
      fold.firstTextAt ??= now;
      fold.text += content;
    }
  } else if (type === 'agent_response') {
    if (childFrame(metadata)) return;
    if (text(metadata.finish_reason) !== null) {
      if (content !== '') fold.text = content;
      fold.firstTextAt ??= content !== '' ? now : null;
      fold.end = 'answered';
    } else if (content !== '' && !fold.text.endsWith(content)) {
      fold.firstTextAt ??= now;
      fold.text = fold.text === '' ? content : `${fold.text}\n\n${content}`;
    }
  } else if (FAILURES.has(type)) {
    fold.end = 'failed';
    fold.failure = content.trim() || 'The agent run failed.';
  } else if (type === 'agent_hitl_interrupt') {
    if (metadata.pause_progress === true || (text(record(metadata.metadata)?.parent_agent_name) !== null && text(record(metadata.metadata)?.child_thread_id) !== null)) return;
    fold.end = 'paused';
    fold.pauseTools = pauseTools(metadata);
  } else if (type === 'mcp_authorization_required') {
    fold.end = 'paused';
    fold.pauseTools = pauseTools(metadata);
  }
}

/**
 * Read one connection of the stream until a terminal frame, the end of the
 * body or the signal. Returns the fold and the cursor of the last frame.
 */
export async function readStream(response, { signal, clock = () => performance.now(), fold = newFold() } = {}) {
  const parser = new SseParser();
  const decoder = new TextDecoder();
  let cursor = null;
  try {
    for await (const chunk of response.body) {
      if (signal?.aborted) break;
      for (const frame of parser.push(decoder.decode(chunk, { stream: true }))) {
        if (frame.id !== null) cursor = frame.id;
        foldFrame(fold, frame.event, frame.data, clock());
        if (fold.end !== null) return { fold, cursor };
      }
    }
  } catch (error) {
    if (!signal?.aborted) throw error;
  }
  return { fold, cursor };
}
