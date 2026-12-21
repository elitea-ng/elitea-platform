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

test("ApiClient get(): a transient 503 is retried and then succeeds", async () => {
  const { startStub, json } = await import("./support/stub.ts");
  let hits = 0;
  const stub = await startStub((_req, res) => {
    hits++;
    if (hits < 3) return json(res, 503, { error: "busy" });
    json(res, 200, { ok: true });
  });
  try {
    const client = new ApiClient(stub.origin, async () => "t", { backoffMs: 5 });
    assert.deepEqual(await client.get("/x"), { ok: true });
    assert.equal(hits, 3);
  } finally {
    await stub.close();
  }
});

test("ApiClient get(): retries are bounded", async () => {
  const { startStub, json } = await import("./support/stub.ts");
  const stub = await startStub((_req, res) => json(res, 502, { error: "bad gateway" }));
  try {
    const client = new ApiClient(stub.origin, async () => "t", { backoffMs: 5 });
    await assert.rejects(() => client.get("/x"), (e: unknown) => e instanceof ApiError && e.kind === "server");
    assert.equal(stub.requests.length, 3);
  } finally {
    await stub.close();
  }
});

test("ApiClient post(): never retried, even on 503 (a retry could run the action twice)", async () => {
  const { startStub, json } = await import("./support/stub.ts");
  const stub = await startStub((_req, res) => json(res, 503, { error: "busy" }));
  try {
    const client = new ApiClient(stub.origin, async () => "t", { backoffMs: 5 });
    await assert.rejects(() => client.post("/x", { a: 1 }), (e: unknown) => e instanceof ApiError && e.kind === "server");
    assert.equal(stub.requests.length, 1);
  } finally {
    await stub.close();
  }
});

test("ApiClient get(): a non-retryable status is not retried", async () => {
  const { startStub, json } = await import("./support/stub.ts");
  const stub = await startStub((_req, res) => json(res, 404, { error: "gone" }));
  try {
    const client = new ApiClient(stub.origin, async () => "t", { backoffMs: 5 });
    await assert.rejects(() => client.get("/x"), (e: unknown) => e instanceof ApiError && e.kind === "not-found");
    assert.equal(stub.requests.length, 1);
  } finally {
    await stub.close();
  }
});

test("ApiClient get(): a Retry-After the client will not wait for is surfaced, not slept on", async () => {
  const { startStub, json } = await import("./support/stub.ts");
  const stub = await startStub((_req, res) => json(res, 429, { error: "slow" }, { "retry-after": "120" }));
  try {
    const client = new ApiClient(stub.origin, async () => "t", { backoffMs: 5 });
    await assert.rejects(() => client.get("/x"), (e: unknown) => e instanceof ApiError && e.kind === "rate-limit");
    assert.equal(stub.requests.length, 1);
  } finally {
    await stub.close();
  }
});

test("ApiClient get(): a server that never answers times out with a clear error (was: hung)", async () => {
  const { startStub } = await import("./support/stub.ts");
  const stub = await startStub(() => { /* never answers */ });
  try {
    const client = new ApiClient(stub.origin, async () => "t", { timeoutMs: 100, getRetries: 1, backoffMs: 5 });
    await assert.rejects(() => client.get("/x"), /timed out/);
    assert.equal(stub.requests.length, 2);
  } finally {
    await stub.close();
  }
});

test("ApiClient get(): the caller's cancel wins over the timeout and is not retried", async () => {
  const { startStub } = await import("./support/stub.ts");
  const stub = await startStub(() => { /* never answers */ });
  try {
    const controller = new AbortController();
    const client = new ApiClient(stub.origin, async () => "t", { timeoutMs: 5000, backoffMs: 5 });
    setTimeout(() => controller.abort(), 50);
    await assert.rejects(() => client.get("/x", { signal: controller.signal }), /cancelled/);
    assert.equal(stub.requests.length, 1);
  } finally {
    await stub.close();
  }
});

test("ApiClient get(): a body that stalls after the headers times out and is retried (was: hung)", async () => {
  const { startStub } = await import("./support/stub.ts");
  let hits = 0;
  const stub = await startStub((_req, res) => {
    hits++;
    if (hits === 1) {
      res.writeHead(200, { "content-type": "application/json", "content-length": "100" });
      res.write("{");
      return; // headers sent, body never finishes
    }
    res.writeHead(200, { "content-type": "application/json" }).end('{"ok":true}');
  });
  try {
    const client = new ApiClient(stub.origin, async () => "t", { timeoutMs: 150, backoffMs: 1 });
    assert.deepEqual(await client.get("/x"), { ok: true });
    assert.equal(hits, 2);
  } finally {
    await stub.close();
  }
});

test("ApiClient post(): a stalled body is a transport error and is not retried", async () => {
  const { startStub } = await import("./support/stub.ts");
  const stub = await startStub((_req, res) => {
    res.writeHead(200, { "content-type": "application/json", "content-length": "100" });
    res.write("{");
  });
  try {
    const client = new ApiClient(stub.origin, async () => "t", { timeoutMs: 150, backoffMs: 1 });
    await assert.rejects(() => client.post("/x", {}), (e: unknown) => e instanceof ApiError && e.kind === "transport");
    assert.equal(stub.requests.length, 1);
  } finally {
    await stub.close();
  }
});
