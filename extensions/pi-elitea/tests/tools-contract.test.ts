import assert from "node:assert/strict";
import { test } from "node:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { registerTools } from "../src/tools.ts";
import { json, startStub, type StubRequest } from "./support/stub.ts";

type ToolDef = {
  name: string;
  execute: (id: string, params: Record<string, unknown>, signal: AbortSignal | undefined, onUpdate: unknown, ctx: unknown) => Promise<{ content: { type: string; text: string }[]; details: Record<string, unknown> }>;
};
type CommandDef = { handler: (args: string, ctx: unknown) => Promise<void> };

function makePi() {
  const tools = new Map<string, ToolDef>();
  const commands = new Map<string, CommandDef>();
  const pi = {
    on() { return () => {}; },
    registerCommand(name: string, def: CommandDef) { commands.set(name, def); },
    registerTool(def: ToolDef) { tools.set(def.name, def); },
    registerMcpServer() {},
    unregisterMcpServer() {},
  } as never;
  const notes: string[] = [];
  const ctx = {
    modelRegistry: { getApiKeyForProvider: async () => "tok-contract" },
    ui: { notify: (text: string) => { notes.push(text); } },
    signal: new AbortController().signal,
    cwd: "/tmp",
  };
  return { pi, tools, commands, ctx, notes };
}

/** A stubbed deployment answering the client-tagged subset the tools use. */
function deployment(origin: () => string) {
  return (req: StubRequest, res: import("node:http").ServerResponse) => {
    const url = req.url.split("?")[0];
    if (req.headers.authorization !== "Bearer tok-contract" && url !== "/.well-known/elitea-client" && !url.endsWith("/.well-known/elitea-client")) {
      return json(res, 401, { error: "unauthenticated" });
    }
    if (url.endsWith("/social/author")) return json(res, 200, { id: "42", personal_project_id: "7" });
    if (url.endsWith("/projects/project/default/1")) return json(res, 200, [{ id: 7, name: "Personal", suspended: false }]);
    if (url.endsWith("/.well-known/elitea-client")) return json(res, 200, { native_auth: null, client_contract: "1.2" });
    if (url.endsWith("/tools/prompt_lib/7")) return json(res, 200, { rows: [{ id: 1, name: "toolkit-a" }] });
    if (url.endsWith("/applications/prompt_lib/7")) return json(res, 200, { rows: [{ id: 2, name: "agent-a" }] });
    if (url.endsWith("/application/prompt_lib/7/2")) return json(res, 200, { id: 2, name: "agent-a" });
    if (url.endsWith("/application/prompt_lib/7/3")) return json(res, 200, { id: 3, name: "pipe-a" });
    if (url.endsWith("/usage/prompt_lib/7/usage")) return json(res, 200, { total: 12 });
    if (url.endsWith("/project_budget/prompt_lib/7/budget")) return json(res, 200, { limit: 100 });
    if (url.endsWith("/conversations/prompt_lib/7")) return json(res, 200, { uuid: "conv" });
    if (url.includes("/messages/prompt_lib/7/conv")) return json(res, 200, { execution_id: "e1", task_id: "t", command_id: "c", response_message_id: "m", events_url: "/api/v2/elitea_core/events/e1", created: true });
    if (url.endsWith("/events/e1")) {
      res.writeHead(200, { "content-type": "text/event-stream" });
      res.end('id: 1\nevent: execution.node_event\ndata: {"type":"text_delta","content":"ok"}\n\nid: 2\nevent: execution.node_event\ndata: {"type":"turn_ended"}\n\n');
      return;
    }
    void origin;
    res.writeHead(404).end();
  };
}

async function setup() {
  const saved = [process.env.ELITEA_ORIGIN, process.env.ELITEA_API_KEY];
  delete process.env.ELITEA_ORIGIN;
  delete process.env.ELITEA_API_KEY;
  let stubOrigin = "";
  const stub = await startStub((req, res) => deployment(() => stubOrigin)(req, res));
  stubOrigin = stub.origin;
  const dir = await mkdtemp(join(tmpdir(), "pi-tools-test-"));
  await writeFile(join(dir, "models.json"), JSON.stringify({ providers: { elitea: { baseUrl: `${stub.origin}/llm/v1` } } }));
  const harness = makePi();
  registerTools(harness.pi, () => dir);
  return {
    ...harness,
    stub,
    async teardown() {
      if (saved[0] === undefined) delete process.env.ELITEA_ORIGIN; else process.env.ELITEA_ORIGIN = saved[0];
      if (saved[1] === undefined) delete process.env.ELITEA_API_KEY; else process.env.ELITEA_API_KEY = saved[1];
      await stub.close();
      await rm(dir, { recursive: true, force: true });
    },
  };
}

async function call(h: Awaited<ReturnType<typeof setup>>, name: string, params: Record<string, unknown> = {}) {
  const tool = h.tools.get(name);
  assert.ok(tool, `tool ${name} is registered`);
  return tool.execute("call", params, undefined, undefined, h.ctx);
}

