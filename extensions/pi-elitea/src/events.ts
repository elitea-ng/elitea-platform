/**
 * The durable execution event stream.
 *
 * Parses `text/event-stream` frames, folds `execution.node_event` frames into
 * a text answer, and ends on an `execution.failed` frame, a final
 * turn_ended frame, a stream close, or a timeout. Bounded memory, no
 * credential logging.
 */
import { requestHeaders } from "./headers.ts";
import { ApiError } from "./api.ts";

export interface StreamFrame {
  /** The SSE `event:` name. */
  event: string;
  /** The raw `data:` line(s), joined with LF. */
  data: string;
  /** The SSE `id:` cursor for this frame, or null. */
  id: string | null;
}

/**
 * A small, incremental SSE parser (WHATWG event-stream rules).
 *
 * Line terminators are LF, CRLF or a lone CR. A CR at the end of a chunk is
 * held back until the next chunk shows whether an LF follows, so a CRLF split
 * across chunks is one terminator, not two. Only ONE leading space of a field
 * value is stripped; the rest of the payload is kept verbatim.
 */
export class SseParser {
  private eventType = "";
  private dataLines: string[] = [];
  private id: string | null = null;
  private buffer = "";

  /** Feed a chunk of decoded SSE text; return the frames it completed. */
  push(chunk: string): StreamFrame[] {
    this.buffer += chunk;
    const frames: StreamFrame[] = [];
    let consumed = 0;
    let i = 0;
    while (i < this.buffer.length) {
      const c = this.buffer[i];
      if (c !== "\n" && c !== "\r") {
        i++;
        continue;
      }
      // A trailing CR may be the first half of a CRLF: wait for the next chunk.
      if (c === "\r" && i === this.buffer.length - 1) break;
      const line = this.buffer.slice(consumed, i);
      i += c === "\r" && this.buffer[i + 1] === "\n" ? 2 : 1;
      consumed = i;
      const frame = this.processLine(line);
      if (frame) frames.push(frame);
    }
    this.buffer = this.buffer.slice(consumed);
    return frames;
  }

  /** Flush the tail (called when the stream closes). */
  end(): StreamFrame[] {
    const frames: StreamFrame[] = [];
    if (this.buffer.length > 0) {
      const line = this.buffer.endsWith("\r") ? this.buffer.slice(0, -1) : this.buffer;
      this.buffer = "";
      const frame = this.processLine(line);
      if (frame) frames.push(frame);
    }
    const tail = this.dispatch();
    if (tail) frames.push(tail);
    return frames;
  }

  private processLine(line: string): StreamFrame | null {
    if (line === "") {
      // blank line — dispatch the pending event
      return this.dispatch();
    }
    if (line.startsWith(":")) return null; // comment / heartbeat
    const colon = line.indexOf(":");
    const field = colon === -1 ? line : line.slice(0, colon);
    let value = colon === -1 ? "" : line.slice(colon + 1);
    if (value.startsWith(" ")) value = value.slice(1);
    if (field === "event") { this.eventType = value; return null; }
    if (field === "id") { if (!value.includes("\0")) this.id = value; return null; }
    if (field === "data") { this.dataLines.push(value); return null; }
    return null;
  }

  private dispatch(): StreamFrame | null {
    if (this.dataLines.length === 0 && this.eventType === "") return null;
    const frame: StreamFrame = {
      event: this.eventType || "message",
      data: this.dataLines.join("\n"),
      id: this.id,
    };
    this.eventType = "";
    this.dataLines = [];
    return frame;
  }
}

export interface StreamResult {
  /** The accumulated text the answer carried. */
  text: string;
  /** The cursor of the last dispatched frame (the resume hint). */
  cursor: string | null;
  /** The frame that settled the turn, if any ("turn_ended"/"handed_off"/"execution.failed"/null). */
  settled: string | null;
  /** Whether the stream reached its normal end (a close, not a timeout/failure). */
  closed: boolean;
  /** Set when the connection broke after part of the answer arrived. */
  interrupted?: string;
  /** execution.failed payload when the run failed. */
  failure?: { code?: string; safe_message?: string; retryable?: boolean };
}

function frameText(frame: StreamFrame): string | null {
  let data: unknown;
  try {
    data = JSON.parse(frame.data);
  } catch {
    return null;
  }
  if (typeof data !== "object" || data === null) return null;
  const record = data as Record<string, unknown>;
  const candidates = [
    typeof record.content === "string" ? record.content : null,
    typeof record.text === "string" ? record.text : null,
    typeof record.payload === "object" && record.payload !== null && typeof (record.payload as Record<string, unknown>).text === "string"
      ? (record.payload as Record<string, unknown>).text as string
      : null,
  ];
  for (const text of candidates) {
    if (typeof text === "string" && text.length > 0) return text;
  }
  return null;
}

function frameType(frame: StreamFrame): string | null {
  let data: unknown;
  try {
    data = JSON.parse(frame.data);
  } catch {
    return null;
  }
  if (typeof data !== "object" || data === null) return null;
  const record = data as Record<string, unknown>;
  for (const field of ["type", "kind", "event_type"]) {
    const value = record[field];
    if (typeof value === "string") return value;
  }
  return null;
}


