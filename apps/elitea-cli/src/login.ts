/** `elitea login`, `elitea logout`: the browser sign-in and its end. */
import { hostname } from "node:os";
import { ApiClient } from "./core/api.ts";
import { CALLBACK_PATH, exchangeCode, registrationHint, revokeToken, type Credentials } from "./core/auth.ts";
import { fetchDiscovery, versionProblem } from "./core/discovery.ts";
import { startLoopbackCallback, type LoopbackCallback } from "./core/loopback.ts";
import { generatePkce, generateState } from "./core/pkce.ts";
import { requestHeaders } from "./core/headers.ts";
import { safeLine } from "./core/safe-text.ts";
import { normalizeOrigin } from "./core/origin.ts";
import { FileTokenStore } from "./core/token-store.ts";
import { TokenSession } from "./core/session.ts";
import { EXIT, NO_BROWSER_SIGN_IN, SignInError, Unsupported, failureOf } from "./failure.ts";
import { storeOf } from "./connection.ts";
import { apiKeyOf } from "./secrets.ts";
import type { Runtime } from "./io.ts";
import { UsageError, namedOrigin } from "./paths.ts";
import { codeFromPasted } from "./paste.ts";
import { CLIENT_ID, CLIENT_VERSION } from "./profile.ts";
import { json } from "./output.ts";

const LOGIN_TIMEOUT_MS = 5 * 60_000;

function platformName(): string {
  switch (process.platform) {
    case "darwin": return "macos";
    case "win32": return "windows";
    case "linux": return "linux";
    default: return "other";
  }
}

/** The name the person sees in the list of their devices: 1 to 64 bytes, no control characters. */
export function deviceName(host = hostname()): string {
  const clean = host.replace(/[^\w.-]/g, "").slice(0, 40);
  return `elitea-cli${clean ? ` on ${clean}` : ""}`;
}

type Winner =
  | { kind: "callback"; value: unknown }
  | { kind: "manual"; code: string }
  | { kind: "error"; error: unknown };

export async function login(rt: Runtime, options: { url?: string; noBrowser: boolean; json: boolean }): Promise<number> {
  if (apiKeyOf(rt.env) !== undefined) throw new UsageError("ELITEA_API_KEY is set, so every command uses that key and a sign-in is not needed. Unset it to sign in with the browser.");
  const store = storeOf(rt);
  const origin = namedOrigin(options.url, rt.env) ?? (await store.read())?.origin;
  if (!origin) throw new UsageError("elitea login needs the address of your deployment: elitea login --url https://elitea.example.com (or set ELITEA_URL)");
  const target = normalizeOrigin(origin);

  const discovery = await fetchDiscovery(target, rt.signal);
  if (!discovery.nativeAuth) {
    throw new Unsupported(`${target}: ${NO_BROWSER_SIGN_IN}`);
  }
  const outdated = versionProblem(discovery, CLIENT_ID, CLIENT_VERSION);
  if (outdated) throw new Unsupported(outdated);

  const na = discovery.nativeAuth;
  for (const endpoint of [na.authorizationEndpoint, na.tokenEndpoint, na.revocationEndpoint]) sameDeployment(target, endpoint);
  const state = generateState();
  const { verifier, challenge } = generatePkce();
  const timeoutMs = rt.loginTimeoutMs ?? LOGIN_TIMEOUT_MS;

  let deadline: ReturnType<typeof setTimeout> | undefined;
  let loopback!: LoopbackCallback;
  loopback = await startLoopbackCallback({
    path: CALLBACK_PATH,
    state,
    issuer: na.issuer,
    signal: rt.signal,
    onClaim: () => clearTimeout(deadline),
    complete: (code) => exchangeCode(na.tokenEndpoint, { code, verifier, redirectUri: loopback.redirectUri }, rt.signal),
  });

  const authorize = new URL(na.authorizationEndpoint);
  authorize.search = new URLSearchParams({
    response_type: "code",
    client_id: CLIENT_ID,
    redirect_uri: loopback.redirectUri,
    code_challenge: challenge,
    code_challenge_method: "S256",
    state,
    device_name: deviceName(),
    platform: platformName(),
    client_version: requestHeaders()["x-client-version"] ?? CLIENT_VERSION,
  }).toString();

  const paste = new AbortController();
  let winner: Winner;
  try {
    rt.io.err(`Sign in to ${target} in your browser:\n\n  ${authorize.toString()}\n\n`);
    if (options.noBrowser) {
      rt.io.err("Open the address on any machine. If the page after sign-in cannot be reached (an SSH session), copy the whole address from the browser's address bar and paste it here:\n> ");
    } else if (await rt.openBrowser(authorize.toString())) {
      rt.io.err("Waiting for the browser. If it did not open, use the address above.\n");
    } else {
      rt.io.err("The browser could not be opened. Use the address above, or run again with --no-browser to paste the result.\n");
    }

    const racers: Promise<Winner>[] = [
      loopback.wait().then(
        (value): Winner => ({ kind: "callback", value }),
        (error): Winner => ({ kind: "error", error }),
      ),
      new Promise<Winner>((resolve) => {
        deadline = setTimeout(() => resolve({
          kind: "error",
          error: new SignInError(`The sign-in was not completed in ${Math.round(timeoutMs / 60_000)} minutes. If the browser said that this app is not registered, ${registrationHint()}.`),
        }), timeoutMs);
      }),
    ];
    if (options.noBrowser) {
      racers.push(new Promise<Winner>((resolve) => {
        // A mistyped paste is said and asked for again; the loopback and the deadline stay open.
        void (async () => {
          let last: unknown;
          for (;;) {
            const line = await rt.io.readLine(paste.signal);
            if (line === null) {
              if (!paste.signal.aborted) resolve({ kind: "error", error: last ?? new SignInError("The input ended before the sign-in was completed.") });
              return;
            }
            if (line.trim() === "") continue;
            try {
              resolve({ kind: "manual", code: codeFromPasted(line, { state, issuer: na.issuer }) });
              return;
            } catch (error) {
              if (!(error instanceof SignInError)) { resolve({ kind: "error", error }); return; }
              last = error;
              rt.io.err(`${failureOf(error).message}\nPaste the address again, or press Ctrl-C to stop:\n> `);
            }
          }
        })();
      }));
    }
    winner = await Promise.race(racers);
  } finally {
    clearTimeout(deadline);
    paste.abort();
    loopback.close();
  }

  let credentials: Credentials;
  if (winner.kind === "error") throw winner.error;
  if (winner.kind === "callback") {
    if (winner.value === undefined) throw new Error("Login cancelled");
    credentials = winner.value as Credentials;
  } else {
    credentials = await exchangeCode(na.tokenEndpoint, { code: winner.code, verifier, redirectUri: loopback.redirectUri }, rt.signal);
  }
  await new TokenSession({ store, origin: target }).signedIn(credentials);

  const who = await whoIs(target, credentials.access, rt.signal);
  if (options.json) {
    rt.io.out(`${json({ signed_in: true, origin: target, user: who })}\n`);
  } else {
    rt.io.err(`Signed in to ${target}${who?.name ? ` as ${who.name}` : ""}.\n`);
  }
  return EXIT.ok;
}

