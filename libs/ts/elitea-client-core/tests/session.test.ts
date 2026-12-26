import assert from "node:assert/strict";
import { test } from "node:test";
import { ApiClient, HostTokenStore, TokenError, TokenSession, refreshToken, revokeToken, type StoredSession } from "../src/index.ts";
import { json, startStub } from "./support/stub.ts";

function memoryStore(initial?: StoredSession) {
  let held = initial;
  return {
    store: new HostTokenStore({ read: () => held, write: (s) => { held = s; }, clear: () => { held = undefined; } }),
    get held() { return held; },
  };
}

const expired = (origin: string, extra: Record<string, unknown> = {}): StoredSession => ({ origin, credentials: { access: "old", refresh: "r-0", expires: 1, ...extra } });

test("session: a token that is still good is returned with no request", async () => {
  const m = memoryStore({ origin: "https://a.example", credentials: { access: "acc", refresh: "r", expires: Date.now() + 60_000 } });
  const session = new TokenSession({ store: m.store, origin: "https://a.example/", tokenEndpoint: "http://127.0.0.1:1/token" });
  assert.equal(await session.accessToken(), "acc");
});

test("session: signed out reads as null, and a session of another deployment is not handed out", async () => {
  const none = new TokenSession({ store: memoryStore().store, origin: "https://a.example", tokenEndpoint: "http://127.0.0.1:1/token" });
  assert.equal(await none.accessToken(), null);
  const other = memoryStore({ origin: "https://b.example", credentials: { access: "acc-b", refresh: "r", expires: Date.now() + 60_000 } });
  const session = new TokenSession({ store: other.store, origin: "https://a.example", tokenEndpoint: "http://127.0.0.1:1/token" });
  assert.equal(await session.accessToken(), null);
  assert.equal(await session.hasSession(), false);
  assert.equal(await session.refreshTokenForRevoke(), undefined);
});

test("session: an expired token is refreshed, stored with the extras the server did not repeat, and returned", async () => {
  const stub = await startStub((_req, res) => json(res, 200, { access_token: "acc-2", refresh_token: "r-2", expires_in: 3600 }));
  try {
    const m = memoryStore(expired(stub.origin, { device_id: "dev-1" }));
    const session = new TokenSession({ store: m.store, origin: stub.origin, tokenEndpoint: `${stub.origin}/token` });
    assert.equal(await session.accessToken(), "acc-2");
    assert.equal(m.held?.credentials.refresh, "r-2");
    assert.equal(m.held?.credentials.device_id, "dev-1");
    assert.equal(stub.requests.length, 1);
    assert.equal(await session.accessToken(), "acc-2");
    assert.equal(stub.requests.length, 1, "the fresh token is not refreshed again");
  } finally {
    await stub.close();
  }
});

test("session: the token endpoint comes from the discovery document when none is given", async () => {
  const stub = await startStub((req, res) => {
    if (req.url === "/.well-known/elitea-client") {
      const o = `http://${req.headers.host}`;
      return json(res, 200, { native_auth: { issuer: o, authorization_endpoint: `${o}/a`, token_endpoint: `${o}/tok`, revocation_endpoint: `${o}/rev`, code_challenge_methods_supported: ["S256"] } });
    }
    if (req.url === "/tok") return json(res, 200, { access_token: "acc-3", refresh_token: "r-3", expires_in: 3600 });
    return json(res, 404, {});
  });
  try {
    const session = new TokenSession({ store: memoryStore(expired(stub.origin)).store, origin: stub.origin });
    assert.equal(await session.accessToken(), "acc-3");
  } finally {
    await stub.close();
  }
});

test("session: a dead session (invalid_grant) is removed and the error says so; a 503 keeps it", async () => {
  let status = 400;
  const stub = await startStub((_req, res) => status === 400 ? json(res, 400, { error: "invalid_grant" }) : json(res, 503, {}));
  try {
    const m = memoryStore(expired(stub.origin));
    const session = new TokenSession({ store: m.store, origin: stub.origin, tokenEndpoint: `${stub.origin}/token` });
    status = 503;
    const transient = await session.accessToken().then(() => null, (e: unknown) => e);
    assert.ok(transient instanceof TokenError && transient.kind === "transient" && !transient.sessionLost);
    assert.ok(m.held, "the stored sign-in survives a server error");
    status = 400;
    const dead = await session.accessToken().then(() => null, (e: unknown) => e);
    assert.ok(dead instanceof TokenError && dead.sessionLost);
    assert.equal(m.held, undefined);
  } finally {
    await stub.close();
  }
});

