/**
 * Elitea native authorization flow and token exchange.
 *
 * One authorize + token exchange (RFC 8252) per sign-in; rotating refresh
 * tokens per family. The flow is deliberately minimal: the deployment's
 * browser sign-in runs, the code is exchanged once, and the token is never
 * logged.
 */
import { withTimeout } from "./api.ts";
import { clientProfile } from "./client-profile.ts";
import { requestHeaders } from "./headers.ts";

/** Path the loopback callback server serves, registered without a port. */
export const CALLBACK_PATH = "/oauth/callback";
/** Expiry margin: keep tokens just short of expiry to avoid races. */
export const TOKEN_EXPIRY_SKEW_MS = 60_000;

/**
 * A signed-in session as the clients keep it. The shape is the one Pi stores
 * (`access`, `refresh`, `expires` in ms since the epoch, plus extras), so Pi's
 * own credential record is this type.
 */
export interface Credentials {
  access: string;
  refresh: string;
  /** When the access token stops being good, with the expiry skew already taken off. */
  expires: number;
  [key: string]: unknown;
}

export interface TokenResponse {
  access_token?: string;
  refresh_token?: string;
  expires_in?: number;
  device_id?: string;
  client_policy?: unknown;
  error?: string;
  error_description?: string;
}

export function credentialsFromToken(
  token: TokenResponse,
  extras?: Record<string, unknown>,
): Credentials {
  if (typeof token.access_token !== "string" || token.access_token.length === 0) {
    throw new Error("Token response has no access_token");
  }
  if (typeof token.expires_in !== "number" || !Number.isFinite(token.expires_in) || token.expires_in <= 0) {
    throw new Error("Token response has no valid expires_in");
  }
  if (typeof token.refresh_token !== "string" || token.refresh_token.length === 0) {
    throw new Error("Token response has no refresh_token");
  }
  return {
    access: token.access_token,
    refresh: token.refresh_token,
    expires: Date.now() + token.expires_in * 1000 - TOKEN_EXPIRY_SKEW_MS,
    ...(typeof token.device_id === "string" ? { device_id: token.device_id } : {}),
    ...(token.client_policy ? { client_policy: token.client_policy } : {}),
    ...(extras ?? {}),
  };
}

/** How long a token request may take before the deployment counts as unreachable. */
export const TOKEN_REQUEST_TIMEOUT_MS = 15_000;

export type TokenErrorKind =
  /** The refresh token or code is no longer valid (expired family, bad code). */
  | "invalid_grant"
  /** The server revoked this device (signed out, reuse detected, client disabled). */
  | "device_revoked"
  /** This client version is older than the deployment allows (HTTP 426). */
  | "upgrade_required"
  /** The deployment is not registered for this client (`invalid_client`). */
  | "client_unregistered"
  /** Too many failed requests (HTTP 429). */
  | "rate_limited"
  /** Network failure, timeout or 5xx: the stored sign-in may still be good. */
  | "transient"
  /** Anything else the server refused. */
  | "rejected";

/** The registration an admin must make for the browser sign-in to work. */
export function registrationHint(): string {
  return `an admin must register the native client \`${clientProfile().clientId}\` (redirect URI \`http://127.0.0.1${CALLBACK_PATH}\`, enabled) on this deployment`;
}

/**
 * A failed token request, classified so the caller can tell a dead session
 * (sign in again) from a bad moment (try again, nothing is lost). The message
 * is the text the user sees; it never carries a token.
 */
export class TokenError extends Error {
  constructor(
    readonly kind: TokenErrorKind,
    message: string,
    readonly status?: number,
    readonly retryAfterSeconds?: number,
    readonly minClientVersion?: string,
  ) {
    super(message);
    this.name = "TokenError";
  }

  /** True when the stored credential is dead and only a new sign-in helps. */
  get sessionLost(): boolean {
    return this.kind === "invalid_grant" || this.kind === "device_revoked";
  }
}

