/**
 * HTTP core — the only place `fetch` is called (R-A1, spec §5.4).
 *
 * A FACTORY, not a singleton: `createHttpClient(cfg)` takes a narrow
 * `HttpConfig` so this unit (F4) stays decoupled from `shared/config`
 * (unit F3); the app layer (R2) wires `getConfig()` → factory.
 *
 * The nine §5.4 behaviours implemented here or in `auth/`:
 *  1. explicit `credentials`: 'same-origin', switching to 'include' when the
 *     resolved base URL is cross-origin (old `fetchBaseQuery` set none).
 *  2. real 401 → re-auth; redirect-sniff kept as SECONDARY signal (old app had
 *     redirect-sniff only — eliteaApi.js:21-49; the genuine 401 from elitea-main
 *     middleware/auth.go:155 surfaced as a plain error). 403 is DELIBERATELY not
 *     a re-auth signal — see `needsReauth`; nor is a 401 on a `background` poll.
 *  3. single-flight re-auth: N concurrent 401s → one re-auth flow.
 *  6. dev bearer ONLY under `import.meta.env.DEV` (statically eliminated from
 *     production bundles; old app leaked it via config — eliteaApi.js:60-63).
 *  8. AbortSignal on every request (react-query `signal` compatible).
 *  9. W3C `traceparent` when tracing is enabled (shape preserved from
 *     apps/elitea-ui/src/services/tracing/TraceService.js:55-61).
 *  §3.6: discriminated `Result` return — 4xx/5xx/network/abort are values,
 *     never throws; throws are reserved for programmer errors.
 *  Replayability: bodies are serialized once and reused, so the post-re-auth
 *     retry is byte-identical (old app retried a pre-cloned Request —
 *     eliteaApi.js:17-18).
 */

export interface HttpConfig {
  /** API base, relative (`/api/v2`) or absolute (`https://api.example/api/v2`). */
  baseUrl: string;
  /** Explicit override; when omitted it is derived from `baseUrl` vs the page origin. */
  credentialsMode?: RequestCredentials;
  tracingEnabled?: boolean;
  /** Attached as `Authorization: Bearer …` ONLY under `import.meta.env.DEV`. */
  devToken?: string;
  /**
   * Re-auth flow (auth/popup.ts): resolves once the session is restored,
   * rejects when re-auth failed. Omit for clients that must never trigger
   * re-auth (e.g. the callback page's session probe).
   */
  reauthenticate?: () => Promise<void>;
  /**
   * Called when the server states that this browser's session has EXPIRED,
   * with the login URL it named.
   *
   * ONLY THE APP SHELL'S OWN SESSION PROBE SUPPLIES IT, and that is the whole
   * design. `/auth/info` answers `401 {"error":{"code":
   * "session_expired"}}` when a cookie was presented and no longer works
   * (services/elitea-main/docs/browser-sessions.md). That answer is about the
   * SESSION, so acting on it — a full-page navigation to the identity
   * provider — is correct.
   *
   * A 401 from the notification bell, a permission read or any other
   * peripheral call is NOT that answer, and must never move the browser. A
   * peripheral 401 once re-authenticated in a loop forever; `background: true`
   * exists for the same reason. Clients that do not configure this handler
   * keep the existing behaviour exactly.
   */
  onSessionExpired?: (loginUrl: string) => void;
}

/** @public Wave-1 surface: consumed by S4/S6 endpoint modules and R2. */
export type HttpFailure =
  | { kind: 'http'; status: number; url: string; body: unknown; /** `X-Elitea-Support-Ref`, else the body's `support_ref` (supportRef.ts). */ supportRef?: string | undefined; /** The body's `trace_id` beside the reference (ADR-0058 E8.20). */ traceId?: string | undefined; /** `Retry-After` of a 429, in seconds, when the answer carried one. */ retryAfterSeconds?: number | undefined; /** `Elitea-Preview-Id` of a refused preview of an upload: the upload the server kept (issue 3920). */ previewId?: string | undefined }
  /** `refusal` is the server's own name for the check that refused it (see `credentialRefusalCode`); absent when the 401 named nothing. */
  | { kind: 'auth'; status: number; url: string; refusal?: string | undefined }
  | { kind: 'network'; url: string; message: string; cause: unknown }
  | { kind: 'aborted'; url: string };

