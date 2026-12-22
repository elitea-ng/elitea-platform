/**
 * The session label of a model call (issue 4298). The gateway writes it in the
 * request log, so an administrator can see which Pi session made a call. The
 * server drops a value that does not follow its rule: 1 to 128 characters of
 * A-Z a-z 0-9 . _ : -, a letter or a digit first, sent once
 * (services/elitea-main/internal/llmproxy/client_session.go).
 */
import { randomUUID } from "node:crypto";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";

export const CLIENT_SESSION_HEADER = "X-Elitea-Client-Session";

/**
 * The header event does not name the provider, and the selected model can differ from the one of the
 * request. So the elitea provider is registered with this header: only its requests have it. The
 * value breaks the server's rule, so the server drops it if it is ever sent as it is.
 */
export const NO_SESSION = "-";

/** Pi makes a UUID. `pi --session-id <text>` takes any text, which can name a person, a project or a directory. */
const UUID = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i;

/** Pi's own id for the session, or a random one that stands for a session a person named. */
export function sessionLabels(): (sessionId: string) => string {
  const random = new Map<string, string>();
  return (sessionId) => {
    if (UUID.test(sessionId)) return sessionId;
    const label = random.get(sessionId) ?? randomUUID();
    random.set(sessionId, label);
    return label;
  };
}

export function registerClientSession(pi: ExtensionAPI): void {
  const labelOf = sessionLabels();
  pi.on("before_provider_headers", (event, ctx) => {
    if (event.headers[CLIENT_SESSION_HEADER] !== NO_SESSION) return;
    // Two values make the server drop both.
    for (const name of Object.keys(event.headers)) if (name.toLowerCase() === CLIENT_SESSION_HEADER.toLowerCase()) delete event.headers[name];
    event.headers[CLIENT_SESSION_HEADER] = labelOf(ctx.sessionManager.getSessionId());
  });
}
