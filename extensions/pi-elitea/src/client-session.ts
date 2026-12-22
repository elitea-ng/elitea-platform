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
    const names = Object.keys(event.headers);
    // The event does not name the provider, and the selected model can differ from the one of this
    // request. X-Client-Version is on the calls of the elitea provider only (registerElitea).
    if (!names.some((name) => name.toLowerCase() === "x-client-version")) return;
    // Two values make the server drop both.
    for (const name of names) if (name.toLowerCase() === CLIENT_SESSION_HEADER.toLowerCase()) delete event.headers[name];
    event.headers[CLIENT_SESSION_HEADER] = labelOf(ctx.sessionManager.getSessionId());
  });
}
