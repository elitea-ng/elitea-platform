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
import { chmod, mkdir, readFile, writeFile } from "node:fs/promises";
import { dirname, join } from "node:path";
import { CLIENT_ID, CLIENT_VERSION } from "./profile.ts";
import { requestHeaders } from "./core/headers.ts";
import { ApiClient, withTimeout } from "./core/api.ts";
import { DiscoveryError, fetchDiscovery, versionProblem, type Discovery } from "./core/discovery.ts";
import { CALLBACK_PATH, TokenError, registrationHint, exchangeCode, refreshToken } from "./core/auth.ts";
import { CLIENT_SESSION_HEADER, NO_SESSION } from "./client-session.ts";
import { resolveConfigValue } from "./config-value.ts";
import { catalogueRow, readCatalogue, reasoningControl, registerThinkingNotice, toPiModel, type CatalogueItem, type ChatModelConfig, type ReasoningControl } from "./models.ts";
import { generatePkce, generateState } from "./core/pkce.ts";
import { startLoopbackCallback, type LoopbackCallback } from "./core/loopback.ts";
import { isSafe } from "./core/safe-text.ts";

/** The extension's own version, sent as X-Client-Version on every request. */
export { CLIENT_VERSION };

interface EliteaConfig {
  /** models.json `elitea` entry (canonical). */
  entry?: {
    baseUrl?: string;
    apiKey?: string;
    api?: string;
    name?: string;
    discoverModels?: boolean;
  };
  /** Deployment origin from env, then models.json, then the one typed at sign-in. */
  origin?: string;
  /** Gateway base URL from models.json (the /llm/v1 path). */
  baseUrl?: string;
  /** PAT from env, or the models.json value resolved the way Pi resolves it. */
  apiKey?: string;
  /** The models.json apiKey is a `!command` (Pi runs it; the extension does not). */
  apiKeyIsCommand?: boolean;
  /** The models.json apiKey references environment variables that are not set. */
  apiKeyMissingEnv?: string[];
}

/** How long a browser sign-in may stay open before the extension gives up (the server's authorization TTL). */
export const LOGIN_TIMEOUT_MS = 5 * 60_000;
/** Timeout for the model-list request. */
const MODEL_LIST_TIMEOUT_MS = 15_000;

export const LOGIN_TIMEOUT_MESSAGE =
  `Browser sign-in did not complete. If the browser showed "This app is not registered", ${registrationHint()}. ` +
  "Or skip the browser: set ELITEA_API_KEY to a personal access token and run /login elitea again.";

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

/** The origin the person typed at sign-in: without it every later session would ask for it again, or fail. */
function deploymentFile(agentDir: string): string {
  return join(agentDir, "extensions", "pi-elitea", "deployment.json");
}

/** An http(s) origin with an optional path prefix, without a trailing slash; undefined for anything else. */
export function normalizeOrigin(value: string | undefined): string | undefined {
  const text = value?.trim().replace(/\/+$/, "");
  if (!text) return undefined;
  try {
    const url = new URL(text);
    return url.protocol === "https:" || url.protocol === "http:" ? text : undefined;
  } catch {
    return undefined;
  }
}

async function savedOrigin(agentDir: string): Promise<string | undefined> {
  try {
    const saved = JSON.parse(await readFile(deploymentFile(agentDir), "utf8")) as { origin?: unknown };
    return typeof saved.origin === "string" ? normalizeOrigin(saved.origin) : undefined;
  } catch {
    return undefined;
  }
}

async function saveOrigin(agentDir: string, origin: string): Promise<void> {
  const file = deploymentFile(agentDir);
  await mkdir(dirname(file), { recursive: true, mode: 0o700 });
  await writeFile(file, JSON.stringify({ origin }), { encoding: "utf8", mode: 0o600 });
  await chmod(file, 0o600);
}