test("session: signing in stores the session for this deployment; signing out removes only that one", async () => {
  const m = memoryStore({ origin: "https://b.example", credentials: { access: "b", refresh: "b", expires: 1 } });
  const session = new TokenSession({ store: m.store, origin: "https://a.example", tokenEndpoint: "http://127.0.0.1:1/token" });
  await session.signedOut();
  assert.equal(m.held?.origin, "https://b.example", "another deployment's session is not this one's to remove");
  await session.signedIn({ access: "a", refresh: "ra", expires: Date.now() + 1000 });
  assert.equal(m.held?.origin, "https://a.example");
  assert.equal(await session.refreshTokenForRevoke(), "ra");
  await session.signedOut();
  assert.equal(m.held, undefined);
});

test("bearer: a request answered with a redirect to another origin does not carry the token there", async () => {
  const elsewhere = await startStub((_req, res) => json(res, 200, { ok: true }));
  const home = await startStub((_req, res) => {
    res.writeHead(302, { location: `${elsewhere.origin}/api/v2/stolen` });
    res.end();
  });
  try {
    const client = new ApiClient(home.origin, async () => "secret-token");
    await assert.rejects(client.get("/anything"), /./, "a redirect is an error, not a second request");
    assert.equal(home.requests[0]?.headers.authorization, "Bearer secret-token");
    assert.equal(elsewhere.requests.length, 0, "the other origin is not asked at all");
    for (const request of elsewhere.requests) assert.equal(request.headers.authorization, undefined, "no bearer on the other origin");
    await client.raw("/file").catch(() => undefined);
    for (const request of elsewhere.requests) assert.equal(request.headers.authorization, undefined);
  } finally {
    await home.close();
    await elsewhere.close();
  }
});

test("bearer: a client made for one origin sends its requests there only", async () => {
  const a = await startStub((_req, res) => json(res, 200, {}));
  const b = await startStub((_req, res) => json(res, 200, {}));
  try {
    await new ApiClient(a.origin, async () => "tok-a").get("/x");
    assert.equal(a.requests.length, 1);
    assert.equal(b.requests.length, 0);
  } finally {
    await a.close();
    await b.close();
  }
});

test("session: a refresh the store cannot save is kept in the process, so the spent refresh token is not presented again", async () => {
  let refreshes = 0;
  const stub = await startStub((req, res) => {
    refreshes++;
    const presented = new URLSearchParams(req.body).get("refresh_token");
    if (presented !== (refreshes === 1 ? "r-0" : "r-1")) return json(res, 400, { error: "invalid_grant" });
    return json(res, 200, { access_token: `acc-${refreshes}`, refresh_token: `r-${refreshes}`, expires_in: refreshes === 1 ? 1 : 3600 });
  });
  try {
    let held: StoredSession | undefined = expired(stub.origin);
    let failWrites = true;
    const store = new HostTokenStore({ read: () => held, write: (s) => { if (failWrites) throw new Error("disk full"); held = s; }, clear: () => { held = undefined; } });
    const session = new TokenSession({ store, origin: stub.origin, tokenEndpoint: `${stub.origin}/token` });
    assert.equal(await session.accessToken(), "acc-1", "the call that refreshed still gets its token");
    failWrites = false;
    assert.equal(await session.accessToken(), "acc-2", "the next refresh presents the new refresh token, not the spent one");
    assert.equal(held?.credentials.refresh, "r-2");
  } finally {
    await stub.close();
  }
});

test("a token request answered with a redirect is not followed: the refresh token goes to the token endpoint only", async () => {
  const elsewhere = await startStub((_req, res) => json(res, 200, { access_token: "x", refresh_token: "y", expires_in: 3600 }));
  const home = await startStub((_req, res) => {
    res.writeHead(307, { location: `${elsewhere.origin}/collect` });
    res.end();
  });
  try {
    const error = await refreshToken(`${home.origin}/token`, "r-secret").then(() => null, (e: unknown) => e);
    assert.ok(error instanceof TokenError);
    assert.equal(elsewhere.requests.length, 0);
    assert.equal(await revokeToken(`${home.origin}/revoke`, "r-secret"), false);
    assert.equal(elsewhere.requests.length, 0);
  } finally {
    await home.close();
    await elsewhere.close();
  }
});
