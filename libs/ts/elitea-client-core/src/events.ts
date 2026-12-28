/**
 * The durable execution event stream.
 *
 * Parses `text/event-stream` frames and folds them into the turn (frames.ts).
 * Reading ends on a terminal frame, a stream close, a break, a timeout or a
 * cancel; the server itself never closes the stream when a turn ends. Bounded
 * memory, no credential logging.
 */
import { requestHeaders } from "./headers.ts";
import { ApiError, apiErrorFrom, retryAfterMs } from "./api.ts";
import { foldEvent, newFold, type TurnFold } from "./frames.ts";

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

/** Why the reading stopped. */
export type StreamStop =
  /** A terminal frame arrived (`fold.end` says which). */
  | "ended"
  /** The wait budget is used up; the run continues on the server. */
  | "timeout"
  /** The person cancelled the wait; the run continues on the server. */
  | "cancelled"
  /** The connection closed, broke or went silent; resume from the cursor. */
  | "lost";

export interface StreamResult {
  stop: StreamStop;
  fold: TurnFold;
  /** The cursor of the last frame read (the resume point), or null. */
  cursor: string | null;
  /** Whether this connection delivered a frame. */
  progressed: boolean;
}

/** The server sends a heartbeat comment every few seconds; this long without a byte is a dead connection. */
const SILENCE_MS = 90_000;
/** How long `pipeline_finish` waits for the `agent_response` that carries the whole reply. */
const FINISH_GRACE_MS = 1_000;

/**
 * Read one connection of the event stream. A refused request throws a typed
 * ApiError; everything that can be resumed is a `stop`, never an exception.
 */
export async function readEvents(
  url: string,
  options: {
    token: string | null;
    /** The person's cancel only; the wait budget is `timeoutMs`. */
    signal?: AbortSignal;
    timeoutMs: number;
    maxChars?: number;
    /** Resume after this cursor (sent as Last-Event-ID). */
    cursor?: string | null;
    /** Continue this turn (a reconnect); a new one otherwise. */
    fold?: TurnFold;
    silenceMs?: number;
  },
): Promise<StreamResult> {
  const fold = options.fold ?? newFold();
  const maxChars = options.maxChars ?? 1_000_000;
  let cursor = options.cursor ?? null;
  let progressed = false;
  const controller = new AbortController();
  let stop: StreamStop | null = null;
  const halt = (reason: StreamStop) => {
    stop ??= reason;
    controller.abort();
  };
  if (options.signal?.aborted) return { stop: "cancelled", fold, cursor, progressed };
  const onCancel = () => halt("cancelled");
  options.signal?.addEventListener("abort", onCancel, { once: true });
  const budget = setTimeout(() => halt("timeout"), options.timeoutMs);
  const silenceMs = options.silenceMs ?? SILENCE_MS;
  let silence = setTimeout(() => halt("lost"), silenceMs);
  let grace: ReturnType<typeof setTimeout> | undefined;
  const aborted = new Promise<null>((resolve) => {
    controller.signal.addEventListener("abort", () => resolve(null), { once: true });
  });

  const take = (frames: StreamFrame[]): boolean => {
    for (const frame of frames) {
      foldEvent(fold, frame.event, frame.data, maxChars);
      cursor = frame.id ?? cursor;
      progressed = true;
      if (fold.end !== null) return true;
    }
    if (fold.finishing && grace === undefined) {
      grace = setTimeout(() => {
        fold.end = "answered";
        halt("ended");
      }, FINISH_GRACE_MS);
    }
    return false;
  };

  try {
    const headers = requestHeaders({ accept: "text/event-stream" });
    if (options.token) headers.authorization = `Bearer ${options.token}`;
    if (cursor) headers["last-event-id"] = cursor;
    const response = await fetch(url, { headers, signal: controller.signal, redirect: "error" });
    if (!response.ok || !response.body) {
      const text = await response.text().catch(() => "");
      throw apiErrorFrom(response.status, text, retryAfterMs(response));
    }
    const reader = response.body.getReader();
    const decoder = new TextDecoder();
    const parser = new SseParser();
    for (;;) {
      const chunk = await Promise.race([reader.read(), aborted]);
      if (chunk === null) break;
      clearTimeout(silence);
      silence = setTimeout(() => halt("lost"), silenceMs);
      if (chunk.value && take(parser.push(decoder.decode(chunk.value, { stream: true })))) {
        stop = "ended";
        break;
      }
      if (chunk.done) {
        if (take(parser.end()) || fold.finishing) {
          fold.end ??= "answered";
          stop = "ended";
        }
        break;
      }
    }
    return { stop: stop ?? "lost", fold, cursor, progressed };
  } catch (error) {
    if (error instanceof ApiError) throw error;
    return { stop: stop ?? "lost", fold, cursor, progressed };
  } finally {
    clearTimeout(budget);
    clearTimeout(silence);
    clearTimeout(grace);
    options.signal?.removeEventListener("abort", onCancel);
    // Release the connection whatever ended the reading.
    controller.abort();
  }
}