/**
 * @public Wave-1 surface: consumed by S4/S6 endpoint modules and R2.
 * `headers` is the real `Response.headers` (not re-derived/synthesised) —
 * `eliteaFetch` (S4's mutator) needs it verbatim to build the
 * `{data, status, headers}` envelope orval's generated types declare for
 * every operation (`includeHttpResponseReturnType` defaults to `true` in
 * orval 8.23.0's `@orval/fetch` generator, confirmed by reading
 * `node_modules/@orval/fetch/dist/index.mjs`; `orval.config.ts` does not
 * override it). With a custom mutator configured, orval's own generated
 * code never builds this envelope itself — it fully delegates to the
 * mutator (`return eliteaFetch<T>(url, options)`, no wrapping) — so the
 * envelope has to be constructed somewhere on this side of the boundary,
 * and `headers` only exists on the raw `Response`, not before this point.
 */
export type HttpResult<T> =
  | { ok: true; status: number; data: T; headers: Headers }
  | { ok: false; error: HttpFailure };

/** @public Wave-1 surface: consumed by S4/S6 endpoint modules and R2. */
export type HttpMethod = 'GET' | 'HEAD' | 'POST' | 'PUT' | 'PATCH' | 'DELETE';

/** @public Wave-1 surface: consumed by S4/S6 endpoint modules and R2. */
export interface HttpRequestOptions {
  /** react-query passes its per-query `signal` straight through here (§5.4). */
  signal?: AbortSignal;
  headers?: Readonly<Record<string, string>>;
  /** JSON-serialized once (replayable); pass a string to send it verbatim. `FormData`/`Blob`/`URLSearchParams`/`ArrayBuffer` also pass through unchanged (their own Content-Type, e.g. multipart, is left for `fetch` to set). */
  body?: unknown;
  query?: Readonly<Record<string, string | number | boolean | undefined>>;
  /** A peripheral poll whose 401 must NOT escalate to re-auth — see `features/notifications/api/notifications.ts` for the logout loop this exists to stop. */
  background?: boolean;
  /**
   * Resolve `path` beside the API base, not under it: the `/llm` data plane
   * is a sibling of `/api/v2`. The base's trailing `/api/v2` is removed and any
   * path prefix before it is kept, as `shared/lib/api-url.ts`'s
   * `toOpenAiBaseUrl` does, so `https://host/elitea/api/v2` gives
   * `https://host/elitea/llm/...`.
   */
  originRoot?: boolean;
  /** Read a SUCCESSFUL body as an `ArrayBuffer` (audio). A failure body still parses as JSON or text. */
  binary?: boolean;
  /** Hand a SUCCESSFUL body over unread, as its `ReadableStream` (an SSE answer to a POST). A failure body still parses. */
  stream?: boolean;
}

export interface HttpClient {
  readonly baseUrl: string;
  readonly credentials: RequestCredentials;
  /**
   * True when this client escalates a 401 into the re-auth flow. Callers
   * that must NOT trigger re-auth — the callback page's session probe above
   * all — assert on it (see auth/verify-session.ts).
   */
  readonly reauthConfigured: boolean;
  request<T>(method: HttpMethod, path: string, options?: HttpRequestOptions): Promise<HttpResult<T>>;
  get<T>(path: string, options?: HttpRequestOptions): Promise<HttpResult<T>>;
  post<T>(path: string, options?: HttpRequestOptions): Promise<HttpResult<T>>;
  put<T>(path: string, options?: HttpRequestOptions): Promise<HttpResult<T>>;
  patch<T>(path: string, options?: HttpRequestOptions): Promise<HttpResult<T>>;
  delete<T>(path: string, options?: HttpRequestOptions): Promise<HttpResult<T>>;
}