/** Resolves to null as soon as the given signal aborts; never rejects. */
function abortPromise(signal: AbortSignal): Promise<null> {
  return new Promise<null>((resolve) => {
    if (signal.aborted) {
      resolve(null);
      return;
    }
    signal.addEventListener("abort", () => resolve(null), { once: true });
  });
}

/**
 * Consume the durable event stream. Ends on a terminal frame, an execution
 * failure, a stream close, a timeout or an abort.
 */
export async function consumeEventsStream(
  url: string,
  options: {
    token: string | null;
    /** The USER's cancel signal only. The wait budget is `timeoutMs`; never merge the two. */
    signal?: AbortSignal;
    timeoutMs: number;
    maxChars?: number;
    /** Resume after this cursor (sent as Last-Event-ID). */
    lastEventId?: string | null;
  },
): Promise<StreamResult> {
  const controller = new AbortController();
  const onAbort = () => controller.abort();
  if (options.signal) options.signal.addEventListener("abort", onAbort, { once: true });
  const timer = setTimeout(() => controller.abort("timeout"), options.timeoutMs);

  const state: StreamResult = {
    text: "",
    cursor: null,
    settled: null,
    closed: false,
  };
  const maxChars = options.maxChars ?? 1_000_000;

  const finish = (overrides?: Partial<StreamResult>): StreamResult => {
    clearTimeout(timer);
    if (options.signal) options.signal.removeEventListener("abort", onAbort);
    return { ...state, ...overrides };
  };

  try {
    const headers = requestHeaders({ accept: "text/event-stream" });
    if (options.token) headers.authorization = `Bearer ${options.token}`;
    if (options.lastEventId) headers["last-event-id"] = options.lastEventId;
    const response = await fetch(url, { headers, signal: controller.signal });
    if (!response.ok || !response.body) {
      const text = await response.text().catch(() => "");
      throw new ApiError("server", `Events request failed (${response.status})${text ? `: ${text.slice(0, 200)}` : ""}`, response.status);
    }

    const reader = response.body.getReader();
    const decoder = new TextDecoder();
    const parser = new SseParser();
    let done = false;
    while (!done) {
      // Wake the loop when the timeout or the outer abort fires, even when
      // the body read itself never settles.
      const raced = await Promise.race([
        reader.read().then((r) => ({ kind: "chunk" as const, r })),
        abortPromise(controller.signal),
      ]);
      if (raced === null) {
        if (options.signal?.aborted) {
          throw new ApiError("transport", "Request cancelled");
        }
        // The timeout fired — stop and return the partial answer.
        return finish({ closed: false });
      }
      const { value, done: readerDone } = raced.r;
      done = readerDone;
      if (value) {
        for (const frame of parser.push(decoder.decode(value, { stream: true }))) {
          const frameSettled = foldFrame(state, frame, maxChars);
          if (frameSettled) {
            state.settled = frameSettled.settled;
            state.failure = frameSettled.failure;
            state.cursor = frame.id ?? state.cursor;
            return finish({ closed: false });
          }
          state.cursor = frame.id ?? state.cursor;
        }
      }
      if (done) {
        for (const frame of parser.end()) {
          const frameSettled = foldFrame(state, frame, maxChars);
          if (frameSettled) {
            state.settled = frameSettled.settled;
            state.failure = frameSettled.failure;
            state.cursor = frame.id ?? state.cursor;
            return finish({ closed: true });
          }
          state.cursor = frame.id ?? state.cursor;
        }
      }
    }
    return finish({ closed: true });
  } catch (error) {
    if (controller.signal.aborted && options.signal?.aborted !== true) {
      // The timeout fired — stop and return the partial answer.
      return finish({ closed: false });
    }
    if (options.signal?.aborted) {
      throw new ApiError("transport", "Request cancelled");
    }
    // The connection broke mid-answer: keep what arrived, with the cursor, so
    // the caller can show it and resume. Nothing arrived yet is a plain error.
    if (state.text.length > 0 || state.cursor !== null || options.lastEventId) {
      return finish({ closed: false, interrupted: error instanceof Error ? error.message : String(error) });
    }
    throw error;
  } finally {
    clearTimeout(timer);
    // Release the connection whatever ended the wait.
    controller.abort();
  }
}

interface SettledFrame {
  settled: string;
  failure?: StreamResult["failure"];
}

function foldFrame(
  state: StreamResult,
  frame: StreamFrame,
  maxChars: number,
): SettledFrame | null {
  if (frame.event === "execution.failed") {
    try {
      const data = JSON.parse(frame.data) as { code?: string; safe_message?: string; retryable?: boolean };
      state.failure = { code: data.code, safe_message: data.safe_message, retryable: data.retryable };
    } catch { /* keep the minimal failure */ }
    return { settled: "execution.failed", failure: state.failure };
  }
  if (frame.event === "execution.node_event") {
    const type = frameType(frame);
    if (type === "turn_ended" || type === "handed_off") {
      return { settled: type };
    }
    const text = frameText(frame);
    if (text) {
      state.text = (state.text + text).slice(0, maxChars);
    }
    return null;
  }
  return null;
}