function describeTokenFailure(
  status: number,
  data: Record<string, unknown> | undefined,
  response: Response,
): TokenError {
  const profile = clientProfile();
  const code = typeof data?.error === "string" ? data.error : undefined;
  const detail = typeof data?.error_description === "string" ? data.error_description : undefined;
  const retryRaw = Number(response.headers.get("retry-after"));
  const retryAfter = Number.isFinite(retryRaw) && retryRaw > 0 ? Math.ceil(retryRaw) : undefined;

  if (status === 426) {
    const minimum = typeof data?.min_client_version === "string"
      ? data.min_client_version
      : response.headers.get("x-min-client-version") ?? undefined;
    return new TokenError(
      "upgrade_required",
      `This ${profile.productName} is too old for this Elitea deployment${minimum ? ` (it needs ${minimum} or newer)` : ""}. Update it (${profile.updateHint}), then run ${profile.signInCommand}.`,
      status,
      undefined,
      minimum,
    );
  }
  if (status === 429) {
    return new TokenError(
      "rate_limited",
      `Elitea is limiting sign-in requests right now. Try again${retryAfter ? ` in about ${retryAfter}s` : " shortly"}; your sign-in is kept.`,
      status,
      retryAfter,
    );
  }
  if (status >= 500) {
    return new TokenError(
      "transient",
      `The Elitea server could not answer (${status}). Try again shortly; your sign-in is kept.`,
      status,
      retryAfter,
    );
  }
  const challenge = response.headers.get("www-authenticate") ?? "";
  if (code === "device_revoked" || challenge.includes("device_revoked")) {
    return new TokenError(
      "device_revoked",
      `This device's Elitea sign-in was revoked (device_revoked). Run ${profile.signInCommand} to sign in again.`,
      status,
    );
  }
  if (code === "invalid_grant") {
    return new TokenError(
      "invalid_grant",
      `The Elitea sign-in has expired (invalid_grant). Run ${profile.signInCommand} to sign in again.`,
      status,
    );
  }
  if (code === "invalid_client") {
    return new TokenError(
      "client_unregistered",
      `This deployment does not know the ${profile.clientId} client (invalid_client): ${registrationHint()}.`,
      status,
    );
  }
  return new TokenError(
    "rejected",
    `Token request failed (${status}): ${code ?? "unknown_error"}${detail ? `: ${detail}` : ""}`,
    status,
  );
}

async function postTokenForm(
  endpoint: string,
  body: URLSearchParams,
  signal?: AbortSignal,
): Promise<TokenResponse> {
  let response: Response;
  try {
    response = await fetch(endpoint, {
      method: "POST",
      headers: requestHeaders({ accept: "application/json", "content-type": "application/x-www-form-urlencoded" }),
      body,
      signal: withTimeout(signal, TOKEN_REQUEST_TIMEOUT_MS),
      // A refresh token is never re-sent to wherever a reply points.
      redirect: "error",
    });
  } catch (error) {
    if (signal?.aborted) throw new Error("Login cancelled");
    // Never retried here: a rotating refresh token the server already
    // consumed would be seen as reuse and kill the whole device family.
    const timedOut = error instanceof Error && error.name === "TimeoutError";
    throw new TokenError(
      "transient",
      timedOut
        ? `The Elitea server did not answer within ${TOKEN_REQUEST_TIMEOUT_MS / 1000}s. Try again shortly; your sign-in is kept.`
        : "Could not reach the Elitea server. Check the network and try again; your sign-in is kept.",
    );
  }
  const text = await response.text().catch(() => "");
  let data: unknown;
  try {
    data = JSON.parse(text);
  } catch {
    data = undefined;
  }
  const record = typeof data === "object" && data !== null && !Array.isArray(data)
    ? (data as Record<string, unknown>)
    : undefined;
  if (!response.ok) throw describeTokenFailure(response.status, record, response);
  if (!record) throw new TokenError("rejected", `Token request failed (${response.status}): the answer was not JSON`, response.status);
  return record as TokenResponse;
}

export async function exchangeCode(
  endpoint: string,
  input: { code: string; verifier: string; redirectUri: string },
  signal?: AbortSignal,
): Promise<Credentials> {
  const token = await postTokenForm(
    endpoint,
    new URLSearchParams({
      grant_type: "authorization_code",
      client_id: clientProfile().clientId,
      redirect_uri: input.redirectUri,
      code: input.code,
      code_verifier: input.verifier,
    }),
    signal,
  );
  return credentialsFromToken(token);
}

export async function refreshToken(
  endpoint: string,
  refresh: string,
  signal?: AbortSignal,
): Promise<Credentials> {
  const token = await postTokenForm(
    endpoint,
    new URLSearchParams({
      grant_type: "refresh_token",
      client_id: clientProfile().clientId,
      refresh_token: refresh,
      // Keeps the device's recorded version current across extension updates.
      client_version: requestHeaders()["x-client-version"] ?? "",
    }),
    signal,
  );
  return credentialsFromToken(token);
}

/**
 * RFC 7009 revoke of the device's refresh token (public client: no
 * Authorization header). Best effort and never throws: the caller decides what
 * to tell the user. Returns true when the server answered 200.
 */
export async function revokeToken(
  endpoint: string,
  refresh: string,
  signal?: AbortSignal,
): Promise<boolean> {
  try {
    const response = await fetch(endpoint, {
      method: "POST",
      headers: requestHeaders({ accept: "application/json", "content-type": "application/x-www-form-urlencoded" }),
      body: new URLSearchParams({ token: refresh, token_type_hint: "refresh_token", client_id: clientProfile().clientId }),
      signal: withTimeout(signal, TOKEN_REQUEST_TIMEOUT_MS),
      redirect: "error",
    });
    await response.body?.cancel().catch(() => undefined);
    return response.ok;
  } catch {
    return false;
  }
}
