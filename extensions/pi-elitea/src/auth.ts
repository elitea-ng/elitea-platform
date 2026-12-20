/**
 * Elitea native authorization flow and token exchange.
 *
 * One authorize + token exchange (RFC 8252) per sign-in; rotating refresh
 * tokens per family. The flow is deliberately minimal: the deployment's
 * browser sign-in runs, the code is exchanged once, and the token is never
 * logged.
 */
import type { OAuthCredentials } from "@earendil-works/pi-ai/oauth";
import { requestHeaders } from "./headers.ts";

/** Path the loopback callback server serves, registered without a port. */
export const CALLBACK_PATH = "/oauth/callback";
/** Expiry margin: keep tokens just short of expiry to avoid races. */
export const TOKEN_EXPIRY_SKEW_MS = 60_000;
/** Client id registered in the deployment (admin native_clients). */
export const CLIENT_ID = "pi-extension";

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
): OAuthCredentials {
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
  } as OAuthCredentials;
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
      signal,
    });
  } catch (error) {
    if (signal?.aborted) throw new Error("Login cancelled");
    throw error;
  }
  const text = await response.text();
  let data: unknown;
  try {
    data = JSON.parse(text);
  } catch {
    throw new Error(`Token request failed (${response.status})`);
  }
  if (!response.ok) {
    const error = typeof data === "object" && data !== null && "error" in data ? String((data as Record<string, unknown>).error) : "unknown_error";
    const description = typeof data === "object" && data !== null && "error_description" in data ? String((data as Record<string, unknown>).error_description) : undefined;
    throw new Error(`Token request failed (${response.status}): ${error}${description ? `: ${description}` : ""}`);
  }
  return (data ?? {}) as TokenResponse;
}

export async function exchangeCode(
  endpoint: string,
  input: { code: string; verifier: string; redirectUri: string },
  signal?: AbortSignal,
): Promise<OAuthCredentials> {
  const token = await postTokenForm(
    endpoint,
    new URLSearchParams({
      grant_type: "authorization_code",
      client_id: CLIENT_ID,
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
): Promise<OAuthCredentials> {
  const token = await postTokenForm(
    endpoint,
    new URLSearchParams({
      grant_type: "refresh_token",
      client_id: CLIENT_ID,
      refresh_token: refresh,
    }),
    signal,
  );
  return credentialsFromToken(token);
}
