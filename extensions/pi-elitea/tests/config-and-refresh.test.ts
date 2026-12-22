import assert from "node:assert/strict";
import { mkdtemp, writeFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { readEliteaConfig } from "../src/extension.ts";

test("readEliteaConfig: models.json elitea entry wins over env", async () => {
  const dir = await mkdtemp(join(tmpdir(), "pi-elitea-test-"));
  await writeFile(join(dir, "models.json"), JSON.stringify({
    providers: {
      elitea: {
        baseUrl: "https://from-file.example.com/llm/v1/",
        apiKey: "elitea_pat_file",
        api: "openai-responses",
      },
    },
  }));
  const saved = process.env.ELITEA_ORIGIN;
  const savedKey = process.env.ELITEA_API_KEY;
  process.env.ELITEA_ORIGIN = "https://env.example.com";
  process.env.ELITEA_API_KEY = "elitea_pat_env";
  try {
    const config = await readEliteaConfig(dir);
    // env wins for origin and apiKey (headless CI), the file keeps api/baseUrl.
    assert.equal(config.origin, "https://env.example.com");
    assert.equal(config.apiKey, "elitea_pat_env");
    assert.equal(config.baseUrl, "https://from-file.example.com/llm/v1/");
    assert.equal(config.entry?.api, "openai-responses");
  } finally {
    if (saved === undefined) delete process.env.ELITEA_ORIGIN;
    else process.env.ELITEA_ORIGIN = saved;
    if (savedKey === undefined) delete process.env.ELITEA_API_KEY;
    else process.env.ELITEA_API_KEY = savedKey;
    await rm(dir, { recursive: true, force: true });
  }
});

test("readEliteaConfig: file-only origin when no env set", async () => {
  const dir = await mkdtemp(join(tmpdir(), "pi-elitea-test-"));
  await writeFile(join(dir, "models.json"), JSON.stringify({
    providers: { elitea: { baseUrl: "https://from-file.example.com/llm/v1/", apiKey: "elitea_pat_file" } },
  }));
  const savedOrigin = process.env.ELITEA_ORIGIN;
  const savedKey = process.env.ELITEA_API_KEY;
  delete process.env.ELITEA_ORIGIN;
  delete process.env.ELITEA_API_KEY;
  try {
    const config = await readEliteaConfig(dir);
    assert.equal(config.origin, "https://from-file.example.com");
    assert.equal(config.apiKey, "elitea_pat_file");
  } finally {
    if (savedOrigin === undefined) delete process.env.ELITEA_ORIGIN;
    else process.env.ELITEA_ORIGIN = savedOrigin;
    if (savedKey === undefined) delete process.env.ELITEA_API_KEY;
    else process.env.ELITEA_API_KEY = savedKey;
    await rm(dir, { recursive: true, force: true });
  }
});

test("readEliteaConfig: comments and BOM tolerated", async () => {
  const dir = await mkdtemp(join(tmpdir(), "pi-elitea-test-"));
  await writeFile(join(dir, "models.json"), "﻿{\n  // a comment\n  \"providers\": { \"elitea\": { \"baseUrl\": \"https://from-file.example.com/llm/v1/\" } },\n}");
  try {
    const config = await readEliteaConfig(dir);
    assert.equal(config.origin, "https://from-file.example.com");
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test("readEliteaConfig: missing file is not an error", async () => {
  const dir = await mkdtemp(join(tmpdir(), "pi-elitea-test-"));
  try {
    const config = await readEliteaConfig(dir);
    assert.equal(config.origin, undefined);
    assert.equal(config.apiKey, undefined);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

test("refreshModels: fetches the gateway list and attaches the oauth bearer", async () => {
  const { mkdtemp, writeFile, rm } = await import("node:fs/promises");
  const { tmpdir } = await import("node:os");
  const { join } = await import("node:path");
  const { createExtension } = await import("../src/extension.ts");
  const dir = await mkdtemp(join(tmpdir(), "pi-elitea-test-"));
  await writeFile(join(dir, "models.json"), JSON.stringify({
    providers: { elitea: { baseUrl: "https://gateway.example.com/llm/v1/" } },
  }));
  const original = globalThis.fetch;
  const calls: { url: string; headers: Record<string, string> }[] = [];
  globalThis.fetch = async (input: unknown, init?: { headers?: unknown }) => {
    const headers = (init?.headers ?? {}) as Record<string, string>;
    calls.push({ url: String(input), headers });
    return new Response(JSON.stringify({
      data: [
        { id: "model-a", name: "Model A" },
        { id: "model-b", name: "Model B", reasoning: true },
      ],
    }), { status: 200, headers: { "content-type": "application/json" } });
  };
  try {
    const extension = createExtension({ getAgentDir: () => dir });
    const models = (await extension.refreshModels({
      allowNetwork: true,
      signal: new AbortController().signal,
      publish: async () => true,
      credential: { type: "oauth", access: "native-token-1", refresh: "r", expires: 1 },
    } as never)) as Array<{ id: string; reasoning?: boolean }>;
    assert.equal(calls.length, 1);
    assert.equal(calls[0].url, "https://gateway.example.com/llm/v1/models");
    assert.equal(models.length, 2);
    assert.equal(models[0].id, "model-a");
    assert.equal(models[1].reasoning, true);
    // The oauth access token is the bearer, not a stored PAT.
    assert.match(calls[0].headers.Authorization ?? "", /^Bearer native-token-1$/);
  } finally {
    globalThis.fetch = original;
    await rm(dir, { recursive: true, force: true });
  }
});

test("refreshModels: an empty response keeps the last successful list", async () => {
  const { mkdtemp, writeFile, rm } = await import("node:fs/promises");
  const { tmpdir } = await import("node:os");
  const { join } = await import("node:path");
  const { createExtension } = await import("../src/extension.ts");
  const dir = await mkdtemp(join(tmpdir(), "pi-elitea-test-"));
  await writeFile(join(dir, "models.json"), JSON.stringify({
    providers: { elitea: { baseUrl: "https://gateway.example.com/llm/v1/" } },
  }));
  const original = globalThis.fetch;
  let call = 0;
  globalThis.fetch = async () => {
    call++;
    if (call === 1) {
      return new Response(JSON.stringify({ data: [{ id: "model-a" }] }), { status: 200, headers: { "content-type": "application/json" } });
    }
    return new Response(JSON.stringify({ data: [] }), { status: 200, headers: { "content-type": "application/json" } });
  };
  try {
    const extension = createExtension({ getAgentDir: () => dir });
    const first = await extension.refreshModels({
      allowNetwork: true, signal: new AbortController().signal, publish: async () => true,
    } as never);
    assert.equal(first.length, 1);
    const second = await extension.refreshModels({
      allowNetwork: true, signal: new AbortController().signal, publish: async () => true,
    } as never);
    assert.equal(second.length, 1, "empty response keeps the last list");
    assert.equal(second[0].id, "model-a");
  } finally {
    globalThis.fetch = original;
    await rm(dir, { recursive: true, force: true });
  }
});

test("readEliteaConfig: a $ENV apiKey is resolved, a !command is flagged, never taken literally", async () => {
  const dir = await mkdtemp(join(tmpdir(), "pi-elitea-test-"));
  const saved = { key: process.env.ELITEA_API_KEY, tok: process.env.TEST_ELITEA_PAT };
  delete process.env.ELITEA_API_KEY;
  process.env.TEST_ELITEA_PAT = "resolved-pat";
  try {
    await writeFile(join(dir, "models.json"), JSON.stringify({ providers: { elitea: { baseUrl: "https://e.example.com/llm/v1", apiKey: "$TEST_ELITEA_PAT" } } }));
    assert.equal((await readEliteaConfig(dir)).apiKey, "resolved-pat");

    await writeFile(join(dir, "models.json"), JSON.stringify({ providers: { elitea: { baseUrl: "https://e.example.com/llm/v1", apiKey: "!pass elitea" } } }));
    const command = await readEliteaConfig(dir);
    assert.equal(command.apiKey, undefined);
    assert.equal(command.apiKeyIsCommand, true);

    await writeFile(join(dir, "models.json"), JSON.stringify({ providers: { elitea: { baseUrl: "https://e.example.com/llm/v1", apiKey: "${TEST_ELITEA_UNSET}" } } }));
    const missing = await readEliteaConfig(dir);
    assert.equal(missing.apiKey, undefined);
    assert.deepEqual(missing.apiKeyMissingEnv, ["TEST_ELITEA_UNSET"]);
  } finally {
    if (saved.key === undefined) delete process.env.ELITEA_API_KEY; else process.env.ELITEA_API_KEY = saved.key;
    if (saved.tok === undefined) delete process.env.TEST_ELITEA_PAT; else process.env.TEST_ELITEA_PAT = saved.tok;
    await rm(dir, { recursive: true, force: true });
  }
});
