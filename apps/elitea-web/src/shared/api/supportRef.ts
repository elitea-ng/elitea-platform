/**
 * The support reference of a failed request (ADR-0058 E8.13a, issue 2449).
 *
 * The server names every failed request with a reference an administrator can
 * look up in the service logs: the `X-Elitea-Support-Ref` response header,
 * and `support_ref` in an error body written by Main. The HEADER is the
 * source: a 5xx from a proxy in front of Main has no JSON body, but the
 * header still names the request when Main answered it.
 *
 * The reference is shown to the person and copied by them, nothing else. It
 * never goes into a URL and never into anything the client sends elsewhere.
 *
 * Beside it, an error body written by Main or the LLM gateway may carry
 * `trace_id` (ADR-0058 E8.20, issue 2692): the trace id of the server's span,
 * which an operator uses to open the request's trace. It is only in the body
 * (there is no header), only when the request was traced, and it is shown and
 * copied beside the reference, never on its own.
 */
const SUPPORT_REF_HEADER = 'x-elitea-support-ref';
const MAX_REF_LENGTH = 128;
const SAFE_REF = /^[A-Za-z0-9_.:-]+$/;
/** How long the last reference stays "the reference of the error being shown". */
const RECENT_MS = 10_000;
/** A W3C trace id: 32 lower-case hex characters, not all zero. */
const TRACE_ID = /^(?!0{32})[0-9a-f]{32}$/;

/**
 * The `http` variant of `HttpFailure`, written out here rather than imported:
 * http.ts imports this module, so this one depends on nothing of http.ts (no
 * import cycle). It is structurally the same type.
 */
type HttpStatusFailure = { kind: 'http'; status: number; url: string; body: unknown; supportRef?: string; traceId?: string; retryAfterSeconds?: number; previewId?: string };

/**
 * `Retry-After` of a 429 or a 503, in whole seconds, or `undefined`. Both
 * forms of RFC 9110 are read: delta seconds, and an HTTP date (the seconds
 * from `now` to it, rounded up; a date in the past is 0). Any other status,
 * and a value that is neither, give `undefined`.
 */
function retryAfterSecondsOf(response: Response, now: number = Date.now()): number | undefined {
  if (response.status !== 429 && response.status !== 503) return undefined;
  const raw = response.headers.get('retry-after')?.trim() ?? '';
  if (/^\d{1,6}$/.test(raw)) return Number(raw);
  if (!/^[A-Za-z]{3}, \d{2} [A-Za-z]{3} \d{4} \d{2}:\d{2}:\d{2} GMT$/.test(raw)) return undefined;
  const at = Date.parse(raw);
  return Number.isNaN(at) ? undefined : Math.min(Math.max(0, Math.ceil((at - now) / 1_000)), 999_999);
}

/** `Elitea-Preview-Id` of a refused preview of an upload (issue 3920): the kept upload to ask again about, when the answer names one. */
function previewIdOf(response: Response): string | undefined {
  const raw = response.headers.get('elitea-preview-id')?.trim() ?? '';
  return /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i.test(raw) ? raw : undefined;
}

/** A value that can be shown and copied as a reference, or `undefined`. */
function safeRef(value: unknown): string | undefined {
  if (typeof value !== 'string') return undefined;
  const trimmed = value.trim();
  if (trimmed === '' || trimmed.length > MAX_REF_LENGTH || !SAFE_REF.test(trimmed)) return undefined;
  return trimmed;
}

function bodyRef(body: unknown): string | undefined {
  if (typeof body !== 'object' || body === null) return undefined;
  return safeRef((body as Record<string, unknown>)['support_ref']);
}

/** The body's `trace_id` (or the gateway's `error.trace_id`), when it is a trace id. */
function bodyTraceId(body: unknown): string | undefined {
  if (typeof body !== 'object' || body === null) return undefined;
  const record = body as Record<string, unknown>;
  const nested = record['error'];
  const value = record['trace_id'] ?? (typeof nested === 'object' && nested !== null ? (nested as Record<string, unknown>)['trace_id'] : undefined);
  return typeof value === 'string' && TRACE_ID.test(value) ? value : undefined;
}

/** The ids of one failed request: its reference and, when it was traced, its trace id. */
export interface FailureIds {
  readonly ref: string;
  readonly traceId?: string | undefined;
}

let last: (FailureIds & { readonly at: number }) | undefined;
const listeners = new Set<(ids: FailureIds) => void>();

/**
 * The `http` failure of a response, carrying its reference: the header first,
 * the body's `support_ref` when the header is absent. A reference found here
 * also becomes the last one (see `recentSupportRef`).
 */
export function httpFailure(response: Response, body: unknown): HttpStatusFailure {
  const supportRef = safeRef(response.headers.get(SUPPORT_REF_HEADER)) ?? bodyRef(body);
  // A trace id is kept only beside a reference: it is never the id a person quotes alone.
  const traceId = supportRef !== undefined ? bodyTraceId(body) : undefined;
  const retryAfterSeconds = retryAfterSecondsOf(response);
  const previewId = previewIdOf(response);
  if (supportRef !== undefined) {
    const ids: FailureIds = { ref: supportRef, traceId };
    last = { ...ids, at: Date.now() };
    for (const listener of listeners) listener(ids);
  }
  // The keys only when there is a value, so a failure without one keeps its old shape.
  return {
    kind: 'http',
    status: response.status,
    url: response.url,
    body,
    ...(supportRef !== undefined ? { supportRef } : {}),
    ...(traceId !== undefined ? { traceId } : {}),
    ...(retryAfterSeconds !== undefined ? { retryAfterSeconds } : {}),
    ...(previewId !== undefined ? { previewId } : {}),
  };
}

/** The reference a thrown or returned failure carries, if any. */
export function supportRefOf(error: unknown): string | undefined {
  if (typeof error !== 'object' || error === null) return undefined;
  const failure = (error as { failure?: unknown }).failure ?? error;
  if (typeof failure !== 'object' || failure === null) return undefined;
  const { kind, supportRef } = failure as { kind?: unknown; supportRef?: unknown };
  return kind === 'http' ? safeRef(supportRef) : undefined;
}

/** The trace id a thrown or returned failure carries beside its reference, if any. */
export function traceIdOf(error: unknown): string | undefined {
  if (supportRefOf(error) === undefined) return undefined;
  const failure = ((error as { failure?: unknown }).failure ?? error) as { traceId?: unknown };
  return typeof failure.traceId === 'string' && TRACE_ID.test(failure.traceId) ? failure.traceId : undefined;
}

/**
 * The reference of the last failed request, when it failed in the last few
 * seconds: the error a person is being shown right now. Older references are
 * not offered, so an unrelated earlier failure is never shown as this one's.
 */
export function recentSupportRef(now: number = Date.now()): string | undefined {
  return recentFailureIds(now)?.ref;
}

/** The reference and trace id of the last failed request, under the rule of `recentSupportRef`. */
export function recentFailureIds(now: number = Date.now()): FailureIds | undefined {
  return last !== undefined && now - last.at <= RECENT_MS ? { ref: last.ref, traceId: last.traceId } : undefined;
}

/**
 * Calls `listener` with each new reference (and its trace id) as its request fails; answers the
 * unsubscribe. An open error toast uses it so a second failure with the same
 * message shows that failure's reference, not the first one's.
 */
export function onSupportRef(listener: (ids: FailureIds) => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

/** Test-only reset. */
export function resetSupportRefForTests(): void {
  last = undefined;
}
