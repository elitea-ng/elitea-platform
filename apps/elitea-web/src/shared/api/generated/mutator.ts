/**
 * mutator.ts — the `eliteaFetch` bridge orval's generated hooks call into
 * (unit S4; spec §5.3 `override.mutator: { path: 'src/shared/api/http.ts',
 * name: 'eliteaFetch' }`).
 *
 * F4's `src/shared/api/http.ts` does NOT export a function named
 * `eliteaFetch` — it exports `createHttpClient(cfg): HttpClient`, a FACTORY
 * with no module-scope singleton (R-S2: "No store may be created at module
 * scope in a file that is also imported by `app/`"). Two things follow:
 *
 *  1. This adapter cannot point `orval.config.ts`'s mutator directly at
 *     `http.ts` — there is no `eliteaFetch` export there to point at. This
 *     file supplies it, and `orval.config.ts`'s mutator path is repointed
 *     here instead (documented as a deliberate deviation from the spec's
 *     verbatim snippet in the S4 report).
 *  2. The one `HttpClient` instance every generated hook shares can only be
 *     *injected*, not constructed at this module's top level — generated
 *     hook modules are statically imported by feature code well before the
 *     app layer (R2) has resolved `shared/config`'s runtime config. So the
 *     client lives in a module-private variable, set once via
 *     `configureGeneratedClient(cfg)` from `app/` bootstrap, exactly the
 *     factory-then-inject shape R-S2 already requires elsewhere.
 *
 * Call-signature contract (verified via context7 against orval 8.23.0's
 * `@orval/fetch` generator, NOT guessed — orval's `httpClient: 'fetch'`
 * output for a custom mutator calls it as a plain two-argument function,
 * `mutator<T>(url: string, options: RequestInit): Promise<T>`, with the
 * FULL relative URL (including any query string) as the first argument and
 * an already-JSON-stringified `body` + `Content-Type` header already set
 * when there is one. This is a different shape from the single
 * `{url, method, params, data, headers, signal}` config-object convention
 * orval uses for its axios mutators — mixing the two up is the most likely
 * way to get this file wrong.) Because `orval.config.ts` sets
 * `baseUrl: ''`, the `url` this function receives is always
 * server-relative (e.g. `/elitea_core/applications/prompt_lib/{projectId}`
 * with real values interpolated), which is exactly the `path` shape
 * `HttpClient.request` expects — `http.ts` itself resolves the real
 * `/api/v2*` base.
 */
import { createHttpClient } from '../http';
import type { HttpClient, HttpConfig, HttpFailure, HttpMethod } from '../http';

const HTTP_METHODS: readonly HttpMethod[] = ['GET', 'HEAD', 'POST', 'PUT', 'PATCH', 'DELETE'];

function isHttpMethod(value: string): value is HttpMethod {
  return (HTTP_METHODS as readonly string[]).includes(value);
}

function toHttpMethod(method: string | undefined): HttpMethod {
  const upper = (method ?? 'GET').toUpperCase();
  if (isHttpMethod(upper)) return upper;
  throw new TypeError(
    `eliteaFetch: unsupported HTTP method "${method}" — v2.yaml operations use only ${HTTP_METHODS.join('/')}`,
  );
}

/** `RequestInit['headers']` accepts three shapes; `HttpClient` wants a plain record. */
function toHeaderRecord(headers: HeadersInit | undefined): Record<string, string> | undefined {
  if (headers === undefined) return undefined;
  return Object.fromEntries(new Headers(headers).entries());
}

/**
 * orval already JSON-stringifies object bodies before calling the mutator
 * (verified via context7: the generated call site is
 * `customFetch(url, { ...options, method, headers, body: JSON.stringify(data) })`),
 * so the normal case is a string. `null`/`undefined` both mean "no body";
 * anything else is passed through unchanged — `http.ts`'s own
 * `serializeBody` already handles a non-string body defensively.
 */
function toRequestBody(body: BodyInit | null | undefined): unknown {
  if (body === null || body === undefined) return undefined;
  return body;
}