import { isPreEncodedBody, serializeBody } from './httpBody';
import { applyAuthHeaders, bearerFor, devBearer, judgeNativeResponse, requestInit } from './httpNative';
import { getNativeTransport, type NativeTransport } from './nativeTransport';
import {
  credentialRefusalCode,
  needsReauth,
  sessionExpiredLoginUrl,
  surfacedRefusalBody,
} from './reauth-policy';
import { httpFailure } from './supportRef';

/* ── behaviour 1: credentials resolution ─────────────────────────────────── */

/**
 * 'same-origin' explicitly, 'include' when the resolved base URL is
 * cross-origin — pointing the API at another origin must not silently drop
 * the session cookie (§5.4).
 */
export function resolveCredentialsMode(baseUrl: string, pageOrigin: string): RequestCredentials {
  const resolved = new URL(baseUrl, pageOrigin);
  return resolved.origin === new URL(pageOrigin).origin ? 'same-origin' : 'include';
}

/* ── behaviour 9: W3C traceparent (shape from TraceService.js:55-61) ─────── */

function randomHex(chars: number): string {
  const bytes = new Uint8Array(chars / 2);
  crypto.getRandomValues(bytes);
  return Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('');
}

/** `{version}-{trace-id}-{span-id}-{trace-flags}`, e.g. `00-…32…-…16…-01`. */
export function generateTraceparent(): string {
  return `00-${randomHex(32)}-${randomHex(16)}-01`;
}

/* ── request assembly ────────────────────────────────────────────────────── */

function buildUrl(base: string, path: string, query?: HttpRequestOptions['query']): string {
  const url = new URL(base.replace(/\/$/, '') + (path.startsWith('/') ? path : `/${path}`));
  for (const [key, value] of Object.entries(query ?? {})) {
    if (value !== undefined) url.searchParams.set(key, String(value));
  }
  return url.toString();
}

/** The base URL with its trailing `/api/v2` removed: the root that `/llm` and `/api/v2` share. A path prefix before `/api/v2` stays. */
function siblingRoot(base: URL): string {
  return base.origin + base.pathname.replace(/(\/api\/v2)?\/?$/, '');
}

interface PreparedRequest {
  url: string;
  init: RequestInit;
}

function prepare(
  cfg: HttpConfig,
  credentials: RequestCredentials,
  method: HttpMethod,
  path: string,
  options: HttpRequestOptions,
  bearer: string | undefined,
  native: NativeTransport | undefined,
): PreparedRequest {
  const base = new URL(cfg.baseUrl, native?.origin ?? window.location.origin); // a native page origin (tauri://) is not the deployment
  const url = buildUrl(options.originRoot === true ? siblingRoot(base) : base.toString(), path, options.query);
  const headers = new Headers(options.headers);
  const body = serializeBody(method, options.body, url);
  if (body !== undefined && typeof options.body !== 'string' && !isPreEncodedBody(options.body) && !headers.has('Content-Type')) {
    headers.set('Content-Type', 'application/json');
  }
  if (cfg.tracingEnabled === true) headers.set('traceparent', generateTraceparent());
  // Behaviour 6: the dev token is resolved in `httpNative.resolveBearer`,
  // statically eliminated from production bundles (V4 greps for it).
  if (import.meta.env.DEV) {
    headers.set('Cache-Control', 'no-cache'); // parity: eliteaApi.js:63
  }
  applyAuthHeaders(headers, bearerFor(native, url, bearer), native);
  const init = requestInit(method, headers, credentials, native);
  if (body !== undefined) init.body = body;
  if (options.signal !== undefined) init.signal = options.signal;
  return { url, init };
}