/** Why no deployment is known, for the person. */
export function noDeployment(): string {
  return process.env.ELITEA_ORIGIN?.trim()
    ? "ELITEA_ORIGIN is not an address. Set it to an address such as https://elitea.example.com."
    : "No Elitea deployment is configured. Set ELITEA_ORIGIN or add the elitea provider to ~/.pi/agent/models.json.";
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
  const named = process.env.ELITEA_ORIGIN?.trim();
  // A variable that is set and wrong names no deployment. Another address would get this one's token.
  const origin = named ? normalizeOrigin(named) : originOf(entry?.baseUrl) ?? await savedOrigin(agentDir);
  let apiKey = process.env.ELITEA_API_KEY || undefined;
  let apiKeyIsCommand = false;
  let apiKeyMissingEnv: string[] | undefined;
  if (!apiKey && typeof entry?.apiKey === "string" && entry.apiKey.length > 0) {
    // `$NAME`, `${NAME}` and `!command` are references in Pi's own config;
    // storing the text itself as the credential would send it as the bearer.
    const resolved = resolveConfigValue(entry.apiKey);
    if (resolved.kind === "literal" || resolved.kind === "env") apiKey = resolved.value;
    else if (resolved.kind === "command") apiKeyIsCommand = true;
    else apiKeyMissingEnv = resolved.names;
  }
  return { entry, origin, baseUrl: entry?.baseUrl, apiKey, apiKeyIsCommand, apiKeyMissingEnv };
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

interface ExtensionState {
  /** The discovery document the login used, cached across refresh calls. */
  discovery?: Discovery;
  /** In-process last-success model list (offline fallback). */
  lastModels?: { origin: string | undefined; models: ChatModelConfig[] };
  /** The last catalogue that was read, so one failed read does not change a model's limits. */
  catalogue?: { origin: string; items: CatalogueItem[] };
}

export function createExtension({ getAgentDir, loginTimeoutMs = LOGIN_TIMEOUT_MS }: { getAgentDir: () => string; loginTimeoutMs?: number }) {
  const state: ExtensionState = {};

  async function resolveOrigin(
    callbacks: OAuthLoginCallbacks | undefined,
    config: EliteaConfig,
  ): Promise<string | undefined> {
    if (config.origin) return config.origin;
    if (process.env.ELITEA_ORIGIN?.trim()) throw new Error(noDeployment());
    // No origin configured — ask the user once (only in the interactive flow).
    if (!callbacks) return undefined;
    const origin = await callbacks.onPrompt({
      message: "Enter your Elitea deployment origin:",
      placeholder: "https://elitea.example.com",
    });
    if (origin.trim() === "") return undefined;
    const valid = normalizeOrigin(origin);
    if (!valid) throw new Error("The deployment origin must be an address such as https://elitea.example.com");
    return valid;
  }

  async function login(callbacks: OAuthLoginCallbacks): Promise<OAuthCredentials> {
    const configured = (await readEliteaConfig(getAgentDir())).origin;
    let typed: string | undefined;
    const credentials = await signIn(callbacks, (origin) => { typed = origin; });
    // The person may be another one. An empty list also keeps Pi's saved one out until the next refresh.
    state.lastModels = { origin: configured ?? typed, models: [] };
    // Kept only after a sign-in that worked.
    if (configured === undefined && typed !== undefined) await saveOrigin(getAgentDir(), typed);
    return credentials;
  }

  async function signIn(callbacks: OAuthLoginCallbacks, onOrigin: (origin: string) => void): Promise<OAuthCredentials> {
    const signal = callbacks.signal;
    const config = await readEliteaConfig(getAgentDir());
    const origin = await resolveOrigin(callbacks, config);
    if (!origin) {
      throw new Error(
        noDeployment(),
      );
    }

    onOrigin(origin);
    const patCredential = (pat: string) => ({ access: pat, refresh: "", expires: Number.MAX_SAFE_INTEGER }) as OAuthCredentials;

    let discovery: Discovery;
    try {
      discovery = await fetchDiscovery(origin, signal);
    } catch (error) {
      // A configured PAT does not need the browser flow: a deployment that
      // does not answer discovery must not block it.
      if (config.apiKey && error instanceof DiscoveryError) return patCredential(config.apiKey);
      throw error;
    }
    state.discovery = discovery;

    if (!discovery.nativeAuth) {
      // PAT-only deployment: no native client registered.
      if (config.apiKeyIsCommand) {
        throw new Error(
          "The elitea apiKey in models.json is a !command. Pi runs it itself whenever you are not signed in, so /login is not needed; " +
          "to sign in with a stored token instead, set ELITEA_API_KEY to the token and run /login elitea again.",
        );
      }
      if (config.apiKeyMissingEnv) {
        throw new Error(
          `The elitea apiKey in models.json refers to ${config.apiKeyMissingEnv.map((n) => `$${n}`).join(", ")}, which is not set. Set it, or set ELITEA_API_KEY.`,
        );
      }
      const pat = config.apiKey ?? await callbacks.onPrompt({
        message: "Enter your Elitea personal access token:",
        placeholder: "elitea_pat_…",
      });
      if (pat) return patCredential(pat);
      throw new Error(
        "No native client is registered on this deployment and no PAT is configured. Set ELITEA_API_KEY or add an apiKey to the elitea provider in ~/.pi/agent/models.json.",
      );
    }

    // Say "update" before opening a browser the token endpoint would answer 426.
    const outdated = versionProblem(discovery, CLIENT_ID, CLIENT_VERSION);
    if (outdated) throw new Error(outdated);

    const nativeAuth = discovery.nativeAuth;
    const stateValue = generateState();
    const { verifier, challenge } = generatePkce();

    // Exchange the code with the token endpoint, and serve a success page to
    // the browser. The exchange happens inside the callback because the
    // browser must not see the token; the caller below re-exchanges the code
    // when the manual-paste path wins.
    let loopback!: LoopbackCallback;
    let deadline: ReturnType<typeof setTimeout> | undefined;
    loopback = await startLoopbackCallback({
      // The deadline bounds waiting for the browser; once the callback has
      // arrived the code exchange has its own request timeout.
      onClaim: () => clearTimeout(deadline),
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
      instructions:
        "Continue in your browser. If the browser is on another machine, paste the final redirect URL here. " +
        `If the browser says this app is not registered, ${registrationHint()}.`,
    });

    // Race the browser callback against a manual paste; either path wins.
    type Winner =
      | { kind: "callback"; value: unknown }
      | { kind: "manual"; input: string }
      | { kind: "cancelled" }
      | { kind: "error"; error: unknown };

    const racers: Promise<Winner>[] = [
      loopback.wait().then(
        (value): Winner => ({ kind: "callback", value }),
        (error): Winner => ({ kind: "error", error }),
      ),
    ];
    // Pi gives no way to close its paste prompt from here; an input that
    // arrives after another outcome is ignored.
    let finished = false;
    if (callbacks.onManualCodeInput) {
      racers.push(
        callbacks.onManualCodeInput()
          .then((input): Winner => (finished ? { kind: "cancelled" } : { kind: "manual", input }))
          .catch((): Winner => ({ kind: "cancelled" })),
      );
    }
    // Nothing else ends a sign-in whose browser never reaches the loopback
    // (unregistered client, blocked browser): give up with the reason.
    racers.push(new Promise<Winner>((resolve) => {
      deadline = setTimeout(() => resolve({ kind: "error", error: new Error(LOGIN_TIMEOUT_MESSAGE) }), loginTimeoutMs);
    }));

    let winner: Winner;
    try {
      winner = await Promise.race(racers);
    } finally {
      finished = true;
      clearTimeout(deadline);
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
    if (parsed.iss === undefined || parsed.state === undefined) {
      throw new Error("Paste the full redirect URL from the browser's address bar (it carries the state and issuer the sign-in checks).");
    }
    if (parsed.iss !== nativeAuth.issuer) throw new Error("Sign-in issuer mismatch");
    if (parsed.state !== stateValue) throw new Error("Sign-in state mismatch");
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
      if (!config.origin) throw new Error(noDeployment());
      try {
        discovery = await fetchDiscovery(config.origin, signal);
      } catch (error) {
        // The deployment did not answer: the stored sign-in is not at fault.
        if (error instanceof DiscoveryError) {
          throw new TokenError("transient", `Could not reach ${config.origin} to refresh the Elitea sign-in. Try again shortly; your sign-in is kept.`);
        }
        throw error;
      }
      state.discovery = discovery;
    }
    if (!discovery?.nativeAuth) {
      throw new Error("This deployment no longer offers browser sign-in. Run /login elitea to use a personal access token.");
    }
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

  /** The model catalogue. The models still work without it, so a failure is not an error here. */
  async function readMetadata(token: string | null, signal?: AbortSignal): Promise<CatalogueItem[]> {
    const { origin } = await readEliteaConfig(getAgentDir());
    if (!origin || !token) return [];
    try {
      const items = await readCatalogue(new ApiClient(origin, async () => token, { getRetries: 1 }), signal);
      state.catalogue = { origin, items };
      return items;
    } catch {
      return state.catalogue?.origin === origin ? state.catalogue.items : [];
    }
  }

  function controlOf(modelId: string): ReasoningControl | null {
    return reasoningControl(catalogueRow(state.catalogue?.items ?? [], modelId));
  }

  /** The last list, but only when it was read from the deployment that is configured now. */
  async function inMemory(): Promise<ChatModelConfig[] | undefined> {
    if (!state.lastModels) return undefined;
    return state.lastModels.origin === (await readEliteaConfig(getAgentDir())).origin ? state.lastModels.models : undefined;
  }

  /** The list Pi saved, but only when it is of the configured deployment: Pi sends the bearer to a model's address. */
  async function cachedModels(context: RefreshModelsContext): Promise<ProviderModelConfig[]> {
    const origin = originOf((await readEliteaConfig(getAgentDir())).origin);
    if (!origin) return [];
    return (context.stored?.models ?? []).filter((model) => originOf(model.baseUrl) === origin && typeof model.api === "string") as ProviderModelConfig[];
  }

  async function refreshModels(context: RefreshModelsContext): Promise<ProviderModelConfig[]> {
    // Pi runs this step after every login and before every network refresh. An error here fails the
    // login message and stops the refresh, so "nothing cached yet" is an empty list.
    if (!context.allowNetwork) return await inMemory() ?? await cachedModels(context);
    const baseUrl = await resolveBaseUrl(context.signal);
    if (!baseUrl) {
      // Nothing configured — keep the in-process list or fail closed.
      const last = await inMemory();
      if (last && last.length > 0) return last;
      throw new Error("No Elitea baseUrl is configured");
    }
    const credential = context.credential;
    const token = credential?.type === "oauth" ? credential.access : credential?.type === "api_key" ? credential.key : undefined;
    const headers: Record<string, string> = token ? { Authorization: `Bearer ${token}` } : {};
    const cataloguePromise = readMetadata(token ?? null, context.signal);

    const response = await fetch(`${baseUrl.replace(/\/+$/, "")}/models`, {
      headers: requestHeaders({ ...headers, accept: "application/json" }),
      signal: withTimeout(context.signal, MODEL_LIST_TIMEOUT_MS),
    });
    if (!response.ok) {
      throw new Error(`Model discovery failed (${response.status})`);
    }
    const raw = (await response.json()) as { data?: unknown } | unknown[];
    const list = Array.isArray(raw) ? raw : Array.isArray((raw as { data?: unknown })?.data) ? (raw as { data: unknown[] }).data : [];
    const items = await cataloguePromise;
    const models = list
      .filter((item): item is Record<string, unknown> => typeof item === "object" && item !== null)
      .filter((item) => typeof item.id === "string" && item.id.length > 0 && item.id.length <= 300 && isSafe(item.id))
      // Never an address from the list: Pi would send the bearer there.
      .map((item) => toPiModel(item.id as string, typeof item.name === "string" ? item.name : item.id as string, baseUrl, items));
    if (models.length === 0) {
      // An empty list must not clear the previously registered models — keep
      // the last successful list (pi-models-discovery's rule).
      const last = await inMemory();
      if (last && last.length > 0) return last;
      throw new Error("Model discovery returned no models");
    }
    state.lastModels = { origin: (await readEliteaConfig(getAgentDir())).origin, models };
    // For the next start of Pi. The models work without it.
    await context.publish({ persist: { models: models.map((model) => ({ ...model, provider: "elitea" })) as never, checkedAt: Date.now() } }).catch(() => false);
    return models;
  }

  return { login, refresh, getApiKey, refreshModels, controlOf };
}

export function registerElitea(pi: ExtensionAPI, getAgentDir: () => string): void {
  const extension = createExtension({ getAgentDir });
  pi.registerProvider("elitea", {
    name: "Elitea",
    // The gateway's version gate judges the client on these calls too.
    headers: { "X-Client-Version": CLIENT_VERSION, [CLIENT_SESSION_HEADER]: NO_SESSION },
    oauth: {
      name: "Elitea",
      login: (callbacks) => extension.login(callbacks),
      refreshToken: (credentials, signal) => extension.refresh(credentials, signal),
      getApiKey: (credentials) => extension.getApiKey(credentials),
    },
    refreshModels: (context) => extension.refreshModels(context),
  });
  registerThinkingNotice(pi, extension.controlOf);
}
