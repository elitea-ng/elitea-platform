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
  /** Called once, when a valid callback arrives and the code exchange starts. */
  onClaim?: () => void;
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

/**
 * The success page the loopback serves when the sign-in completes. Built from
 * the Elitea brand tokens (see brand/BRAND.md and libs/ts/client-core/src/brand/tokens.json):
 * one primary colour, flat fills, neutrals doing the work, the mark in its
 * own Ink surface — no gradients, no orange, sentence case. The mark is the
 * platform's own 372-unit SVG; text uses the system font stack (self-hosted
 * by the harness; no font CDN).
 */
function escapeHtml(value: string): string {
  return value
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;")
    .replace(/'/g, "&#39;");
}

const SUCCESS_PAGE = `<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Elitea AI — signed in</title>
<style>
  :root { color-scheme: dark; }
  * { box-sizing: border-box; }
  body {
    margin: 0; min-height: 100vh; display: flex; align-items: center; justify-content: center;
    background: #0B0B18; color: #F2F4FA;
    font-family: Manrope, "Segoe UI", system-ui, sans-serif;
  }
  main {
    max-width: 420px; width: 100%; padding: 40px 32px; text-align: center;
    display: flex; flex-direction: column; align-items: center; gap: 22px;
  }
  .mark { width: 96px; height: 96px; }
  h1 {
    margin: 0; font-family: Sora, "Segoe UI", system-ui, sans-serif;
    font-size: 24px; font-weight: 700; letter-spacing: -0.01em; line-height: 1.25;
  }
  p { margin: 0; font-size: 15px; line-height: 1.6; color: #9AA3B8; }
  .eyebrow {
    margin: 0; font-family: "JetBrains Mono", ui-monospace, SFMono-Regular, Menlo, monospace;
    font-size: 11px; font-weight: 500; letter-spacing: 0.16em; text-transform: uppercase; color: #00BFE6;
  }
  .band {
    width: 64px; height: 3px; border-radius: 2px; background: #4A4DE8;
  }
</style></head>
<body>
  <main>
    <p class="eyebrow">Elitea AI</p>
    <svg class="mark" viewBox="0 0 372 372" fill="none" xmlns="http://www.w3.org/2000/svg" role="img" aria-label="Elitea AI">
      <rect width="372" height="104" rx="26" fill="#00BFE6"/>
      <rect y="134" width="220" height="104" rx="26" fill="#7A5CFF"/>
      <rect x="260" y="134" width="104" height="104" rx="26" fill="#FF6B1A"/>
      <rect y="268" width="372" height="104" rx="26" fill="#4A4DE8"/>
    </svg>
    <h1>Signed in to Elitea AI</h1>
    <div class="band" aria-hidden="true"></div>
    <p>You may now close this page.</p>
  </main>
</body></html>`;

function page(response: ServerResponse, status: number, body: string): void {
  response.writeHead(status, { "content-type": "text/html; charset=utf-8", "cache-control": "no-store" });
  response.end(body);
}

export async function startLoopbackCallback(options: LoopbackCallbackOptions): Promise<LoopbackCallback> {
  const { signal, path, state, issuer, complete, onClaim } = options;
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
        page(response, 400, `<h1>Elitea authorization failed</h1><p>${escapeHtml(description)}</p>`);
        finish({ error: new Error(`Elitea authorization failed: ${description}`) });
        return;
      }
      const code = url.searchParams.get("code");
      if (!code) {
        page(response, 400, "<h1>Missing authorization code</h1>");
        return;
      }
      claimed = true;
      onClaim?.();
      try {
        const value = await complete(code);
        page(response, 200, SUCCESS_PAGE);
        finish({ value });
      } catch (failure) {
        const err = failure instanceof Error ? failure : new Error(String(failure));
        page(response, 502, `<h1>Elitea sign-in failed</h1><p>${escapeHtml(err.message)}</p>`);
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
      // Stop accepting, drop idle sockets now, and give the browser a moment to
      // finish reading the success page before any straggler is cut.
      server.close();
      server.closeIdleConnections();
      setTimeout(() => server.closeAllConnections(), 1000).unref();
    },
  };
}