/* ── Result construction (§3.6: errors are values at the boundary) ───────── */

function isAbortError(cause: unknown): boolean {
  // Realm-safe: under vitest/undici the DOMException comes from another
  // realm, so `instanceof DOMException` would misclassify aborts as network
  // failures. The name is the cross-realm contract.
  return typeof cause === 'object' && cause !== null && (cause as { name?: unknown }).name === 'AbortError';
}

function failure<T>(error: HttpFailure): HttpResult<T> {
  return { ok: false, error };
}

function fromException<T>(cause: unknown, url: string): HttpResult<T> {
  if (isAbortError(cause)) return failure({ kind: 'aborted', url });
  const message = cause instanceof Error ? cause.message : String(cause);
  return failure({ kind: 'network', url, message: `http: request to ${url} failed: ${message}`, cause });
}

async function toResult<T>(response: Response, read: Pick<HttpRequestOptions, 'binary' | 'stream'> = {}): Promise<HttpResult<T>> {
  if (response.ok && read.stream === true) return { ok: true, status: response.status, data: response.body as T, headers: response.headers };
  if (response.ok && read.binary === true) return { ok: true, status: response.status, data: (await response.arrayBuffer()) as T, headers: response.headers };
  const text = await response.text();
  let body: unknown = text === '' ? undefined : text;
  if (text !== '' && (response.headers.get('content-type') ?? '').includes('application/json')) {
    try {
      body = JSON.parse(text);
    } catch {
      // Handled (§3.6): a server lying about content-type is not a crash —
      // the raw text is surfaced instead.
    }
  }
  if (!response.ok) {
    return failure(httpFailure(response, body));
  }
  return { ok: true, status: response.status, data: body as T, headers: response.headers };
}

/**
 * The refusal an EXPIRED session becomes, or `undefined` when this 401 is not
 * that answer.
 *
 * It is checked BEFORE the re-auth escalation because the two are different
 * answers: a re-auth popup is a recovery attempt, and this is the server
 * telling the shell there is nothing to recover. Only a client that configured
 * `onSessionExpired` reaches it, so no peripheral call can navigate.
 */
async function expiredSessionRefusal<T>(
  cfg: HttpConfig,
  response: Response,
): Promise<HttpResult<T> | undefined> {
  if (cfg.onSessionExpired === undefined) return undefined;
  const loginUrl = await sessionExpiredLoginUrl(response);
  if (loginUrl === undefined) return undefined;
  cfg.onSessionExpired(loginUrl);
  return sessionFailure<T>(response);
}

/**
 * The failure a 401 that survived re-authentication becomes.
 *
 * A resource-authorization 401 keeps its BODY, because `auth_metadata` appears
 * nowhere else; every other one is a session failure with no body to keep.
 */
async function authRefusal<T>(response: Response): Promise<HttpResult<T>> {
  const resourceAuth = await surfacedRefusalBody(response);
  if (resourceAuth !== undefined) {
    return failure(httpFailure(response, resourceAuth));
  }
  return sessionFailure<T>(response);
}

/** The session failure, carrying the server's own name for the refusal (#538). */
async function sessionFailure<T>(response: Response): Promise<HttpResult<T>> {
  return failure({
    kind: 'auth',
    status: response.status,
    url: response.url,
    refusal: await credentialRefusalCode(response),
  });
}

