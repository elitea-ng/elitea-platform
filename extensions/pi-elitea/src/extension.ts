/**
 * Elitea native sign-in and model discovery for Pi.
 *
 * One closure over the whole extension: the login flow (RFC 8252 browser
 * sign-in with PAT fallback), token refresh (rotating refresh tokens) and
 * automatic model discovery (the gateway's {baseUrl}/models, with an
 * in-process last-success cache as the offline fallback).
 */
import type { ExtensionAPI, ProviderModelConfig } from "@earendil-works/pi-coding-agent";
import type { RefreshModelsContext } from "@earendil-works/pi-ai";
import type { OAuthCredentials, OAuthLoginCallbacks } from "@earendil-works/pi-ai/oauth";
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { requestHeaders } from "./headers.ts";
import { fetchDiscovery, type Discovery } from "./discovery.ts";
import { CALLBACK_PATH, CLIENT_ID, credentialsFromToken, exchangeCode, refreshToken } from "./auth.ts";
import { generatePkce, generateState } from "./pkce.ts";
import { startLoopbackCallback, type LoopbackCallback } from "./loopback.ts";

/** The extension's own version, sent as X-Client-Version on every request. */
export const CLIENT_VERSION = requestHeaders()["x-client-version"] ?? "0.0.0";

interface EliteaConfig {
  /** models.json `elitea` entry (canonical). */
  entry?: {
    baseUrl?: string;
    apiKey?: string;
    api?: string;
    name?: string;
    discoverModels?: boolean;
  };
  /** Deployment origin from env, then models.json. */
  origin?: string;
  /** Gateway base URL from models.json (the /llm/v1 path). */
  baseUrl?: string;
  /** PAT from env or models.json. */
  apiKey?: string;
}

function stripJsonComments(text: string): string {
  // Mirrors pi's own JSON-with-comments parser: drop // comments and trailing
  // commas outside string literals.
  return text
    .replace(/"(?:\\.|[^"\\])*"|\/\/[^\n]*/g, (m) => (m[0] === '"' ? m : ""))
    .replace(/"(?:\\.|[^"\\])*"|,(\s*[}\]])/g, (m, tail) => (tail ? tail : m[0] === '"' ? m : ""));
}

function platform(): string {
  switch (process.platform) {
    case "darwin": return "macos";
    case "win32": return "windows";
    case "linux": return "linux";
    default: return "other";
  }
}

function deviceName(): string {
  const os = platform();
  const label = os === "macos" ? "macOS" : os === "windows" ? "Windows" : os === "linux" ? "Linux" : "Other";
  return `Pi on ${label}`.slice(0, 64);
}

function originOf(baseUrl: string | undefined): string | undefined {
  if (!baseUrl) return undefined;
  try {
    return new URL(baseUrl).origin;
  } catch {
    return undefined;
  }
}

export async function readEliteaConfig(agentDir: string): Promise<EliteaConfig> {
  let entry: EliteaConfig["entry"];
  try {
    const content = await readFile(join(agentDir, "models.json"), "utf8");
    const parsed = JSON.parse(stripJsonComments(content.replace(/^\uFEFF/, ""))) as {
      providers?: Record<string, EliteaConfig["entry"]>;
    };
    const providers = parsed?.providers;
    if (providers && typeof providers === "object") {
      entry = providers.elitea;
    }
  } catch {
    entry = undefined;
  }
  const envOrigin = process.env.ELITEA_ORIGIN;
  const origin = envOrigin ?? originOf(entry?.baseUrl);
  const apiKey = process.env.ELITEA_API_KEY ?? entry?.apiKey;
  return { entry, origin, baseUrl: entry?.baseUrl, apiKey };
}

/** Parse a pasted callback URL or bare code; validates state when present. */
export function parsePastedCallback(input: string): { code?: string; state?: string; iss?: string } {
  const value = input.trim();
  if (!value) return {};
  try {
    const url = new URL(value);
    const error = url.searchParams.get("error");
    if (error) throw new Error(`Elitea authorization failed: ${url.searchParams.get("error_description") ?? error}`);
    return {
      code: url.searchParams.get("code") ?? undefined,
      state: url.searchParams.get("state") ?? undefined,
      iss: url.searchParams.get("iss") ?? undefined,
    };
  } catch (error) {
    if (error instanceof Error && error.message.startsWith("Elitea authorization failed:")) throw error;
    // not a URL — fall through to the bare-code path
  }
  if (value.includes("#")) {
    const [code, state] = value.split("#", 2);
    return { code: code?.trim(), state: state?.trim() };
  }
  if (value.includes("code=")) {
    const params = new URLSearchParams(value);
    return { code: params.get("code") ?? undefined, state: params.get("state") ?? undefined };
  }
  return { code: value };
}

export interface EliteaChatModelConfig {
  type: "chat";
  id: string;
  name: string;
  api: string;
  baseUrl?: string;
  reasoning: boolean;
  input: ("text" | "image")[];
  cost: { input: number; output: number; cacheRead: number; cacheWrite: number };
  contextWindow: number;
  maxTokens: number;
}