/* ── injected client (R-S2: factory + inject, no module-scope construction) ── */

let activeClient: HttpClient | null = null;

/**
 * Called once by the app layer (R2) after `shared/config`'s `getConfig()`
 * resolves. Returns the client so R2 can also use it directly (e.g. for the
 * auth callback's session probe) without a second construction.
 */
export function configureGeneratedClient(cfg: HttpConfig): HttpClient {
  activeClient = createHttpClient(cfg);
  return activeClient;
}

/** Test-only reset — mirrors the per-test isolation every Wave-1 unit needs. */
export function resetGeneratedClient(): void {
  activeClient = null;
}

function requireClient(): HttpClient {
  if (activeClient === null) {
    throw new Error(
      'eliteaFetch: no HttpClient configured — call configureGeneratedClient(cfg) from app bootstrap (R2) before any generated hook runs',
    );
  }
  return activeClient;
}

/**
 * A generated hook's rejection. `failure` preserves `HttpClient`'s
 * discriminated `HttpFailure` so callers (react-query `onError`, an error
 * boundary) can branch on `error.failure.kind` instead of parsing a message
 * string — `error instanceof EliteaApiError && error.failure.kind === 'auth'`.
 */
export class EliteaApiError extends Error {
  readonly failure: HttpFailure;
  /**
   * The write that was refused, kept only for a 401 answer to a write (see
   * `replayableRequest`): a page that sends the person through a fresh
   * sign-in can send the same write again on return (ADR-0059 R4.1).
   */
  readonly request: ReplayableRequest | undefined;

  constructor(failure: HttpFailure, request?: ReplayableRequest) {
    super(describeFailure(failure));
    this.name = 'EliteaApiError';
    this.failure = failure;
    this.request = request;
  }

  /** The server's support reference for this failure (`X-Elitea-Support-Ref`, ADR-0058 E8.13a), shown and copied only. */
  get supportRef(): string | undefined {
    return this.failure.kind === 'http' ? this.failure.supportRef : undefined;
  }
}

/** A write as the mutator received it: enough to send it again. */
export interface ReplayableRequest {
  readonly method: HttpMethod;
  readonly url: string;
  readonly headers: Readonly<Record<string, string>> | undefined;
  /** The JSON text orval (or the caller) serialized; `undefined` for none. */
  readonly body: string | undefined;
}

/**
 * The request a refused write can be sent again with, or `undefined`: only a
 * 401 to a write whose body is text (or absent) is kept. The headers are the
 * caller's own (a content type, a reason); the session cookie is the
 * browser's and never part of them.
 */
function replayableRequest(
  failure: HttpFailure,
  method: HttpMethod,
  url: string,
  headers: Record<string, string> | undefined,
  body: unknown,
): ReplayableRequest | undefined {
  if (failure.kind !== 'http' || failure.status !== 401) return undefined;
  if (method === 'GET' || method === 'HEAD') return undefined;
  if (body !== undefined && typeof body !== 'string') return undefined;
  return { method, url, headers, body };
}

function describeFailure(failure: HttpFailure): string {
  switch (failure.kind) {
    case 'http':
      return `eliteaFetch: ${failure.status} from ${failure.url}`;
    case 'auth':
      return `eliteaFetch: auth failure (${failure.status}) from ${failure.url}`;
    case 'network':
      return `eliteaFetch: network error — ${failure.message}`;
    case 'aborted':
      return `eliteaFetch: aborted request to ${failure.url}`;
    default:
      return failure satisfies never;
  }
}

