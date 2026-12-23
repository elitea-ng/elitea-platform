/**
 * Discovery document resolution for the Elitea native sign-in flow.
 *
 * The document (GET /.well-known/elitea-client) is the one source of the
 * issuer and the native authorization endpoints. A deployment with no
 * registered native client serves `native_auth: null` — the caller falls
 * back to PAT mode and makes no further requests.
 */
import { withTimeout } from "./api.ts";
import { clientProfile } from "./client-profile.ts";
import { requestHeaders } from "./headers.ts";
import { normalizeOrigin } from "./origin.ts";

/** Discovery is one small document; a deployment that does not answer in this long is down. */
const DISCOVERY_TIMEOUT_MS = 10_000;

export interface NativeAuthEndpoints {
  issuer: string;
  authorizationEndpoint: string;
  tokenEndpoint: string;
  revocationEndpoint: string;
  codeChallengeMethodsSupported: string[];
}

export interface Discovery {
  nativeAuth: NativeAuthEndpoints | null;
  clientContract?: string;
  serverVersion?: string;
  deploymentKind?: string;
  /** The lowest client version the deployment serves, per client id. */
  minClientVersion?: Record<string, string>;
}

/** Compare dotted numeric versions (a pre-release suffix is ignored). Negative: a < b. */
export function compareVersions(a: string, b: string): number {
  const parts = (v: string) => v.split(/[-+]/)[0].split(".").map((n) => Number.parseInt(n, 10) || 0);
  const pa = parts(a);
  const pb = parts(b);
  for (let i = 0; i < Math.max(pa.length, pb.length); i++) {
    const d = (pa[i] ?? 0) - (pb[i] ?? 0);
    if (d !== 0) return d;
  }
  return 0;
}

/** A message when this client is older than the deployment allows, else null. */
export function versionProblem(discovery: Discovery, clientId: string, current: string): string | null {
  const minimum = discovery.minClientVersion?.[clientId];
  if (!minimum || compareVersions(current, minimum) >= 0) return null;
  return `${clientProfile().productName} ${current} is older than this deployment allows (it needs ${minimum} or newer). Update it (${clientProfile().updateHint}), then sign in.`;
}

function minVersions(value: unknown): Record<string, string> | undefined {
  if (typeof value !== "object" || value === null || Array.isArray(value)) return undefined;
  const out: Record<string, string> = {};
  for (const [id, version] of Object.entries(value)) {
    if (typeof version === "string" && version.length > 0) out[id] = version;
  }
  return out;
}

export class DiscoveryError extends Error {
  constructor(message: string, readonly status?: number) {
    super(message);
    this.name = "DiscoveryError";
  }
}

function isAbsoluteUrl(value: unknown): value is string {
  if (typeof value !== "string" || value.length > 2048) return false;
  try {
    const url = new URL(value);
    return (url.protocol === "https:" || url.protocol === "http:") && url.hostname.length > 0;
  } catch {
    return false;
  }
}

/**
 * Fetch and validate the discovery document.
 *
 * Throws DiscoveryError on transport or validation failure; returns a
 * document with `nativeAuth: null` when no native client is registered.
 */
export async function fetchDiscovery(
  origin: string,
  signal?: AbortSignal,
): Promise<Discovery> {
  const url = `${normalizeOrigin(origin)}/.well-known/elitea-client`;
  let response: Response;
  try {
    response = await fetch(url, {
      headers: requestHeaders({ accept: "application/json" }),
      signal: withTimeout(signal, DISCOVERY_TIMEOUT_MS),
    });
  } catch {
    if (signal?.aborted) throw new Error("Discovery cancelled");
    throw new DiscoveryError(`Discovery request failed for ${origin} (no answer within ${DISCOVERY_TIMEOUT_MS / 1000}s or unreachable)`, undefined);
  }
  if (!response.ok) {
    throw new DiscoveryError(`Discovery request failed (${response.status})`, response.status);
  }
  let raw: unknown;
  try {
    raw = await response.json();
  } catch {
    throw new DiscoveryError("Discovery document is not valid JSON");
  }
  if (typeof raw !== "object" || raw === null || Array.isArray(raw)) {
    throw new DiscoveryError("Discovery document is not an object");
  }
  const data = raw as Record<string, unknown>;
  const nativeAuth = data.native_auth;
  if (nativeAuth === null || nativeAuth === undefined) {
    return { nativeAuth: null, minClientVersion: minVersions(data.min_client_version) };
  }
  if (typeof nativeAuth !== "object" || Array.isArray(nativeAuth)) {
    throw new DiscoveryError("native_auth is not an object");
  }
  const na = nativeAuth as Record<string, unknown>;
  const issuer = na.issuer;
  const authorizationEndpoint = na.authorization_endpoint;
  const tokenEndpoint = na.token_endpoint;
  const revocationEndpoint = na.revocation_endpoint;
  if (!isAbsoluteUrl(issuer) || !isAbsoluteUrl(authorizationEndpoint) || !isAbsoluteUrl(tokenEndpoint) || !isAbsoluteUrl(revocationEndpoint)) {
    throw new DiscoveryError("native_auth endpoints are not absolute URLs");
  }
  const methods = Array.isArray(na.code_challenge_methods_supported)
    ? na.code_challenge_methods_supported.filter((m): m is string => typeof m === "string")
    : [];
  if (!methods.includes("S256")) {
    throw new DiscoveryError("native_auth does not support S256 code challenge");
  }
  return {
    nativeAuth: {
      issuer: issuer as string,
      authorizationEndpoint: authorizationEndpoint as string,
      tokenEndpoint: tokenEndpoint as string,
      revocationEndpoint: revocationEndpoint as string,
      codeChallengeMethodsSupported: methods,
    },
    clientContract: typeof data.client_contract === "string" ? data.client_contract : undefined,
    serverVersion: typeof data.server_version === "string" ? data.server_version : undefined,
    deploymentKind: typeof data.deployment_kind === "string" ? data.deployment_kind : undefined,
    minClientVersion: minVersions(data.min_client_version),
  };
}
