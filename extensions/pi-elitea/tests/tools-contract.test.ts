import assert from "node:assert/strict";
import { test } from "node:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { registerTools } from "../src/tools.ts";
import { registerAsk } from "../src/ask-tools.ts";
import { ANSWER, CONVERSATION, PARTICIPANT, captured, chunk, finished, startElitea } from "./support/elitea.ts";
import { json, startStub } from "./support/stub.ts";
import { AGENT, OTHER_AGENT, PROJECT, PROJECT_LIST, TOOLKIT, USER } from "./support/ids.ts";

type ToolDef = {
  name: string;
  execute: (id: string, params: Record<string, unknown>, signal: AbortSignal | undefined, onUpdate: unknown, ctx: unknown) => Promise<{ content: { type: string; text: string }[]; details: Record<string, unknown>; isError?: boolean }>;
};
type CommandDef = { handler: (args: string, ctx: unknown) => Promise<void> };

function makePi() {
  const tools = new Map<string, ToolDef>();
  const commands = new Map<string, CommandDef>();
  const pi = {
    on() { return () => {}; },
    registerCommand(name: string, def: CommandDef) { commands.set(name, def); },
    registerTool(def: ToolDef) { tools.set(def.name, def); },
    registerFlag() {},
    getFlag() { return undefined; },
    registerMcpServer() {},
    unregisterMcpServer() {},
    appendEntry() {},
  } as never;
  const notes: string[] = [];
  const ctx = {
    modelRegistry: { getApiKeyForProvider: async () => "tok-contract" },
    ui: { notify: (text: string) => { notes.push(text); } },
    signal: new AbortController().signal,
    cwd: "/tmp",
    isProjectTrusted: () => true,
  };
  return { pi, tools, commands, ctx, notes };
}

async function setup() {
  const saved = [process.env.ELITEA_ORIGIN, process.env.ELITEA_API_KEY];
  delete process.env.ELITEA_ORIGIN;
  delete process.env.ELITEA_API_KEY;
  const stub = await startElitea();
  stub.intercept = (req, res) => {
    const url = req.url.split("?")[0];
    if (req.headers.authorization !== "Bearer tok-contract") return false;
    if (url.endsWith(`/tools/prompt_lib/${PROJECT}`)) return json(res, 200, { rows: [{ id: TOOLKIT, name: "toolkit-a" }], total: 1 }), true;
    if (url.endsWith(`/applications/prompt_lib/${PROJECT}`)) return json(res, 200, { rows: [{ id: AGENT, name: "agent-a" }], total: 1 }), true;
    if (url.endsWith(`/application/prompt_lib/${PROJECT}/${AGENT}`)) return json(res, 200, { id: AGENT, name: "agent-a" }), true;
    if (url.endsWith(`/application/prompt_lib/${PROJECT}/${OTHER_AGENT}`)) return json(res, 200, { id: OTHER_AGENT, name: "pipe-a" }), true;
    if (url.endsWith(`/usage/prompt_lib/${PROJECT}/usage`)) return json(res, 200, { total: 12 }), true;
    if (url.endsWith(`/project_budget/prompt_lib/${PROJECT}/budget`)) return json(res, 200, { limit: 100 }), true;
    return false;
  };
  const dir = await mkdtemp(join(tmpdir(), "pi-tools-test-"));
  await writeFile(join(dir, "models.json"), JSON.stringify({ providers: { elitea: { baseUrl: `${stub.origin}/llm/v1` } } }));
  const harness = makePi();
  registerAsk(harness.pi, registerTools(harness.pi, () => dir));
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
  ["elitea_list_toolkits", {}, `/api/v2/elitea_core/tools/prompt_lib/${PROJECT}`, /toolkit-a/],
  ["elitea_list_agents", {}, `/api/v2/elitea_core/applications/prompt_lib/${PROJECT}`, /agent-a/],
  ["elitea_list_pipelines", {}, `/api/v2/elitea_core/applications/prompt_lib/${PROJECT}`, /agent-a/],
  ["elitea_get_agent", { id: AGENT }, `/api/v2/elitea_core/application/prompt_lib/${PROJECT}/${AGENT}`, /agent-a/],
  ["elitea_get_pipeline", { id: OTHER_AGENT }, `/api/v2/elitea_core/application/prompt_lib/${PROJECT}/${OTHER_AGENT}`, /pipe-a/],
  ["elitea_get_usage", {}, `/api/v2/elitea_core/usage/prompt_lib/${PROJECT}/usage`, /12/],
  ["elitea_get_budget", {}, `/api/v2/elitea_core/project_budget/prompt_lib/${PROJECT}/budget`, /100/],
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
    if (url.endsWith("/social/author")) return json(res, 200, { id: USER, personal_project_id: PROJECT });
    if (url.endsWith(PROJECT_LIST)) return json(res, 200, [{ id: PROJECT, name: "Personal", suspended: false }]);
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
    assert.equal(result.isError, true, "Pi must show a failed call as failed");
  } finally {
    if (saved !== undefined) process.env.ELITEA_ORIGIN = saved;
    await stub.close();
    await rm(dir, { recursive: true, force: true });
  }
});

