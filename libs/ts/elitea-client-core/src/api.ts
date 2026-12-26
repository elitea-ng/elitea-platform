/**
 * HTTP client for the Elitea v2 API (the client-tagged subset).
 *
 * Every request carries the extension's `X-Client-Version` header. Errors
 * are typed — never a raw stack or a bare status — and every response is
 * parsed as JSON with no credential logging.
 */
import { clientProfile } from "./client-profile.ts";
import { requestHeaders } from "./headers.ts";
import { normalizeOrigin } from "./origin.ts";
import { safeText } from "./safe-text.ts";

export type ApiErrorKind =
  | "unauthenticated"
  | "permission"
  | "not-found"
  | "upgrade-required"
  | "rate-limit"
  /** The request does not fit the current state (409), or cannot run as asked (422). */
  | "conflict"
  | "transport"
  | "server"
  | "bad-input";

export class ApiError extends Error {
  constructor(
    readonly kind: ApiErrorKind,
    message: string,
    readonly status?: number,
    /** The server's machine-readable code (`error`), when it sent one. */
    readonly code?: string,
    /** The server's Retry-After, in milliseconds. */
    readonly retryAfterMs?: number,
    /** The refusal's own body (bounded), for a caller that reads a structured refusal such as a validation result. */
    readonly body?: string,
  ) {
    super(message);
    this.name = "ApiError";
  }
}

export function kindForStatus(status: number): ApiErrorKind {
  if (status === 401) return "unauthenticated";
  if (status === 403) return "permission";
  if (status === 404) return "not-found";
  if (status === 426) return "upgrade-required";
  if (status === 429) return "rate-limit";
  if (status === 400 || status === 413 || status === 415) return "bad-input";
  if (status === 409 || status === 422) return "conflict";
  if (status >= 500) return "server";
  return "server";
}

/**
 * The typed error of a refused request. The server answers a flat
 * `{error, message}`, an OAuth `{error, error_description}`, or, for a refused
 * token, a nested `{error: {code, message}}` (API_CONTRACT.md, "Native sign-in").
 */
export function apiErrorFrom(status: number, text: string, retryAfter?: number): ApiError {
  let code: string | undefined;
  let description = safeText(text, 500);
  try {
    const body = JSON.parse(text) as Record<string, unknown>;
    const nested = typeof body.error === "object" && body.error !== null ? body.error as Record<string, unknown> : null;
    const str = (value: unknown) => (typeof value === "string" && value !== "" ? value : undefined);
    code = str(nested ? nested.code : body.error);
    const detail = str(body.error_description) ?? str(body.message) ?? str(nested?.message);
    if (detail && code && !detail.includes(code)) description = safeText(`${detail} (${code})`, 500);
    else if (detail ?? code) description = safeText(detail ?? code, 500);
  } catch { /* keep the raw text */ }
  return new ApiError(kindForStatus(status), `${status} ${description}`.trim(), status, code, retryAfter, text.slice(0, 20_000));
}

/** Default per-attempt timeout for every HTTP call. */
export const REQUEST_TIMEOUT_MS = 15_000;
/** Time allowed for one file transfer (an upload, a download). */
export const TRANSFER_TIMEOUT_MS = 10 * 60_000;
/** Retries (after the first attempt) for idempotent GETs. */
const DEFAULT_GET_RETRIES = 2;
const DEFAULT_BACKOFF_MS = 400;
/** A Retry-After longer than this is surfaced to the user, not slept on. */
const MAX_RETRY_AFTER_MS = 5_000;
/** Statuses a GET may be retried on: the server asked for it or never answered. */
const RETRYABLE_STATUSES = new Set([429, 502, 503, 504]);

/**
 * Combine the caller's cancel signal with a timeout. The caller can tell the
 * two apart afterwards: its own signal's `aborted` flag is the cancel.
 */
export function withTimeout(signal: AbortSignal | undefined, timeoutMs: number): AbortSignal {
  const timeout = AbortSignal.timeout(timeoutMs);
  return signal ? AbortSignal.any([signal, timeout]) : timeout;
}

export function sleepFor(ms: number, signal?: AbortSignal): Promise<void> {
  return new Promise((resolve) => {
    if (signal?.aborted) {
      resolve();
      return;
    }
    const timer = setTimeout(done, ms);
    function done() {
      clearTimeout(timer);
      signal?.removeEventListener("abort", done);
      resolve();
    }
    signal?.addEventListener("abort", done, { once: true });
  });
}

