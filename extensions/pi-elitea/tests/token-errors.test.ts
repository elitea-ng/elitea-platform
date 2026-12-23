import assert from "node:assert/strict";
import { test } from "node:test";
import "../src/profile.ts";
import { TokenError, refreshToken } from "../src/core/auth.ts";
import { json, startStub } from "./support/stub.ts";

async function refreshAgainst(handler: Parameters<typeof startStub>[0]): Promise<TokenError> {
  const stub = await startStub(handler);
  try {
    const error = await refreshToken(`${stub.origin}/token`, "r-1").then(() => null, (e: unknown) => e);
    assert.ok(error instanceof TokenError, `expected TokenError, got ${String(error)}`);
    return error;
  } finally {
    await stub.close();
  }
}

test("refresh: expired family (400 invalid_grant) says sign in again", async () => {
  const e = await refreshAgainst((_r, res) => json(res, 400, { error: "invalid_grant", error_description: "the refresh token is invalid" }));
  assert.equal(e.kind, "invalid_grant");
  assert.equal(e.sessionLost, true);
  assert.match(e.message, /\/login elitea/);
});

test("refresh: revoked or reused family (401 device_revoked) says sign in again (was: '(401): unknown_error')", async () => {
  const e = await refreshAgainst((_r, res) => json(res, 401, { error: "device_revoked", error_description: "revoked" }, {
    "www-authenticate": 'Bearer error="invalid_token", error_description="device_revoked"',
  }));
  assert.equal(e.kind, "device_revoked");
  assert.equal(e.sessionLost, true);
  assert.match(e.message, /revoked/);
  assert.match(e.message, /\/login elitea/);
});

test("refresh: a bare 401 (a proxy, not the server's device_revoked answer) is not proof of revocation", async () => {
  const e = await refreshAgainst((_r, res) => json(res, 401, { error: { code: "x" } }));
  assert.equal(e.kind, "rejected");
  assert.equal(e.sessionLost, false);
});

test("refresh: 426 names the minimum version and the update command", async () => {
  const e = await refreshAgainst((_r, res) => json(res, 426, { error: "client_upgrade_required", min_client_version: "0.3.0" }, { "x-min-client-version": "0.3.0" }));
  assert.equal(e.kind, "upgrade_required");
  assert.equal(e.minClientVersion, "0.3.0");
  assert.match(e.message, /0\.3\.0/);
  assert.match(e.message, /pi update/);
  assert.equal(e.sessionLost, false);
});

test("refresh: 429 keeps the sign-in and reports Retry-After", async () => {
  const e = await refreshAgainst((_r, res) => json(res, 429, { error: "invalid_request" }, { "retry-after": "31" }));
  assert.equal(e.kind, "rate_limited");
  assert.equal(e.retryAfterSeconds, 31);
  assert.equal(e.sessionLost, false);
  assert.match(e.message, /31s/);
});

test("refresh: 503 is transient and keeps the sign-in", async () => {
  const e = await refreshAgainst((_r, res) => json(res, 503, { error: "temporarily_unavailable" }, { "retry-after": "5" }));
  assert.equal(e.kind, "transient");
  assert.equal(e.sessionLost, false);
  assert.match(e.message, /sign-in is kept/);
});

test("refresh: an unreachable server is transient, not a dead session (was: raw fetch error)", async () => {
  const stub = await startStub(() => undefined);
  const url = `${stub.origin}/token`;
  await stub.close();
  const error = await refreshToken(url, "r-1").then(() => null, (e: unknown) => e);
  assert.ok(error instanceof TokenError);
  assert.equal(error.kind, "transient");
  assert.equal(error.sessionLost, false);
});

test("refresh: an unregistered client (401 invalid_client) names the registration", async () => {
  const e = await refreshAgainst((_r, res) => json(res, 401, { error: "invalid_client", error_description: "the client is not registered" }));
  assert.equal(e.kind, "client_unregistered");
  assert.match(e.message, /pi-extension/);
});

test("refresh: a POST is sent once, never retried (a rotated token would count as reuse)", async () => {
  const stub = await startStub((_r, res) => json(res, 503, { error: "temporarily_unavailable" }));
  try {
    await refreshToken(`${stub.origin}/token`, "r-1").catch(() => undefined);
    assert.equal(stub.requests.length, 1);
  } finally {
    await stub.close();
  }
});

test("refresh: the message never carries the refresh token", async () => {
  const e = await refreshAgainst((_r, res) => json(res, 400, { error: "invalid_grant" }));
  assert.ok(!e.message.includes("r-1"));
});