/** The sign-in endpoints must be the address the person named: codes and refresh tokens go there, and a discovery document must not send them elsewhere. */
function sameDeployment(origin: string, endpoint: string): void {
  if (new URL(endpoint).origin !== new URL(origin).origin) {
    throw new Unsupported(`${origin}: the deployment's sign-in endpoint is at another address (${safeLine(new URL(endpoint).origin, 120)}). Nothing was sent there.`);
  }
}

/** The name on the account, for the greeting; the sign-in does not depend on it. */
async function whoIs(origin: string, token: string, signal: AbortSignal): Promise<{ id: string | null; name: string | null; email: string | null } | null> {
  try {
    const api = new ApiClient(origin, async () => token, { timeoutMs: 5_000, getRetries: 0 });
    const me = await api.get<Record<string, unknown>>("/social/author", { signal });
    const text = (value: unknown) => (typeof value === "string" && value !== "" ? safeLine(value, 120) : null);
    return { id: text(me?.id), name: text(me?.name), email: text(me?.email) };
  } catch {
    return null;
  }
}

export async function logout(rt: Runtime, options: { url?: string; local: boolean; json: boolean }): Promise<number> {
  const store = storeOf(rt);
  const named = namedOrigin(options.url, rt.env);
  const stored = await store.read();
  const finish = (signedOut: boolean, revoked: boolean, text: string): number => {
    if (options.json) rt.io.out(`${json({ signed_out: signedOut, revoked_on_server: revoked })}\n`);
    else rt.io.err(`${text}\n`);
    return EXIT.ok;
  };
  if (!stored || (named && normalizeOrigin(stored.origin) !== named)) {
    return finish(false, false, `Not signed in${named ? ` to ${named}` : ""}: nothing to do.`);
  }
  const origin = normalizeOrigin(stored.origin);
  if (options.local) {
    await forget(store, origin);
    return finish(true, false, `Removed the sign-in for ${origin} from this machine. The device stays signed in on the server until you revoke it in the web app.`);
  }
  const discovery = await fetchDiscovery(origin, rt.signal);
  if (!discovery.nativeAuth) {
    await forget(store, origin);
    return finish(true, false, `Removed the sign-in for ${origin} from this machine. The deployment no longer offers browser sign-in, so there was nothing to revoke on the server.`);
  }
  const endpoint = discovery.nativeAuth.revocationEndpoint;
  sameDeployment(origin, endpoint);
  // Under the lock: another terminal that is refreshing must finish first, so the token revoked is the current one.
  const outcome = await store.withLock(async () => {
    const current = await store.read();
    if (!current || normalizeOrigin(current.origin) !== origin) return "gone" as const;
    if (!(await revokeToken(endpoint, current.credentials.refresh, rt.signal))) return "unconfirmed" as const;
    await store.clear();
    return "revoked" as const;
  }, rt.signal);
  if (outcome === "unconfirmed") {
    const message = `The server did not confirm the revoke, so the sign-in for ${origin} is kept. Try again, or run elitea logout --local to remove it from this machine only.`;
    if (options.json) rt.io.out(`${json({ signed_out: false, revoked_on_server: false, error: { kind: "temporary", message } })}\n`);
    else rt.io.err(`${message}\n`);
    return EXIT.temporary;
  }
  return finish(outcome === "revoked", outcome === "revoked",  outcome === "revoked" ? `Signed out of ${origin}: the sign-in is revoked on the server and removed from this machine.` : "Not signed in: nothing to do.");
}

async function forget(store: FileTokenStore, origin: string): Promise<void> {
  await store.withLock(async () => {
    const current = await store.read();
    if (current && normalizeOrigin(current.origin) === origin) await store.clear();
  });
}