export function retryAfterMs(response: Response): number | undefined {
  const raw = response.headers.get("retry-after");
  if (!raw) return undefined;
  const seconds = Number(raw);
  if (!Number.isFinite(seconds) || seconds < 0) return undefined;
  return seconds * 1000;
}

export interface ApiClientOptions {
  /** Per-attempt timeout (default 15 s). */
  timeoutMs?: number;
  /** Retries for GET on network errors, 429, 502, 503 and 504 (default 2). POST is never retried. */
  getRetries?: number;
  /** First backoff step; doubles per retry with jitter (default 400 ms). */
  backoffMs?: number;
}

export interface RequestOptions {
  method?: "GET" | "POST" | "DELETE";
  /** Query parameters; empty values are dropped. */
  params?: Record<string, string | number | boolean | undefined>;
  body?: unknown;
  /** Attach a bearer token (the default). Discovery needs no credential. */
  auth?: boolean;
  signal?: AbortSignal;
  /** Overrides the client's per-attempt timeout (a slow POST). */
  timeoutMs?: number;
  /** Return the body as text instead of JSON (an exported document). */
  text?: boolean;
  /** The path is relative to the origin, not to /api/v2 (the discovery document is root-mounted). */
  root?: boolean;
}

export class ApiClient {
  /** The deployment origin (no trailing slash). */
  private readonly origin: string;
  /** The credential source for this instance (native or PAT). */
  private readonly getToken: () => Promise<string | null | undefined>;
  private readonly options: Required<ApiClientOptions>;

  constructor(origin: string, getToken: () => Promise<string | null | undefined>, options: ApiClientOptions = {}) {
    this.origin = normalizeOrigin(origin);
    this.getToken = getToken;
    this.options = {
      timeoutMs: options.timeoutMs ?? REQUEST_TIMEOUT_MS,
      getRetries: options.getRetries ?? DEFAULT_GET_RETRIES,
      backoffMs: options.backoffMs ?? DEFAULT_BACKOFF_MS,
    };
  }

  /** The v2 base (origin + /api/v2) — every resource path lives under it. */
  base(): string {
    return `${this.origin}/api/v2`;
  }

  private async headers(auth: boolean, extra: Record<string, string> = {}): Promise<Record<string, string>> {
    const headers = requestHeaders({ accept: "application/json", ...extra });
    if (!auth) return headers;
    const token = await this.getToken();
    if (!token) {
      throw new ApiError("unauthenticated", `No Elitea credential is available — run ${clientProfile().signInCommand} or set a PAT.`);
    }
    headers.authorization = `Bearer ${token}`;
    return headers;
  }

  /**
   * One request path for every verb: a per-attempt timeout merged with the
   * caller's signal, and bounded retries — for GET only, because a POST may
   * have been applied by the server before the answer was lost.
   */
  async request<T = unknown>(path: string, options: RequestOptions = {}): Promise<T> {
    const method = options.method ?? "GET";
    const query = new URLSearchParams();
    for (const [key, value] of Object.entries(options.params ?? {})) {
      if (value === undefined || value === null || value === "") continue;
      query.set(key, String(value));
    }
    const url = `${options.root ? this.origin : this.base()}${path}${query.size > 0 ? `?${query.toString()}` : ""}`;
    const timeoutMs = options.timeoutMs ?? this.options.timeoutMs;
    const maxAttempts = method === "GET" ? this.options.getRetries + 1 : 1;

    for (let attempt = 1; ; attempt++) {
      const headers = await this.headers(
        options.auth ?? true,
        method === "POST" ? { "content-type": "application/json" } : options.text ? { accept: "*/*" } : {},
      );
      const last = attempt >= maxAttempts;
      let response: Response;
      let bodyText = "";
      try {
        response = await fetch(url, {
          method,
          headers,
          ...(method === "POST" ? { body: JSON.stringify(options.body) } : {}),
          signal: withTimeout(options.signal, timeoutMs),
          // The credential goes to this deployment only: a redirect (to another host or not) is an error, never followed with it.
          redirect: "error",
        });
        // The timeout also bounds the body: a server that sends headers and
        // then stalls must fail (and retry, for GET) like one that never answers.
        if (response.ok) bodyText = await response.text();
      } catch (error) {
        if (options.signal?.aborted) throw new ApiError("transport", "Request cancelled");
        if (!last) {
          await sleepFor(this.backoff(attempt), options.signal);
          continue;
        }
        const reason = error instanceof Error && error.name === "TimeoutError"
          ? `timed out after ${Math.round(timeoutMs / 1000)}s`
          : error instanceof Error ? error.message : String(error);
        throw new ApiError("transport", `Request failed: ${reason}`);
      }
      if (!response.ok) {
        const wait = retryAfterMs(response);
        if (!last && RETRYABLE_STATUSES.has(response.status) && (wait === undefined || wait <= MAX_RETRY_AFTER_MS)) {
          await response.body?.cancel().catch(() => undefined);
          await sleepFor(wait ?? this.backoff(attempt), options.signal);
          continue;
        }
        const text = await response.text().catch(() => "");
        throw apiErrorFrom(response.status, text, wait);
      }
      const text = bodyText;
      if (options.text) return text as T;
      if (!text) {
        if (method !== "GET") return undefined as T;
        throw new ApiError("server", "Response is not valid JSON", response.status);
      }
      try {
        return JSON.parse(text) as T;
      } catch {
        throw new ApiError("server", "Response is not valid JSON", response.status);
      }
    }
  }