test("contract: elitea_ask runs the two POSTs and returns the settled answer", async () => {
  const h = await setup();
  try {
    const result = await call(h, "elitea_ask", { agentId: AGENT, question: "hello" });
    assert.equal(result.isError, undefined, result.content[0].text);
    assert.match(result.content[0].text, /^ok/);
    assert.equal(result.details.state, "answered");
    assert.equal(result.details.conversationId, CONVERSATION);
    assert.equal(h.stub.sent[0].participant_id, PARTICIPANT);
  } finally {
    await h.teardown();
  }
});

test("contract: a long answer reaches the model whole (was: cut at 6000 characters together with its ids)", async () => {
  const h = await setup();
  try {
    h.stub.runs.set("exec-1", { frames: finished("x".repeat(20_000)) });
    const { text } = (await call(h, "elitea_ask", { agentId: AGENT, question: "hello" })).content[0];
    assert.ok(text.includes("x".repeat(20_000)));
    assert.ok(text.includes(ANSWER));
  } finally {
    await h.teardown();
  }
});

test("contract: elitea_ask rejects a bad agent id and an empty question", async () => {
  const h = await setup();
  try {
    assert.match((await call(h, "elitea_ask", { agentId: 0, question: "x" })).content[0].text, /Bad request/);
    assert.match((await call(h, "elitea_ask", { agentId: "7", question: "x" })).content[0].text, /old agent number/);
    assert.match((await call(h, "elitea_ask", { agentId: AGENT, question: "  " })).content[0].text, /Bad request/);
  } finally {
    await h.teardown();
  }
});

test("contract: elitea_ask uses the tool call's own cancel signal", async () => {
  const h = await setup();
  try {
    h.stub.runs.set("exec-1", { frames: [chunk("x")] });
    const controller = new AbortController();
    setTimeout(() => controller.abort(), 150);
    const result = await h.tools.get("elitea_ask")!.execute("c", { agentId: AGENT, question: "q" }, controller.signal, undefined, h.ctx);
    assert.equal(result.details.state, "running");
    assert.match(result.content[0].text, /You stopped waiting/);
  } finally {
    await h.teardown();
  }
});

test("contract: elitea_ask_resume reads the same answer again after a restart and starts nothing", async () => {
  const h = await setup();
  try {
    h.stub.rows.set(ANSWER, { is_streaming: true, task_id: "exec-1" });
    const running = await call(h, "elitea_ask_resume", { conversationId: CONVERSATION, answerId: ANSWER });
    assert.match(running.content[0].text, /^ok/);
    h.stub.rows.set(ANSWER, { content: "stored", metadata: { is_error: false } });
    assert.match((await call(h, "elitea_ask_resume", { conversationId: CONVERSATION, answerId: ANSWER })).content[0].text, /^stored/);
    // A paused answer keeps its pause in the row's metadata (API_CONTRACT.md, "Answering a pause").
    h.stub.rows.set(ANSWER, { metadata: captured("rust", "sensitive_hitl_interrupt").response_metadata as Record<string, unknown> });
    assert.equal((await call(h, "elitea_ask_resume", { conversationId: CONVERSATION, answerId: ANSWER })).details.state, "parked");
    assert.equal(h.stub.requests.filter((r) => r.method === "POST").length, 0);
  } finally {
    await h.teardown();
  }
});

test("contract: elitea_ask_resume refuses an id that is not a UUID and an answer of another project", async () => {
  const h = await setup();
  try {
    assert.match((await call(h, "elitea_ask_resume", { conversationId: "../../x", answerId: ANSWER })).content[0].text, /must be a UUID/);
    const missing = await call(h, "elitea_ask_resume", { conversationId: CONVERSATION, answerId: ANSWER });
    assert.match(missing.content[0].text, /No such answer in the project Personal/);
    assert.equal(missing.isError, true);
  } finally {
    await h.teardown();
  }
});

test("contract: /elitea-ask and /elitea-status commands answer through notify", async () => {
  const h = await setup();
  try {
    await h.commands.get("elitea-ask")!.handler(`${AGENT} hello there`, h.ctx);
    assert.match(h.notes.at(-1) ?? "", /^ok/);
    await h.commands.get("elitea-ask")!.handler("nonsense", h.ctx);
    assert.match(h.notes.at(-1) ?? "", /Usage/);
    await h.commands.get("elitea-status")!.handler("", h.ctx);
    assert.match(h.notes.at(-1) ?? "", /Origin: http:\/\/127\.0\.0\.1/);
    assert.match(h.notes.at(-1) ?? "", /Signed in: yes/);
    assert.match(h.notes.at(-1) ?? "", new RegExp(`Project: Personal \\(#${PROJECT}\\)`));
  } finally {
    await h.teardown();
  }
});
