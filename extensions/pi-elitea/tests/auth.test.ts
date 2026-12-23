import assert from "node:assert/strict";
import { test } from "node:test";
import { generatePkce, generateState } from "../src/core/pkce.ts";
import { parsePastedCallback } from "../src/extension.ts";
import { credentialsFromToken } from "../src/core/auth.ts";
import { fetchDiscovery } from "../src/core/discovery.ts";

test("PKCE: verifier and challenge are 43 base64url characters", () => {
  const { verifier, challenge } = generatePkce();
  assert.equal(verifier.length, 43);
  assert.equal(challenge.length, 43);
  assert.equal(challenge, challenge.replace(/[^A-Za-z0-9_-]/g, ""));
  assert.equal(verifier, verifier.replace(/[^A-Za-z0-9_-]/g, ""));
});

test("PKCE: the challenge is sha256 of the verifier (S256)", async () => {
  const { verifier, challenge } = generatePkce();
  const { createHash } = await import("node:crypto");
  assert.equal(createHash("sha256").update(verifier).digest("base64url"), challenge);
});

test("state is a UUID", () => {
  const state = generateState();
  assert.match(state, /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/);
  assert.notEqual(generateState(), generateState());
});

test("parsePastedCallback: bare code", () => {
  assert.deepEqual(parsePastedCallback("abc123"), { code: "abc123" });
});

test("parsePastedCallback: full redirect URL", () => {
  const parsed = parsePastedCallback("http://127.0.0.1:1456/oauth/callback?code=xyz&state=s1");
  assert.equal(parsed.code, "xyz");
  assert.equal(parsed.state, "s1");
});

test("parsePastedCallback: code#state fragment", () => {
  const parsed = parsePastedCallback("abc#state-1");
  assert.equal(parsed.code, "abc");
  assert.equal(parsed.state, "state-1");
});

test("parsePastedCallback: code=&state= form", () => {
  const parsed = parsePastedCallback("code=abc&state=xyz");
  assert.equal(parsed.code, "abc");
  assert.equal(parsed.state, "xyz");
});

test("parsePastedCallback: authorization error in the URL", () => {
  assert.throws(() => parsePastedCallback("http://127.0.0.1:1456/oauth/callback?error=access_denied&state=s1"), /access_denied/);
});

test("parsePastedCallback: empty input", () => {
  assert.deepEqual(parsePastedCallback("  "), {});
});

test("credentialsFromToken: maps the token pair and expires with margin", () => {
  const before = Date.now();
  const credential = credentialsFromToken({
    access_token: "a-1",
    refresh_token: "r-1",
    expires_in: 900,
    device_id: "d-1",
  });
  assert.equal(credential.access, "a-1");
  assert.equal(credential.refresh, "r-1");
  assert.ok(credential.expires >= before + 900 * 1000 - 61_000);
  assert.ok(credential.expires <= before + 900 * 1000);
  assert.equal((credential as Record<string, unknown>).device_id, "d-1");
});

test("credentialsFromToken: missing access_token fails", () => {
  assert.throws(() => credentialsFromToken({ refresh_token: "r", expires_in: 60 }), /access_token/);
});

test("credentialsFromToken: missing refresh_token fails", () => {
  assert.throws(() => credentialsFromToken({ access_token: "a", expires_in: 60 }), /refresh_token/);
});

test("credentialsFromToken: invalid expires_in fails", () => {
  assert.throws(() => credentialsFromToken({ access_token: "a", refresh_token: "r", expires_in: 0 }), /expires_in/);
});

function stubFetch(status: number, body: unknown) {
  return async (_input: unknown, _init?: unknown) => {
    const text = typeof body === "string" ? body : JSON.stringify(body);
    return new Response(text, { status, headers: { "content-type": "application/json" } });
  };
}

test("fetchDiscovery: a registered native client parses the endpoints", async () => {
  const original = globalThis.fetch;
  globalThis.fetch = stubFetch(200, {
    issuer: "https://elitea.example.com",
    native_auth: {
      issuer: "https://elitea.example.com",
      authorization_endpoint: "https://elitea.example.com/api/v2/auth/native/authorize",
      token_endpoint: "https://elitea.example.com/api/v2/auth/native/token",
      revocation_endpoint: "https://elitea.example.com/api/v2/auth/native/revoke",
      code_challenge_methods_supported: ["S256"],
    },
    client_contract: "1.0",
    server_version: "1.62",
    deployment_kind: "saas",
  });
  try {
    const discovery = await fetchDiscovery("https://elitea.example.com");
    assert.equal(discovery.nativeAuth?.issuer, "https://elitea.example.com");
    assert.equal(discovery.nativeAuth?.authorizationEndpoint, "https://elitea.example.com/api/v2/auth/native/authorize");
    assert.deepEqual(discovery.nativeAuth?.codeChallengeMethodsSupported, ["S256"]);
    assert.equal(discovery.clientContract, "1.0");
    assert.equal(discovery.serverVersion, "1.62");
  } finally {
    globalThis.fetch = original;
  }
});