interface ExtensionState {
  /** The discovery document the login used, cached across refresh calls. */
  discovery?: Discovery;
  /** In-process last-success model list (offline fallback). */
  lastModels?: EliteaChatModelConfig[];
}

export function createExtension({ getAgentDir }: { getAgentDir: () => string }) {
  const state: ExtensionState = {};

  async function resolveOrigin(
    callbacks: OAuthLoginCallbacks | undefined,
    config: EliteaConfig,
  ): Promise<string | undefined> {
    if (config.origin) return config.origin;
    // No origin configured — ask the user once (only in the interactive flow).
    if (!callbacks) return undefined;
    const origin = await callbacks.onPrompt({
      message: "Enter your Elitea deployment origin:",
      placeholder: "https://elitea.example.com",
    });
    return origin.trim() || undefined;
  }

  async function login(callbacks: OAuthLoginCallbacks): Promise<OAuthCredentials> {
    const signal = callbacks.signal;
    const config = await readEliteaConfig(getAgentDir());
    const origin = await resolveOrigin(callbacks, config);
    if (!origin) {
      throw new Error(
        "No Elitea deployment is configured. Set ELITEA_ORIGIN or add the elitea provider to ~/.pi/agent/models.json.",
      );
    }

    const discovery = await fetchDiscovery(origin, signal);
    state.discovery = discovery;

    if (!discovery.nativeAuth) {
      // PAT-only deployment: no native client registered.
      const pat = config.apiKey ?? await callbacks.onPrompt({
        message: "Enter your Elitea personal access token:",
        placeholder: "elitea_pat_…",
      });
      if (pat) {
        return { access: pat, refresh: "", expires: Number.MAX_SAFE_INTEGER } as OAuthCredentials;
      }
      throw new Error(
        "No native client is registered on this deployment and no PAT is configured. Set ELITEA_API_KEY or add an apiKey to the elitea provider in ~/.pi/agent/models.json.",
      );
    }

    const nativeAuth = discovery.nativeAuth;
    const stateValue = generateState();
    const { verifier, challenge } = generatePkce();

    // Exchange the code with the token endpoint, and serve a success page to
    // the browser. The exchange happens inside the callback because the
    // browser must not see the token; the caller below re-exchanges the code
    // when the manual-paste path wins.
    let loopback!: LoopbackCallback;
    loopback = await startLoopbackCallback({
      path: CALLBACK_PATH,
      state: stateValue,
      issuer: nativeAuth.issuer,
      signal,
      complete: async (code) => {
        const credential = await exchangeCode(
          nativeAuth.tokenEndpoint,
          { code, verifier, redirectUri: loopback.redirectUri },
          signal,
        );
        return credential;
      },
    });

    const url = new URL(nativeAuth.authorizationEndpoint);
    url.search = new URLSearchParams({
      response_type: "code",
      client_id: CLIENT_ID,
      redirect_uri: loopback.redirectUri,
      code_challenge: challenge,
      code_challenge_method: "S256",
      state: stateValue,
      device_name: deviceName(),
      platform: platform(),
      client_version: requestHeaders()["x-client-version"] ?? "0.0.0",
    }).toString();

    callbacks.onAuth({
      url: url.toString(),
      instructions: "Continue in your browser. If the browser is on another machine, paste the final redirect URL here.",
    });

    // Race the browser callback against a manual paste; either path wins.
    type Winner =
      | { kind: "callback"; value: unknown }
      | { kind: "manual"; input: string }
      | { kind: "cancelled" }
      | { kind: "error"; error: unknown };

    const manualPromise = callbacks.onManualCodeInput?.()
      .then((input): Winner => ({ kind: "manual", input }))
      .catch((): Winner => ({ kind: "cancelled" }));
    const loopbackPromise = loopback.wait().then(
      (value): Winner => ({ kind: "callback", value }),
      (error): Winner => ({ kind: "error", error }),
    );

    let winner: Winner;
    try {
      winner = await Promise.race([
        loopbackPromise,
        manualPromise as Promise<Winner>,
      ]);
    } finally {
      loopback.close();
    }

    if (winner.kind === "error") {
      const error = winner.error instanceof Error ? winner.error : new Error(String(winner.error));
      throw error;
    }
    if (winner.kind === "cancelled") throw new Error("Login cancelled");

    if (winner.kind === "callback") {
      // The browser path won; the wait already exchanged the code inside
      // loopback.complete() and serves the success page.
      if (winner.value === undefined) throw new Error("Login cancelled");
      return winner.value as OAuthCredentials;
    }

    const parsed = parsePastedCallback(winner.input);
    if (parsed.iss === undefined || parsed.iss !== nativeAuth.issuer) {
      throw new Error("Sign-in issuer mismatch");
    }
    if (parsed.state !== undefined && parsed.state !== stateValue) {
      throw new Error("Sign-in state mismatch");
    }
    if (!parsed.code) throw new Error("Missing authorization code");

    return exchangeCode(
      nativeAuth.tokenEndpoint,
      { code: parsed.code, verifier, redirectUri: loopback.redirectUri },
      signal,
    );
  }

  async function refresh(credentials: OAuthCredentials, signal: AbortSignal): Promise<OAuthCredentials> {
    if (typeof credentials.refresh !== "string" || credentials.refresh.length === 0) {
      throw new Error("No refresh token stored for the Elitea native sign-in");
    }
    let discovery = state.discovery;
    if (!discovery) {
      const config = await readEliteaConfig(getAgentDir());
      if (!config.origin) throw new Error("No Elitea deployment is configured");
      discovery = await fetchDiscovery(config.origin, signal);
      state.discovery = discovery;
    }
    if (!discovery?.nativeAuth) throw new Error("No native client is registered on this deployment");
    return refreshToken(discovery.nativeAuth.tokenEndpoint, credentials.refresh, signal);
  }

  function getApiKey(credentials: OAuthCredentials): string {
    return credentials.access;
  }

  async function resolveBaseUrl(signal?: AbortSignal): Promise<string | undefined> {
    const config = await readEliteaConfig(getAgentDir());
    if (config.baseUrl) return config.baseUrl;
    // The models.json baseUrl is canonical; when it is absent, the extension
    // appends the default gateway path to the discovery issuer — never a
    // second origin.
    const origin = config.origin;
    if (!origin) return undefined;
    const discovery = state.discovery ?? await fetchDiscovery(origin, signal).catch(() => undefined);
    if (discovery?.nativeAuth) {
      return `${discovery.nativeAuth.issuer.replace(/\/+$/, "")}/llm/v1`;
    }
    return `${origin.replace(/\/+$/, "")}/llm/v1`;
  }

  async function refreshModels(context: RefreshModelsContext): Promise<ProviderModelConfig[]> {
    if (!context.allowNetwork) {
      if (state.lastModels && state.lastModels.length > 0) return state.lastModels;
      throw new Error("No Elitea model list is available offline");
    }
    const baseUrl = await resolveBaseUrl(context.signal);
    if (!baseUrl) {
      // Nothing configured — keep the in-process list or fail closed.
      if (state.lastModels && state.lastModels.length > 0) return state.lastModels;
      throw new Error("No Elitea baseUrl is configured");
    }
    const credential = context.credential;
    const headers: Record<string, string> = {};
    if (credential?.type === "oauth" && credential.access) {
      headers.Authorization = `Bearer ${credential.access}`;
    } else if (credential?.type === "api_key" && credential.key) {
      headers.Authorization = `Bearer ${credential.key}`;
    }

    const response = await fetch(`${baseUrl.replace(/\/+$/, "")}/models`, {
      headers: requestHeaders({ ...headers, accept: "application/json" }),
      signal: context.signal,
    });
    if (!response.ok) {
      throw new Error(`Model discovery failed (${response.status})`);
    }
    const raw = (await response.json()) as { data?: unknown } | unknown[];
    const list = Array.isArray(raw) ? raw : Array.isArray((raw as { data?: unknown })?.data) ? (raw as { data: unknown[] }).data : [];
    const models: EliteaChatModelConfig[] = list
      .filter((item): item is Record<string, unknown> => typeof item === "object" && item !== null)
      .map((item): EliteaChatModelConfig => {
        const rawId = typeof item.id === "string" ? item.id : "";
        const rawName = typeof item.name === "string" ? item.name : typeof item.id === "string" ? item.id : "";
        return {
          type: "chat",
          id: rawId,
          name: rawName,
          api: "openai-responses",
          baseUrl: (typeof item.baseUrl === "string" ? item.baseUrl : undefined) ?? baseUrl,
          reasoning: typeof item.reasoning === "boolean" ? item.reasoning : false,
          input: ["text"] as ("text" | "image")[],
          cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
          contextWindow: typeof item.contextWindow === "number" ? item.contextWindow : 128000,
          maxTokens: typeof item.maxTokens === "number" ? item.maxTokens : 16384,
        };
      })
      .filter((model) => model.id.length > 0);
    if (models.length === 0) {
      // An empty list must not clear the previously registered models — keep
      // the last successful list (pi-models-discovery's rule).
      if (state.lastModels && state.lastModels.length > 0) return state.lastModels;
      throw new Error("Model discovery returned no models");
    }
    state.lastModels = models;
    return models;
  }

  return { login, refresh, getApiKey, refreshModels };
}

export function registerElitea(pi: ExtensionAPI, getAgentDir: () => string): void {
  const extension = createExtension({ getAgentDir });
  pi.registerProvider("elitea", {
    name: "Elitea",
    oauth: {
      name: "Elitea",
      login: (callbacks) => extension.login(callbacks),
      refreshToken: (credentials, signal) => extension.refresh(credentials, signal),
      getApiKey: (credentials) => extension.getApiKey(credentials),
    },
    refreshModels: (context) => extension.refreshModels(context),
  });
}
