import assert from "node:assert/strict";
import { test } from "node:test";
import { mkdtemp, writeFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { until } from "./support/pi.ts";
import { registerTools } from "../src/tools.ts";
import { PROJECT, OTHER_PROJECT, THIRD_PROJECT, PROJECT_LIST, USER } from "./support/ids.ts";

function makePi() {
  const servers: Array<{ name: string; config: Record<string, unknown> }> = [];
  const events: Array<{ event: string; handler: (...args: unknown[]) => unknown }> = [];
  const pi = {
    on(event: string, handler: (...args: unknown[]) => unknown) {
      events.push({ event, handler });
      return () => {};
    },
    registerCommand() {},
    registerTool() {},
    registerFlag() {},
    registerMcpServer(name: string, config: Record<string, unknown>) { servers.push({ name, config }); },
    unregisterMcpServer() {},
    appendEntry() {},
    sendUserMessage() {},
    sendMessage() {},
    getFlag() { return undefined; },
    getMcpServers() { return []; },
  } as never;
  const fire = async (event: string, ...args: unknown[]) => {
    for (const e of events.filter((ev) => ev.event === event)) {
      await e.handler(...args);
    }
  };
  const ctx = {
    modelRegistry: {
      getApiKeyForProvider: async () => "tok-test",
    },
    ui: { notify() {} },
    cwd: "/tmp",
    signal: new AbortController().signal,
    hasUI: true,
    mode: "tui",
    isIdle: () => true,
    isProjectTrusted: () => true,
    abort() {},
    hasPendingMessages: () => false,
    shutdown() {},
    getContextUsage: () => undefined,
    compact() {},
    getSystemPrompt: () => "",
  };
  return { pi, servers, fire, ctx };
}

test("session_start registers the project-scoped elitea MCP server", async () => {
  const dir = await mkdtemp(join(tmpdir(), "pi-mcp-test-"));
  await writeFile(join(dir, "models.json"), JSON.stringify({
    providers: { elitea: { baseUrl: "https://elitea.example.com/llm/v1/" } },
  }));
  const original = globalThis.fetch;
  globalThis.fetch = async (url: unknown) => {
    const u = String(url);
    if (u.endsWith("/social/author")) {
      return new Response(JSON.stringify({ id: USER, personal_project_id: PROJECT }), { status: 200 });
    }
    if (u.endsWith(PROJECT_LIST)) {
      return new Response(JSON.stringify([
        { id: OTHER_PROJECT, name: "Home", suspended: false },
        { id: PROJECT, name: "Personal", suspended: false },
      ]), { status: 200 });
    }
    throw new Error(`unexpected url: ${u}`);
  };
  try {
    const { pi, servers, fire, ctx } = makePi();
    registerTools(pi, () => dir);
    await fire("session_start", {}, ctx);
    // The registration is fire-and-forget; wait for the background resolution.
    await until(() => servers.length > 0);
    assert.equal(servers.length, 1);
    assert.equal(servers[0].name, "elitea");
    assert.equal(servers[0].config.url, `https://elitea.example.com/app/${PROJECT}/mcp`);
    assert.deepEqual(servers[0].config.auth, { provider: "elitea" });
  } finally {
    globalThis.fetch = original;
    await rm(dir, { recursive: true, force: true });
  }
});

test("session_start keeps working when the resolver fails", async () => {
  const dir = await mkdtemp(join(tmpdir(), "pi-mcp-test-"));
  const original = globalThis.fetch;
  globalThis.fetch = async () => new Response("{}", { status: 500 });
  try {
    const { pi, servers, fire, ctx } = makePi();
    registerTools(pi, () => dir);
    await fire("session_start", {}, ctx); // must not throw
    assert.equal(servers.length, 0);
  } finally {
    globalThis.fetch = original;
    await rm(dir, { recursive: true, force: true });
  }
});

test("the switch command re-registers the MCP server with the new project URL", async () => {
  const dir = await mkdtemp(join(tmpdir(), "pi-mcp-test-"));
  await writeFile(join(dir, "models.json"), JSON.stringify({
    providers: { elitea: { baseUrl: "https://elitea.example.com/llm/v1/" } },
  }));
  const servers: Array<{ name: string; config: Record<string, unknown> }> = [];
  const commands: Array<{ name: string; handler: (args: string, ctx: unknown) => Promise<void> }> = [];
  const events: Array<{ event: string; handler: (...args: unknown[]) => unknown }> = [];
  const pi = {
    on(event: string, handler: (...args: unknown[]) => unknown) {
      events.push({ event, handler });
      return () => {};
    },
    registerCommand(name: string, opts: { handler: (args: string, ctx: unknown) => Promise<void> }) {
      commands.push({ name, handler: opts.handler });
    },
    registerTool() {},
    registerFlag() {},
    registerMcpServer(name: string, config: Record<string, unknown>) { servers.push({ name, config }); },
    unregisterMcpServer() {},
    appendEntry() {},
    sendUserMessage() {},
    sendMessage() {},
    getFlag() { return undefined; },
    getMcpServers() { return []; },
  } as never;
  const original = globalThis.fetch;
  let projectId = 7;
  globalThis.fetch = async (url: unknown) => {
    const u = String(url);
    if (u.endsWith("/social/author")) {
      return new Response(JSON.stringify({ id: USER, personal_project_id: PROJECT }), { status: 200 });
    }
    if (u.endsWith(PROJECT_LIST)) {
      return new Response(JSON.stringify([
        { id: PROJECT, name: "Personal", suspended: false },
        { id: THIRD_PROJECT, name: "Work", suspended: false },
      ]), { status: 200 });
    }
    throw new Error(`unexpected url: ${u}`);
  };
  try {
    const ctx = { modelRegistry: { getApiKeyForProvider: async () => "tok-test" }, ui: { notify() {} }, cwd: "/tmp", isProjectTrusted: () => true } as never;
    const { registerTools } = await import("../src/tools.ts");
    registerTools(pi, () => dir);
    const { commands: commandList } = { commands };
    // session start: personal project
    for (const e of events.filter((ev) => ev.event === "session_start")) {
      await e.handler({}, ctx);
    }
    await until(() => servers.length > 0);
    assert.equal(servers[0]?.config.url, `https://elitea.example.com/app/${PROJECT}/mcp`);
    // switch to the second project
    const cmd = commandList.find((c) => c.name === "elitea-project");
    assert.ok(cmd, "elitea-project command registered");
    await cmd.handler(`switch ${THIRD_PROJECT}`, ctx);
    await until(() => servers.length > 1);
    const urls = servers.map((s) => s.config.url);
    assert.ok(urls.includes(`https://elitea.example.com/app/${THIRD_PROJECT}/mcp`), `expected a re-registration with project ${THIRD_PROJECT}, got ${urls}`);
  } finally {
    globalThis.fetch = original;
    await rm(dir, { recursive: true, force: true });
  }
});
