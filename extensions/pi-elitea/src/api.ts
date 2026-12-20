/**
 * HTTP client for the Elitea v2 API (the client-tagged subset).
 *
 * Every request carries the extension's `X-Client-Version` header. Errors
 * are typed — never a raw stack or a bare status — and every response is
 * parsed as JSON with no credential logging.
 */
import { requestHeaders } from "./headers.ts";

export type ApiErrorKind =
  | "unauthenticated"
  | "permission"
  | "not-found"
  | "upgrade-required"
  | "rate-limit"
  | "transport"
  | "server"
  | "bad-input";

export class ApiError extends Error {
  constructor(
    readonly kind: ApiErrorKind,
    message: string,
    readonly status?: number,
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
  if (status === 400) return "bad-input";
  if (status >= 500) return "server";
  return "server";
}

export class ApiClient {
  /** The deployment origin (no trailing slash). */
  private readonly origin: string;
  /** The credential source for this instance (native or PAT). */
  private readonly getToken: () => Promise<string | null | undefined>;

  constructor(origin: string, getToken: () => Promise<string | null | undefined>) {
    this.origin = origin.replace(/\/+$/, "");
    this.getToken = getToken;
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
      throw new ApiError("unauthenticated", "No Elitea credential is available — run /login elitea or set a PAT.");
    }
    headers.authorization = `Bearer ${token}`;
    return headers;
  }

  async get<T = unknown>(path: string, options: {
    /** Query parameters; falsy values are dropped. */
    params?: Record<string, string | number | boolean | undefined>;
    /** Attach a bearer token (the default). Discovery needs no credential. */
    auth?: boolean;
    signal?: AbortSignal;
  } = {}): Promise<T> {
    const query = new URLSearchParams();
    for (const [key, value] of Object.entries(options.params ?? {})) {
      if (value === undefined || value === null || value === "") continue;
      query.set(key, String(value));
    }
    const url = `${this.base()}${path}${query.size > 0 ? `?${query.toString()}` : ""}`;
    let headers: Record<string, string>;
    try {
      headers = await this.headers(options.auth ?? true);
    } catch (error) {
      if (error instanceof ApiError) throw error;
      throw error;
    }
    let response: Response;
    try {
      response = await fetch(url, {
        headers,
        signal: options.signal,
      });
    } catch (error) {
      if (options.signal?.aborted) throw new ApiError("transport", "Request cancelled");
      throw new ApiError("transport", `Request failed: ${error instanceof Error ? error.message : String(error)}`);
    }
    if (!response.ok) {
      const text = await response.text().catch(() => "");
      let description = text.slice(0, 500);
      try {
        const parsed = JSON.parse(text) as { error_description?: string; error?: string; message?: string };
        description = parsed.error_description ?? parsed.error ?? parsed.message ?? description;
      } catch { /* keep the raw text */ }
      throw new ApiError(kindForStatus(response.status), `${response.status} ${description}`.trim(), response.status);
    }
    try {
      return (await response.json()) as T;
    } catch {
      throw new ApiError("server", "Response is not valid JSON", response.status);
    }
  }

  async post<T = unknown>(path: string, body: unknown, options: {
    params?: Record<string, string | number | boolean | undefined>;
    signal?: AbortSignal;
  } = {}): Promise<T> {
    const query = new URLSearchParams();
    for (const [key, value] of Object.entries(options.params ?? {})) {
      if (value === undefined || value === null || value === "") continue;
      query.set(key, String(value));
    }
    const url = `${this.base()}${path}${query.size > 0 ? `?${query.toString()}` : ""}`;
    let headers: Record<string, string>;
    try {
      headers = await this.headers(true, { "content-type": "application/json" });
    } catch (error) {
      if (error instanceof ApiError) throw error;
      throw error;
    }
    let response: Response;
    try {
      response = await fetch(url, {
        method: "POST",
        headers,
        body: JSON.stringify(body),
        signal: options.signal,
      });
    } catch (error) {
      if (options.signal?.aborted) throw new ApiError("transport", "Request cancelled");
      throw new ApiError("transport", `Request failed: ${error instanceof Error ? error.message : String(error)}`);
    }
    if (!response.ok) {
      const text = await response.text().catch(() => "");
      let description = text.slice(0, 500);
      try {
        const parsed = JSON.parse(text) as { error_description?: string; error?: string; message?: string };
        description = parsed.error_description ?? parsed.error ?? parsed.message ?? description;
      } catch { /* keep the raw text */ }
      throw new ApiError(kindForStatus(response.status), `${response.status} ${description}`.trim(), response.status);
    }
    const text = await response.text();
    if (!text) return undefined as T;
    try {
      return JSON.parse(text) as T;
    } catch {
      throw new ApiError("server", "Response is not valid JSON", response.status);
    }
  }
}

/** Bounded text for tool results — never dump an unbounded page into the transcript. */
export function boundedText(value: unknown, maxChars = 6000): string {
  const text = typeof value === "string" ? value : JSON.stringify(value, null, 2);
  if (text.length <= maxChars) return text;
  return `${text.slice(0, maxChars)}\n… truncated (${text.length - maxChars} chars omitted)`;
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
      case "transport":
        return `Network error (${error.message})`;
      default:
        return `Server error (${error.message})`;
    }
  }
  return `Error: ${error instanceof Error ? error.message : String(error)}`;
}