const CONTRACT: Array<[string, Record<string, unknown>, string, RegExp]> = [
  ["elitea_discovery", {}, "/.well-known/elitea-client", /1\.2/],
  ["elitea_list_toolkits", {}, "/api/v2/elitea_core/tools/prompt_lib/7", /toolkit-a/],
  ["elitea_list_agents", {}, "/api/v2/elitea_core/applications/prompt_lib/7", /agent-a/],
  ["elitea_list_pipelines", {}, "/api/v2/elitea_core/applications/prompt_lib/7", /agent-a/],
  ["elitea_get_agent", { id: 2 }, "/api/v2/elitea_core/application/prompt_lib/7/2", /agent-a/],
  ["elitea_get_pipeline", { id: 3 }, "/api/v2/elitea_core/application/prompt_lib/7/3", /pipe-a/],
  ["elitea_get_usage", {}, "/api/v2/elitea_core/usage/prompt_lib/7/usage", /12/],
  ["elitea_get_budget", {}, "/api/v2/elitea_core/project_budget/prompt_lib/7/budget", /100/],
];

for (const [name, params, path, expected] of CONTRACT) {
  test(`contract: ${name} calls ${path} with the bearer and the client version and returns the body`, async () => {
    const h = await setup();
    try {
      const result = await call(h, name, params);
      assert.equal(result.details.error, undefined, result.content[0].text);
      assert.match(result.content[0].text, expected);
      const hit = h.stub.requests.find((r) => r.url.split("?")[0] === path);
      assert.ok(hit, `${path} was requested`);
      assert.ok(hit.headers["x-client-version"]);
      if (name !== "elitea_discovery") assert.equal(hit.headers.authorization, "Bearer tok-contract");
    } finally {
      await h.teardown();
    }
  });
}

test("contract: a tool reports a 403 as a permission error, not a stack", async () => {
  const saved = process.env.ELITEA_ORIGIN;
  delete process.env.ELITEA_ORIGIN;
  const stub = await startStub((req, res) => {
    const url = req.url.split("?")[0];
    if (url.endsWith("/social/author")) return json(res, 200, { id: "42", personal_project_id: "7" });
    if (url.endsWith("/projects/project/default/1")) return json(res, 200, [{ id: 7, name: "Personal", suspended: false }]);
    return json(res, 403, { message: "no access" });
  });
  const dir = await mkdtemp(join(tmpdir(), "pi-tools-test-"));
  await writeFile(join(dir, "models.json"), JSON.stringify({ providers: { elitea: { baseUrl: `${stub.origin}/llm/v1` } } }));
  try {
    const h = makePi();
    registerTools(h.pi, () => dir);
    const result = await h.tools.get("elitea_get_usage")!.execute("c", {}, undefined, undefined, h.ctx);
    assert.match(result.content[0].text, /Permission denied/);
    assert.equal(result.details.error, true);
  } finally {
    if (saved !== undefined) process.env.ELITEA_ORIGIN = saved;
    await stub.close();
    await rm(dir, { recursive: true, force: true });
  }
});

test("contract: elitea_ask runs the two POSTs and returns the settled answer", async () => {
  const h = await setup();
  try {
    const result = await call(h, "elitea_ask", { agentId: 2, question: "hello" });
    assert.equal(result.details.error, undefined, result.content[0].text);
    assert.match(result.content[0].text, /ok/);
    assert.match(result.content[0].text, /execution e1/);
    const post = h.stub.requests.find((r) => r.method === "POST" && r.url.includes("/messages/"));
    assert.ok(post);
    assert.match(post.url, /execution_contract=agent\.execute\.application\.v1/);
  } finally {
    await h.teardown();
  }
});

test("contract: elitea_ask rejects a bad agent id and an empty question", async () => {
  const h = await setup();
  try {
    assert.match((await call(h, "elitea_ask", { agentId: 0, question: "x" })).content[0].text, /Bad request/);
    assert.match((await call(h, "elitea_ask", { agentId: 1, question: "  " })).content[0].text, /Bad request/);
  } finally {
    await h.teardown();
  }
});

test("contract: elitea_ask_resume continues from the cursor with Last-Event-ID", async () => {
  const h = await setup();
  try {
    const result = await call(h, "elitea_ask_resume", { eventsUrl: "/api/v2/elitea_core/events/e1", cursor: "1" });
    assert.match(result.content[0].text, /ok/);
    const hit = h.stub.requests.find((r) => r.url.endsWith("/events/e1"));
    assert.equal(hit?.headers["last-event-id"], "1");
  } finally {
    await h.teardown();
  }
});

test("contract: elitea_ask_resume refuses an events URL on another origin", async () => {
  const h = await setup();
  try {
    const result = await call(h, "elitea_ask_resume", { eventsUrl: "https://evil.example.com/events/e1" });
    assert.match(result.content[0].text, /different origin/);
    assert.equal(h.stub.requests.filter((r) => r.url.includes("evil")).length, 0);
  } finally {
    await h.teardown();
  }
});

test("contract: /elitea-ask and /elitea-status commands answer through notify", async () => {
  const h = await setup();
  try {
    await h.commands.get("elitea-ask")!.handler("2 hello there", h.ctx);
    assert.match(h.notes.at(-1) ?? "", /ok/);
    await h.commands.get("elitea-ask")!.handler("nonsense", h.ctx);
    assert.match(h.notes.at(-1) ?? "", /Usage/);
    await h.commands.get("elitea-status")!.handler("", h.ctx);
    assert.match(h.notes.at(-1) ?? "", /Origin: http:\/\/127\.0\.0\.1/);
    assert.match(h.notes.at(-1) ?? "", /Signed in: yes/);
    assert.match(h.notes.at(-1) ?? "", /Project: Personal \(#7\)/);
  } finally {
    await h.teardown();
  }
});
