import assert from "node:assert/strict";
import { test } from "node:test";
import { ApiClient, ApiError, boundedText, errorText, kindForStatus } from "../src/api.ts";

test("kindForStatus maps statuses", () => {
  assert.equal(kindForStatus(401), "unauthenticated");
  assert.equal(kindForStatus(403), "permission");
  assert.equal(kindForStatus(404), "not-found");
  assert.equal(kindForStatus(426), "upgrade-required");
  assert.equal(kindForStatus(429), "rate-limit");
  assert.equal(kindForStatus(400), "bad-input");
  assert.equal(kindForStatus(500), "server");
  assert.equal(kindForStatus(503), "server");
});

test("boundedText truncates with meta", () => {
  const text = "x".repeat(10_000);
  const bounded = boundedText(text, 1000);
  assert.ok(bounded.length < text.length);
  assert.match(bounded, /truncated/);
  assert.equal(boundedText("short", 100).length, 5);
});

test("errorText never dumps a stack", () => {
  assert.match(errorText(new ApiError("permission", "HTTP 403", 403)), /Permission denied/);
  assert.match(errorText(new ApiError("upgrade-required", "HTTP 426", 426)), /Upgrade required/);
  assert.match(errorText(new Error("boom")), /boom/);
});

test("ApiClient get(): 401 throws unauthenticated with the token attached", async () => {
  const client = new ApiClient("https://elitea.example.com", async () => "tok-1");
  const original = globalThis.fetch;
  let seen: { url: string; auth: string | null } | undefined;
  globalThis.fetch = async (input: unknown, init?: { headers?: unknown }) => {
    const headers = (init?.headers ?? {}) as Record<string, string>;
    seen = { url: String(input), auth: headers.authorization ?? null };
    return new Response(JSON.stringify({ error: "missing", error_description: "no token" }), { status: 401 });
  };
  try {
    await assert.rejects(
      () => client.get("/elitea_core/tools/prompt_lib/1", { params: { limit: 20 } }),
      (error) => error instanceof ApiError && error.kind === "unauthenticated" && error.message.includes("401"),
    );
    assert.equal(seen?.url, "https://elitea.example.com/api/v2/elitea_core/tools/prompt_lib/1?limit=20");
    assert.equal(seen?.auth, "Bearer tok-1");
  } finally {
    globalThis.fetch = original;
  }
});

test("ApiClient get(): 403 maps to permission with the server description", async () => {
  const client = new ApiClient("https://elitea.example.com", async () => "tok-1");
  const original = globalThis.fetch;
  globalThis.fetch = async () => new Response(JSON.stringify({ error_description: "no scope" }), { status: 403 });
  try {
    await assert.rejects(
      () => client.get("/elitea_core/tools/prompt_lib/1"),
      (error) => error instanceof ApiError && error.kind === "permission" && error.message.includes("no scope"),
    );
  } finally {
    globalThis.fetch = original;
  }
});

test("ApiClient get(): 426 maps to upgrade-required", async () => {
  const client = new ApiClient("https://elitea.example.com", async () => "tok-1");
  const original = globalThis.fetch;
  globalThis.fetch = async () => new Response(JSON.stringify({ error: "upgrade_required" }), { status: 426 });
  try {
    await assert.rejects(() => client.get("/x"), (error) => error instanceof ApiError && error.kind === "upgrade-required");
  } finally {
    globalThis.fetch = original;
  }
});

test("ApiClient get(): an unreachable server throws transport", async () => {
  const client = new ApiClient("https://elitea.example.com", async () => "tok-1");
  const original = globalThis.fetch;
  globalThis.fetch = async () => { throw new Error("socket hangup"); };
  try {
    await assert.rejects(() => client.get("/x"), (error) => error instanceof ApiError && error.kind === "transport");
  } finally {
    globalThis.fetch = original;
  }
});

test("ApiClient get(): a missing credential is a clear unauthenticated error", async () => {
  const client = new ApiClient("https://elitea.example.com", async () => null);
  const original = globalThis.fetch;
  globalThis.fetch = async () => { throw new Error("should not fetch without a token"); };
  try {
    await assert.rejects(() => client.get("/x", { auth: true }), (error) => error instanceof ApiError && error.kind === "unauthenticated" && !error.message.includes("should not fetch"));
  } finally {
    globalThis.fetch = original;
  }
});

test("ApiClient get(): discovery does not attach a credential", async () => {
  const client = new ApiClient("https://elitea.example.com", async () => { throw new Error("should not resolve a token for discovery"); });
  const original = globalThis.fetch;
  let seen: { headers: Record<string, string> } | undefined;
  globalThis.fetch = async (_input: unknown, init?: { headers?: unknown }) => {
    seen = { headers: (init?.headers ?? {}) as Record<string, string> };
    return new Response(JSON.stringify({ native_auth: null }), { status: 200 });
  };
  try {
    const result = await client.get("/.well-known/elitea-client", { auth: false });
    assert.deepEqual(result, { native_auth: null });
    assert.equal(seen?.headers.authorization, undefined);
  } finally {
    globalThis.fetch = original;
  }
});