  /**
   * One request whose body or answer is not JSON (an upload, a file). It is
   * never retried: a POST may have been applied before the answer was lost.
   * A refusal is the same typed error as everywhere else; the caller reads the
   * body of a successful answer. `path` is under /api/v2.
   */
  async raw(path: string, options: {
    method?: "GET" | "POST" | "PUT";
    headers?: Record<string, string>;
    body?: BodyInit;
    signal?: AbortSignal;
    timeoutMs?: number;
  } = {}): Promise<Response> {
    const headers = await this.headers(true, options.headers ?? {});
    let response: Response;
    try {
      response = await fetch(`${this.base()}${path}`, {
        method: options.method ?? "GET",
        headers,
        ...(options.body !== undefined ? { body: options.body } : {}),
        signal: withTimeout(options.signal, options.timeoutMs ?? TRANSFER_TIMEOUT_MS),
        redirect: "error",
      });
    } catch (error) {
      if (options.signal?.aborted) throw new ApiError("transport", "Request cancelled");
      const reason = error instanceof Error && error.name === "TimeoutError" ? "timed out" : "the connection failed";
      throw new ApiError("transport", `Request failed: ${reason}`);
    }
    if (!response.ok) {
      const text = await response.text().catch(() => "");
      throw apiErrorFrom(response.status, text, retryAfterMs(response));
    }
    return response;
  }

  /** Exponential backoff with jitter: base, 2x base, ... plus up to 25 %. */
  private backoff(attempt: number): number {
    const base = this.options.backoffMs * 2 ** (attempt - 1);
    return base + Math.random() * base * 0.25;
  }

  get<T = unknown>(path: string, options: {
    params?: Record<string, string | number | boolean | undefined>;
    auth?: boolean;
    signal?: AbortSignal;
    timeoutMs?: number;
    root?: boolean;
    text?: boolean;
  } = {}): Promise<T> {
    return this.request<T>(path, { ...options, method: "GET" });
  }

  /** DELETE (a device revoke). Never retried; an empty 204 answer is `undefined`. */
  delete<T = unknown>(path: string, options: { signal?: AbortSignal } = {}): Promise<T> {
    return this.request<T>(path, { ...options, method: "DELETE" });
  }

  post<T = unknown>(path: string, body: unknown, options: {
    params?: Record<string, string | number | boolean | undefined>;
    signal?: AbortSignal;
    timeoutMs?: number;
  } = {}): Promise<T> {
    return this.request<T>(path, { ...options, method: "POST", body });
  }
}

/** Bounded text for tool results — never dump an unbounded page into the transcript. */
export function boundedText(value: unknown, maxChars = 6000): string {
  const text = typeof value === "string" ? value : JSON.stringify(value, null, 2);
  if (text.length <= maxChars) return safeText(text, maxChars);
  return `${safeText(text.slice(0, maxChars), maxChars)}\n… truncated (${text.length - maxChars} chars omitted)`;
}

export function errorText(error: unknown): string {
  if (error instanceof ApiError) {
    switch (error.kind) {
      case "unauthenticated":
        return `Not signed in (${error.message})`;
      case "permission":
        return `Permission denied (${error.message})`;
      case "not-found":
        return `Not found (${error.message})`;
      case "upgrade-required":
        return `Upgrade required: the deployment needs a newer client (${error.message})`;
      case "rate-limit":
        return `Rate limited — retry later (${error.message})`;
      case "bad-input":
        return `Bad request (${error.message})`;
      case "conflict":
        return `Not possible now (${error.message})`;
      case "transport":
        return `Network error (${error.message})`;
      default:
        return `Server error (${error.message})`;
    }
  }
  return `Error: ${safeText(error instanceof Error ? error.message : String(error), 1_000)}`;
}
