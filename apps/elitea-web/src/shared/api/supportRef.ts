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
 */
const SUPPORT_REF_HEADER = 'x-elitea-support-ref';
const MAX_REF_LENGTH = 128;
const SAFE_REF = /^[A-Za-z0-9_.:-]+$/;
/** How long the last reference stays "the reference of the error being shown". */
const RECENT_MS = 10_000;

/**
 * The `http` variant of `HttpFailure`, written out here rather than imported:
 * http.ts imports this module, so this one depends on nothing of http.ts (no
 * import cycle). It is structurally the same type.
 */
type HttpStatusFailure = { kind: 'http'; status: number; url: string; body: unknown; supportRef?: string };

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

let last: { readonly ref: string; readonly at: number } | undefined;
const listeners = new Set<(ref: string) => void>();

/**
 * The `http` failure of a response, carrying its reference: the header first,
 * the body's `support_ref` when the header is absent. A reference found here
 * also becomes the last one (see `recentSupportRef`).
 */
export function httpFailure(response: Response, body: unknown): HttpStatusFailure {
  const supportRef = safeRef(response.headers.get(SUPPORT_REF_HEADER)) ?? bodyRef(body);
  if (supportRef !== undefined) {
    last = { ref: supportRef, at: Date.now() };
    for (const listener of listeners) listener(supportRef);
  }
  // The key only when there is a reference, so a failure without one keeps its old shape.
  return { kind: 'http', status: response.status, url: response.url, body, ...(supportRef !== undefined ? { supportRef } : {}) };
}

/** The reference a thrown or returned failure carries, if any. */
export function supportRefOf(error: unknown): string | undefined {
  if (typeof error !== 'object' || error === null) return undefined;
  const failure = (error as { failure?: unknown }).failure ?? error;
  if (typeof failure !== 'object' || failure === null) return undefined;
  const { kind, supportRef } = failure as { kind?: unknown; supportRef?: unknown };
  return kind === 'http' ? safeRef(supportRef) : undefined;
}

/**
 * The reference of the last failed request, when it failed in the last few
 * seconds: the error a person is being shown right now. Older references are
 * not offered, so an unrelated earlier failure is never shown as this one's.
 */
export function recentSupportRef(now: number = Date.now()): string | undefined {
  return last !== undefined && now - last.at <= RECENT_MS ? last.ref : undefined;
}

/**
 * Calls `listener` with each new reference as its request fails; answers the
 * unsubscribe. An open error toast uses it so a second failure with the same
 * message shows that failure's reference, not the first one's.
 */
export function onSupportRef(listener: (ref: string) => void): () => void {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

/** Test-only reset. */
export function resetSupportRefForTests(): void {
  last = undefined;
}