/* ── factory ─────────────────────────────────────────────────────────────── */
export function createHttpClient(cfg: HttpConfig): HttpClient {
  if (typeof cfg.baseUrl !== 'string' || cfg.baseUrl === '') {
    throw new TypeError('http: HttpConfig.baseUrl is required'); // programmer error
  }
  const credentials = cfg.credentialsMode ?? resolveCredentialsMode(cfg.baseUrl, window.location.origin);

  // Behaviour 3: single-flight re-auth — client-scoped (no module-scope
  // singletons, R-S2), one popup for N concurrent 401s.
  let reauthInFlight: Promise<boolean> | null = null;
  const runReauth = (): Promise<boolean> => {
    const reauthenticate = cfg.reauthenticate;
    if (reauthenticate === undefined) return Promise.resolve(false);
    reauthInFlight ??= reauthenticate()
      .then(
        () => true,
        () => false, // handled (§3.6): a failed re-auth becomes a Result below
      )
      .finally(() => {
        reauthInFlight = null;
      });
    return reauthInFlight;
  };

  async function request<T>(method: HttpMethod, path: string, options: HttpRequestOptions = {}): Promise<HttpResult<T>> {
    const { url, init } = prepare(cfg, credentials, method, path, options, devBearer(cfg.devToken), undefined);

    let response: Response;
    try {
      response = await fetch(url, init);
    } catch (cause) {
      return fromException<T>(cause, url);
    }

    // Behaviour 2c: the server stated that this SESSION expired.
    const expired = await expiredSessionRefusal<T>(cfg, response);
    if (expired !== undefined) return expired;

    if (needsReauth(response) && options.background !== true) {
      // Behaviour 2b first: a resource-authorization 401 is not a session
      // failure — surface its body instead of burning it on a re-auth.
      const resourceAuth = await surfacedRefusalBody(response);
      if (resourceAuth !== undefined) {
        return failure(httpFailure(response, resourceAuth));
      }
      // Behaviour 2: a real 401 is the PRIMARY signal, redirect-sniff the
      // secondary one; both funnel into the same single-flight re-auth.
      const restored = await runReauth();
      if (!restored) return sessionFailure<T>(response);
      if (options.signal?.aborted === true) return failure({ kind: 'aborted', url });
      try {
        // Byte-identical replay: same serialized body, same headers.
        response = await fetch(url, init);
      } catch (cause) {
        return fromException<T>(cause, url);
      }
      if (needsReauth(response)) return authRefusal<T>(response);
    }

    return toResult<T>(response, options);
  }

  /**
   * The request path of a native client (ADR-0029): bearer from the transport,
   * no cookies, one refresh on a 401 — in place of behaviours 2/2c/3, which are
   * about a cookie session and a popup. The browser path above is untouched.
   */
  async function requestNative<T>(native: NativeTransport, method: HttpMethod, path: string, options: HttpRequestOptions): Promise<HttpResult<T>> {
    // Offline with an expired token the host cannot refresh: a failure value, not a throw.
    const token = await native.accessToken().then((value) => ({ value }), (cause: unknown) => ({ cause }));
    if ('cause' in token) return fromException<T>(token.cause, path);
    const bearer = token.value;
    const { url, init } = prepare(cfg, credentials, method, path, options, bearer, native);
    const send = (): Promise<Response> => (native.fetch ?? fetch)(url, init);
    let first: Response;
    try {
      first = await send();
    } catch (cause) {
      return fromException<T>(cause, url);
    }
    const answer = await judgeNativeResponse({ native, first, bearer, init, send, url, signal: options.signal });
    return answer.kind === 'response' ? toResult<T>(answer.response, options) : failure(answer.failure);
  }

  /** Chosen per call, not per client: clients are built before the desktop entry registers its transport. */
  function dispatch<T>(method: HttpMethod, path: string, options: HttpRequestOptions = {}): Promise<HttpResult<T>> {
    const native = getNativeTransport();
    return native === undefined ? request<T>(method, path, options) : requestNative<T>(native, method, path, options);
  }

  return {
    baseUrl: cfg.baseUrl,
    credentials,
    reauthConfigured: cfg.reauthenticate !== undefined,
    request: dispatch,
    get: (path, options) => dispatch('GET', path, options),
    post: (path, options) => dispatch('POST', path, options),
    put: (path, options) => dispatch('PUT', path, options),
    patch: (path, options) => dispatch('PATCH', path, options),
    delete: (path, options) => dispatch('DELETE', path, options),
  };
}
