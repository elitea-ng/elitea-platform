/**
 * Loopback OAuth callback server for the Elitea native sign-in flow.
 *
 * Mirrors pi-ai's startOAuthCallbackServer for a 127.0.0.1 loopback binding
 * on an OS-chosen port, serving a short success page and reporting errors.
 * The caller races the wait against a manual-paste prompt when the user
 * cannot reach the loopback (SSH, remote shells).
 */
import { createServer, type Server, type ServerResponse } from "node:http";

export interface LoopbackCallbackOptions {
  /** Path to serve, e.g. "/oauth/callback". */
  path: string;
  /** Expected state; mismatch answers 400 without completing. */
  state?: string;
  /** Expected `iss` (RFC 9207); a mismatch answers 400 without completing. */
  issuer?: string;
  /** Abort the wait (the login dialog is cancelled). */
  signal?: AbortSignal;
  /** Complete the code with the exchanged result (e.g. exchange the token). */
  complete: (code: string) => Promise<unknown>;
}

export interface LoopbackCallback {
  /** Full URL the user is asked to open (scheme, host, port, path). */
  redirectUri: string;
  /** Resolves with the result of `complete`, or undefined after `cancel()`. */
  wait(): Promise<unknown>;
  /** Stop waiting for the callback. */
  cancel(): void;
  /** Stop waiting and close the server. */
  close(): void;
}

const SUCCESS_PAGE = `<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><title>Elitea signed in</title></head>
<body><h1>Signed in to Elitea</h1><p>You may now close this page.</p></body></html>`;

function page(response: ServerResponse, status: number, body: string): void {
  response.writeHead(status, { "content-type": "text/html; charset=utf-8", "cache-control": "no-store" });
  response.end(body);
}

export async function startLoopbackCallback(options: LoopbackCallbackOptions): Promise<LoopbackCallback> {
  const { signal, path, state, issuer, complete } = options;
  if (signal?.aborted) throw new Error("Login cancelled");

  let resolveWait: (value: unknown) => void = () => {};
  let rejectWait: (reason: unknown) => void = () => {};
  const waitPromise = new Promise<unknown>((resolve, reject) => {
    resolveWait = resolve;
    rejectWait = reject;
  });
  waitPromise.catch(() => undefined); // the wait may never be observed

  let claimed = false;
  let settled = false;
  const finish = (result: { error?: unknown; value?: unknown }) => {
    if (settled) return;
    settled = true;
    signal?.removeEventListener("abort", onAbort);
    if (result.error) rejectWait(result.error);
    else resolveWait(result.value);
  };
  const onAbort = () => finish({ error: new Error("Login cancelled") });

  const server: Server = createServer((request, response) => {
    void (async () => {
      const url = new URL(request.url ?? "/", "http://localhost");
      if (request.method !== "GET" || url.pathname !== path) {
        page(response, 404, "<h1>Callback route not found</h1>");
        return;
      }
      if (state !== undefined && url.searchParams.get("state") !== state) {
        page(response, 400, "<h1>State mismatch</h1>");
        return;
      }
      const iss = url.searchParams.get("iss");
      if (issuer !== undefined && (iss === null || iss !== issuer)) {
        page(response, 400, "<h1>Issuer mismatch</h1>");
        return;
      }
      if (claimed || settled) {
        page(response, 409, "<h1>This sign-in has already been handled</h1>");
        return;
      }
      const error = url.searchParams.get("error");
      if (error) {
        const description = url.searchParams.get("error_description") ?? error;
        page(response, 400, `<h1>Elitea authorization failed</h1><p>${description}</p>`);
        finish({ error: new Error(`Elitea authorization failed: ${description}`) });
        return;
      }
      const code = url.searchParams.get("code");
      if (!code) {
        page(response, 400, "<h1>Missing authorization code</h1>");
        return;
      }
      claimed = true;
      try {
        const value = await complete(code);
        page(response, 200, SUCCESS_PAGE);
        finish({ value });
      } catch (failure) {
        const err = failure instanceof Error ? failure : new Error(String(failure));
        page(response, 502, `<h1>Elitea sign-in failed</h1><p>${err.message}</p>`);
        finish({ error: err });
      }
    })();
  });

  await new Promise<void>((resolve, reject) => {
    server.once("error", reject);
    server.listen(0, "127.0.0.1", () => {
      server.off("error", reject);
      resolve();
    });
  });
  const address = server.address();
  if (!address || typeof address === "string") {
    server.close();
    throw new Error("OAuth callback server did not bind to TCP");
  }
  server.on("error", (error) => finish({ error }));
  signal?.addEventListener("abort", onAbort, { once: true });

  const redirectUri = `http://127.0.0.1:${address.port}${path}`;
  return {
    redirectUri,
    wait: () => waitPromise,
    cancel: () => {
      if (!claimed) finish({ value: undefined });
    },
    close: () => {
      finish({ error: new Error("OAuth callback server closed") });
      server.closeAllConnections();
      server.close();
    },
  };
}