/**
 * The mutator orval's generated `react-query` + `httpClient: 'fetch'` hooks
 * call. `Promise<T>` never rejects with anything but `EliteaApiError` — a
 * 4xx/5xx/network/abort failure from `HttpClient` is always turned into a
 * thrown `EliteaApiError` (never a bare `Result`), because react-query's
 * `queryFn`/`mutationFn` contract requires a REJECTED promise for the error
 * state, whereas `http.ts` itself returns errors as values (§3.6) — this is
 * the one boundary in the app where a `Result` is deliberately unwrapped
 * back into a throw, and it happens ONLY here.
 *
 * On success, `T` is always the ENVELOPED type orval generates for every
 * operation — `{data, status, headers}` — never the bare body.
 * `override.fetch.includeHttpResponseReturnType` defaults to `true` in
 * orval 8.23.0 (`orval.config.ts` does not override it), and with a custom
 * mutator configured, orval's generated call site is a bare
 * `return eliteaFetch<T>(url, options)` — no wrapping step of its own (see
 * `@orval/fetch/dist/index.mjs`'s `customFetchResponseImplementation`,
 * versus its OWN default-fetch-client body a few lines away, which builds
 * `{data, status, headers}` itself when there is no custom mutator). So the
 * mutator is exactly where that envelope has to be built when a custom
 * mutator is in play — `HttpClient.request`'s `HttpResult` already carries
 * `status`/`data`/the real `headers` (threaded through from the raw
 * `Response` in `http.ts`'s `toResult`) for precisely this.
 */
export async function eliteaFetch<T>(
  url: string,
  options: RequestInit = {},
  /**
   * Transport-level flags that have no `RequestInit` equivalent. `background`
   * marks a peripheral poll whose 401 must not escalate into a re-auth — see
   * `HttpRequestOptions.background` in `shared/api/http.ts` for why that
   * distinction exists. `originRoot` and `binary` are the `/llm` audio
   * routes' needs (`shared/api/voiceTransport.ts`). `stream` answers the
   * unread body of an SSE answer to a POST (the agent draft stream).
   * `replay` marks a write sent again after a fresh sign-in: its refusal is
   * not reported to `onRefusedWrite` (no second round trip).
   */
  transport: {
    readonly background?: boolean;
    readonly originRoot?: boolean;
    readonly binary?: boolean;
    readonly stream?: boolean;
    readonly replay?: boolean;
  } = {},
): Promise<T> {
  const client = requireClient();
  const { replay, ...transportFlags } = transport;
  const method = toHttpMethod(options.method);
  const headers = toHeaderRecord(options.headers);
  const body = toRequestBody(options.body);
  // exactOptionalPropertyTypes: HttpRequestOptions declares `signal?:
  // AbortSignal` (never `AbortSignal | undefined`) — an explicit `signal:
  // undefined` key is a type error, so the key is only added when there
  // really is one. Same reasoning for `headers`/`body` below.
  const result = await client.request<unknown>(method, url, {
    ...(options.signal ? { signal: options.signal } : {}),
    ...(headers !== undefined ? { headers } : {}),
    ...(body !== undefined ? { body } : {}),
    // The transport flags pass through as given: `http.ts` acts on each one
    // only when it is `true`, so an absent or `false` flag changes nothing.
    ...transportFlags,
  });
  if (result.ok) {
    return { data: result.data, status: result.status, headers: result.headers } as T;
  }
  const error = new EliteaApiError(result.error, replayableRequest(result.error, method, url, headers, body));
  if (error.request !== undefined && replay !== true) {
    for (const listener of refusedWriteListeners) listener(error);
  }
  throw error;
}

/* ── refused writes (ADR-0059 R4.1) ───────────────────────────────────────── */

type RefusedWriteListener = (error: EliteaApiError) => void;

/** The listeners of `onRefusedWrite`; empty until a page subscribes. */
const refusedWriteListeners = new Set<RefusedWriteListener>();

/**
 * Calls `listener` with every write refused with 401 (the error carries its
 * `request`), whoever sent it: a generated hook, a react-query mutation or a
 * plain call. The admin console uses it to send the person through a fresh
 * sign-in for a critical action. Answers the unsubscribe.
 */
export function onRefusedWrite(listener: RefusedWriteListener): () => void {
  refusedWriteListeners.add(listener);
  return () => {
    refusedWriteListeners.delete(listener);
  };
}
