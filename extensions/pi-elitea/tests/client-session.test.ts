import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { test } from "node:test";
import extension from "../index.ts";
import { CLIENT_SESSION_HEADER, registerClientSession, sessionLabels } from "../src/client-session.ts";
import { registerElitea } from "../src/extension.ts";
import { makePi } from "./support/pi.ts";

/** validClientSession in services/elitea-main/internal/llmproxy/client_session.go. */
const SERVER_RULE = /^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/;
type Headers = Record<string, string | null>;

/** The headers that Pi gives the elitea provider's calls: what registerProvider was given. */
function providerHeaders(): Headers {
  let headers: Headers = {};
  registerElitea({ registerProvider: (_name: string, def: { headers: Headers }) => { headers = def.headers; }, on: () => () => {} } as never, () => "/nowhere");
  assert.ok(Object.keys(headers).length > 0);
  return headers;
}

async function send(h: ReturnType<typeof makePi>, headers: Headers): Promise<Headers> {
  await h.emit("before_provider_headers", { type: "before_provider_headers", headers });
  return headers;
}

function scene() {
  const h = makePi();
  registerClientSession(h.pi);
  const manager = (h.ctx as { sessionManager: { getSessionId: () => string } }).sessionManager;
  return { h, use: (id: string) => { manager.getSessionId = () => id; } };
}

test("client session: an Elitea model call carries Pi's session id, the same one for the whole session", async () => {
  const { h, use } = scene();
  const first = randomUUID();
  use(first);
  for (let i = 0; i < 2; i++) assert.equal((await send(h, { ...providerHeaders() }))[CLIENT_SESSION_HEADER], first);
  const second = randomUUID();
  use(second);
  assert.equal((await send(h, { ...providerHeaders() }))[CLIENT_SESSION_HEADER], second, "another session has another label");
  assert.match(first, SERVER_RULE);
});

test("client session: a call to another provider does not get the label", async () => {
  const { h, use } = scene();
  use(randomUUID());
  // The elitea model stays selected: a summary or another extension can call another provider meanwhile.
  (h.ctx as { model?: unknown }).model = { id: "large", provider: "elitea" };
  const other = { "x-api-key": "k", "X-Client-Version": "1" };
  assert.deepEqual(await send(h, { ...other }), other);
});

test("client session: a session id that a person typed is never sent", async () => {
  const { h, use } = scene();
  for (const typed of ["jane.doe-secret-project", "Users-jane-work", "a".repeat(400)]) {
    use(typed);
    const label = (await send(h, { ...providerHeaders() }))[CLIENT_SESSION_HEADER];
    assert.ok(label);
    assert.match(label, SERVER_RULE);
    assert.ok(!label.includes(typed));
    assert.equal((await send(h, { ...providerHeaders() }))[CLIENT_SESSION_HEADER], label, "stable for the session");
  }
  const labelOf = sessionLabels();
  assert.notEqual(labelOf("one"), labelOf("two"));
});

test("client session: without a session id the server drops what is left", async () => {
  const { h } = scene();
  const headers = providerHeaders();
  await assert.rejects(send(h, headers), /getSessionId/);
  assert.doesNotMatch(headers[CLIENT_SESSION_HEADER] ?? "", SERVER_RULE);
});

test("client session: the label is sent once, also when the headers have one already", async () => {
  const { h, use } = scene();
  const id = randomUUID();
  use(id);
  const headers = await send(h, { ...providerHeaders(), "x-elitea-client-session": "old", "X-ELITEA-CLIENT-SESSION": "older" });
  const labels = Object.entries(headers).filter(([name]) => name.toLowerCase() === "x-elitea-client-session");
  assert.deepEqual(labels, [[CLIENT_SESSION_HEADER, id]]);
});

test("client session: the extension that Pi loads sends the label", async () => {
  const h = makePi();
  let headers: Headers = {};
  Object.assign(h.pi, { registerProvider: (_name: string, def: { headers: Headers }) => { headers = def.headers; } });
  (h.ctx as { sessionManager: { getSessionId?: () => string } }).sessionManager.getSessionId = () => "6f0f1f6e-2f1b-7c55-8a39-2f6a0c1f2b3d";
  extension(h.pi);
  assert.equal((await send(h, { ...headers }))[CLIENT_SESSION_HEADER], "6f0f1f6e-2f1b-7c55-8a39-2f6a0c1f2b3d");
});