test("fetchDiscovery: null native_auth means no registered client", async () => {
  const original = globalThis.fetch;
  globalThis.fetch = stubFetch(200, { issuer: "https://elitea.example.com", native_auth: null });
  try {
    const discovery = await fetchDiscovery("https://elitea.example.com");
    assert.equal(discovery.nativeAuth, null);
  } finally {
    globalThis.fetch = original;
  }
});

test("fetchDiscovery: a missing S256 method is refused", async () => {
  const original = globalThis.fetch;
  globalThis.fetch = stubFetch(200, {
    native_auth: {
      issuer: "https://elitea.example.com",
      authorization_endpoint: "https://elitea.example.com/authorize",
      token_endpoint: "https://elitea.example.com/token",
      revocation_endpoint: "https://elitea.example.com/revoke",
      code_challenge_methods_supported: ["plain"],
    },
  });
  try {
    await assert.rejects(() => fetchDiscovery("https://elitea.example.com"), /S256/);
  } finally {
    globalThis.fetch = original;
  }
});

test("fetchDiscovery: a non-absolute endpoint is refused", async () => {
  const original = globalThis.fetch;
  globalThis.fetch = stubFetch(200, {
    native_auth: {
      issuer: "https://elitea.example.com",
      authorization_endpoint: "/api/v2/auth/native/authorize",
      token_endpoint: "https://elitea.example.com/api/v2/auth/native/token",
      revocation_endpoint: "https://elitea.example.com/api/v2/auth/native/revoke",
      code_challenge_methods_supported: ["S256"],
    },
  });
  try {
    await assert.rejects(() => fetchDiscovery("https://elitea.example.com"), /absolute/);
  } finally {
    globalThis.fetch = original;
  }
});

test("exchangeCode: sends grant_type and returns credentials", async () => {
  const original = globalThis.fetch;
  const seen: { url: string; body: Record<string, string> }[] = [];
  globalThis.fetch = async (input: unknown, init?: { body?: unknown }) => {
    const url = String(input);
    const raw = init?.body instanceof URLSearchParams ? init.body.toString() : typeof init?.body === "string" ? init.body : "";
    seen.push({ url, body: Object.fromEntries(new URLSearchParams(raw)) as Record<string, string> });
    return new Response(JSON.stringify({
      access_token: "a-new",
      refresh_token: "r-new",
      expires_in: 900,
      device_id: "d-1",
    }), { status: 200, headers: { "content-type": "application/json" } });
  };
  try {
    const { exchangeCode } = await import("../src/core/auth.ts");
    const credential = await exchangeCode("https://elitea.example.com/token", {
      code: "code-1",
      verifier: "v-1",
      redirectUri: "http://127.0.0.1:1234/oauth/callback",
    });
    assert.equal(credential.access, "a-new");
    assert.equal(seen[0].url, "https://elitea.example.com/token");
    assert.equal(seen[0].body.grant_type, "authorization_code");
    assert.equal(seen[0].body.client_id, "pi-extension");
    assert.equal(seen[0].body.code, "code-1");
    assert.equal(seen[0].body.code_verifier, "v-1");
    assert.equal(seen[0].body.redirect_uri, "http://127.0.0.1:1234/oauth/callback");
  } finally {
    globalThis.fetch = original;
  }
});

test("refreshToken: uses the refresh_token grant and preserves rotation", async () => {
  const original = globalThis.fetch;
  const seen: { url: string; body: Record<string, string> }[] = [];
  globalThis.fetch = async (input: unknown, init?: { body?: unknown }) => {
    const url = String(input);
    const raw = init?.body instanceof URLSearchParams ? init.body.toString() : typeof init?.body === "string" ? init.body : "";
    seen.push({ url, body: Object.fromEntries(new URLSearchParams(raw)) as Record<string, string> });
    return new Response(JSON.stringify({
      access_token: "a-2",
      refresh_token: "r-2",
      expires_in: 900,
    }), { status: 200, headers: { "content-type": "application/json" } });
  };
  try {
    const { refreshToken } = await import("../src/core/auth.ts");
    const credential = await refreshToken("https://elitea.example.com/token", "r-1");
    assert.equal(credential.refresh, "r-2");
    assert.equal(seen[0].body.grant_type, "refresh_token");
    assert.equal(seen[0].body.refresh_token, "r-1");
  } finally {
    globalThis.fetch = original;
  }
});

test("refreshToken: a failed refresh fails closed with the server error", async () => {
  const original = globalThis.fetch;
  globalThis.fetch = async () => new Response(JSON.stringify({
    error: "invalid_grant",
    error_description: "refresh token expired",
  }), { status: 400, headers: { "content-type": "application/json" } });
  try {
    const { refreshToken } = await import("../src/core/auth.ts");
    await assert.rejects(
      () => refreshToken("https://elitea.example.com/token", "r-1"),
      /invalid_grant/,
    );
  } finally {
    globalThis.fetch = original;
  }
});

test("state mismatch: parsePastedCallback preserves the state", () => {
  const parsed = parsePastedCallback("http://127.0.0.1:1456/oauth/callback?code=abc&state=xyz");
  assert.equal(parsed.state, "xyz");
});
