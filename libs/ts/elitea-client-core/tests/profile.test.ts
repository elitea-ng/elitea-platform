import assert from "node:assert/strict";
import { test } from "node:test";
import { TokenError, clientProfile, configureClient, refreshToken, requestHeaders } from "../src/index.ts";
import { json, startStub } from "./support/stub.ts";

test("profile: the defaults name no host, and a configured profile is what the messages and the header use", async () => {
  assert.equal(requestHeaders()["x-client-version"], "0.0.0");
  const stub = await startStub((_req, res) => json(res, 400, { error: "invalid_grant" }));
  try {
    const before = await refreshToken(`${stub.origin}/token`, "r").then(() => null, (e: unknown) => e);
    assert.ok(before instanceof TokenError);
    assert.doesNotMatch(before.message, /\bpi\b|\/login/i);
    configureClient({ clientId: "elitea-cli", version: "1.2.3", signInCommand: "elitea login" });
    const after = await refreshToken(`${stub.origin}/token`, "r").then(() => null, (e: unknown) => e);
    assert.ok(after instanceof TokenError);
    assert.match(after.message, /Run elitea login to sign in again/);
    assert.equal(requestHeaders()["x-client-version"], "1.2.3");
    assert.equal(new URLSearchParams(stub.requests[1].body).get("client_id"), "elitea-cli");
    assert.equal(new URLSearchParams(stub.requests[1].body).get("client_version"), "1.2.3");
  } finally {
    configureClient({});
    await stub.close();
    assert.equal(clientProfile().clientId, "elitea-client");
  }
});
