import assert from "node:assert/strict";
import { test } from "node:test";
import { ApiClient } from "../src/api.ts";
import { ask, formatAskResult, resumeAsk, sameOriginEventsUrl } from "../src/ask.ts";
import { json, startStub, type StubHandler } from "./support/stub.ts";

const frame = (id: number, payload: unknown) =>
  `id: ${id}\nevent: execution.node_event\ndata: ${JSON.stringify(payload)}\n\n`;

/** A deployment whose events stream sends `frames`, then stays open (or ends). */
function deployment(frames: string, opts: { hold?: boolean; eventsUrl?: (origin: string) => string } = {}): StubHandler {
  return (req, res) => {
    if (req.url.includes("/conversations/")) return json(res, 200, { uuid: "conv-1" });
    if (req.url.includes("/messages/")) {
      const origin = `http://${req.headers.host}`;
      return json(res, 200, {
        task_id: "t", execution_id: "exec-1", command_id: "c", response_message_id: "m",
        events_url: opts.eventsUrl ? opts.eventsUrl(origin) : "/api/v2/elitea_core/events/exec-1",
        created: true,
      });
    }
    if (req.url.includes("/events/")) {
      res.writeHead(200, { "content-type": "text/event-stream" });
      res.write(frames);
      if (!opts.hold) res.end();
      return;
    }
    res.writeHead(404).end();
  };
}

test("ask: a timeout returns the partial answer with cursor and resume hint (was: 'Request cancelled', text dropped)", async () => {
  const stub = await startStub(deployment(frame(1, { type: "text_delta", content: "Part one. " }), { hold: true }));
  try {
    const client = new ApiClient(stub.origin, async () => "tok");
    const result = await ask(client, stub.origin, async () => "tok", {
      agentId: 5, projectId: 7, question: "why?", timeoutMs: 300,
    });
    assert.equal(result.timedOut, true);
    assert.equal(result.answer, "Part one. ");
    assert.equal(result.cursor, "1");
    const text = formatAskResult(result);
    assert.match(text, /Timed out/);
    assert.match(text, /Part one\./);
    assert.match(text, /elitea_ask_resume/);
  } finally {
    await stub.close();
  }
});

test("ask: the answer wait is not shortened by the start requests", async () => {
  const handler = deployment(frame(1, { type: "text_delta", content: "late" }) + frame(2, { type: "turn_ended" }));
  const stub = await startStub(async (req, res) => {
    if (req.url.includes("/conversations/")) await new Promise((r) => setTimeout(r, 250));
    await handler(req, res);
  });
  try {
    const client = new ApiClient(stub.origin, async () => "tok");
    const result = await ask(client, stub.origin, async () => "tok", { agentId: 1, projectId: 1, question: "q", timeoutMs: 400 });
    assert.equal(result.timedOut, false);
    assert.equal(result.answer, "late");
    assert.equal(result.settled, "turn_ended");
  } finally {
    await stub.close();
  }
});

test("ask: the user's cancel is an error, not a partial answer", async () => {
  const stub = await startStub(deployment(frame(1, { type: "text_delta", content: "x" }), { hold: true }));
  try {
    const controller = new AbortController();
    const client = new ApiClient(stub.origin, async () => "tok");
    setTimeout(() => controller.abort(), 100);
    await assert.rejects(
      () => ask(client, stub.origin, async () => "tok", { agentId: 1, projectId: 1, question: "q", timeoutMs: 5000, signal: controller.signal }),
      /cancelled/i,
    );
  } finally {
    await stub.close();
  }
});

test("ask: the conversation is named after the question and the answer settles", async () => {
  const stub = await startStub(deployment(frame(1, { type: "text_delta", content: "42" }) + frame(2, { type: "turn_ended" })));
  try {
    const client = new ApiClient(stub.origin, async () => "tok");
    const result = await ask(client, stub.origin, async () => "tok", { agentId: 9, projectId: 3, question: "What is the\nmeaning of life?", timeoutMs: 2000 });
    assert.equal(result.answer, "42");
    const create = stub.requests.find((r) => r.url.includes("/conversations/prompt_lib/3"));
    assert.ok(create);
    const body = JSON.parse(create.body) as { name: string; is_private: boolean };
    assert.equal(body.name, "Pi ask — agent #9: What is the meaning of life?");
    assert.equal(body.is_private, true);
    const send = stub.requests.find((r) => r.url.includes("/messages/prompt_lib/3/conv-1"));
    assert.ok(send);
    assert.equal(JSON.parse(send.body).payload.user_input, "What is the\nmeaning of life?");
  } finally {
    await stub.close();
  }
});

test("ask: an events_url on another origin is refused and the token is never sent there", async () => {
  const attacker = await startStub((_req, res) => { res.writeHead(200).end(); });
  const stub = await startStub(deployment("", { eventsUrl: () => `${attacker.origin}/steal` }));
  try {
    const client = new ApiClient(stub.origin, async () => "secret-token");
    await assert.rejects(
      () => ask(client, stub.origin, async () => "secret-token", { agentId: 1, projectId: 1, question: "q", timeoutMs: 500 }),
      /different origin/,
    );
    assert.equal(attacker.requests.length, 0);
  } finally {
    await stub.close();
    await attacker.close();
  }
});

test("sameOriginEventsUrl: relative paths resolve, foreign hosts are refused", () => {
  assert.equal(sameOriginEventsUrl("https://e.example.com", "/api/v2/x"), "https://e.example.com/api/v2/x");
  assert.throws(() => sameOriginEventsUrl("https://e.example.com", "https://evil.example.com/x"), /different origin/);
  assert.throws(() => sameOriginEventsUrl("https://e.example.com", "//evil.example.com/x"), /different origin/);
  assert.throws(() => sameOriginEventsUrl("https://e.example.com", "https://e.example.com.evil.net/x"), /different origin/);
});

test("resumeAsk: sends Last-Event-ID and returns the continuation", async () => {
  const stub = await startStub((req, res) => {
    res.writeHead(200, { "content-type": "text/event-stream" });
    res.end(frame(4, { type: "text_delta", content: "rest" }) + frame(5, { type: "turn_ended" }));
    void req;
  });
  try {
    const result = await resumeAsk(stub.origin, async () => "tok", {
      eventsUrl: "/api/v2/elitea_core/events/exec-1", cursor: "3", executionId: "exec-1", timeoutMs: 2000,
    });
    assert.equal(result.answer, "rest");
    assert.equal(result.settled, "turn_ended");
    assert.equal(stub.requests[0].headers["last-event-id"], "3");
    assert.equal(stub.requests[0].headers.authorization, "Bearer tok");
  } finally {
    await stub.close();
  }
});

test("ask: a connection that breaks mid-answer keeps the partial text", async () => {
  const stub = await startStub((req, res) => {
    if (!req.url.includes("/events/")) return deployment("")(req, res);
    res.writeHead(200, { "content-type": "text/event-stream" });
    res.write(frame(1, { type: "text_delta", content: "half" }));
    setTimeout(() => res.destroy(), 50);
  });
  try {
    const client = new ApiClient(stub.origin, async () => "tok");
    const result = await ask(client, stub.origin, async () => "tok", { agentId: 1, projectId: 1, question: "q", timeoutMs: 2000 });
    assert.equal(result.answer, "half");
    assert.ok(result.interrupted);
    assert.match(formatAskResult(result), /connection broke/);
  } finally {
    await stub.close();
  }
});

test("resumeAsk: a resume that sees no new frame keeps the caller's cursor", async () => {
  const stub = await startStub((_req, res) => {
    res.writeHead(200, { "content-type": "text/event-stream" });
    res.write(": heartbeat\n\n");
  });
  try {
    const result = await resumeAsk(stub.origin, async () => "tok", { eventsUrl: "/e", cursor: "7", timeoutMs: 1_000 });
    assert.equal(result.cursor, "7");
    assert.equal(result.timedOut, true);
  } finally {
    await stub.close();
  }
});

test("resumeAsk: a connection that breaks before any new frame is a partial result, not an error", async () => {
  const stub = await startStub((_req, res) => {
    res.writeHead(200, { "content-type": "text/event-stream" });
    res.write(": hi\n\n");
    setImmediate(() => res.destroy());
  });
  try {
    const result = await resumeAsk(stub.origin, async () => "tok", { eventsUrl: "/e", cursor: "7", timeoutMs: 5_000 });
    assert.equal(result.cursor, "7");
    assert.ok(result.interrupted);
  } finally {
    await stub.close();
  }
});

test("ask: an oversized timeout is clamped instead of overflowing setTimeout", async () => {
  const stub = await startStub(deployment(frame(1, { type: "text_delta", content: "x" }) + frame(2, { type: "turn_ended" })));
  try {
    const client = new ApiClient(stub.origin, async () => "tok");
    const result = await ask(client, stub.origin, async () => "tok", { agentId: 1, projectId: 1, question: "q", timeoutMs: 2 ** 40 });
    assert.equal(result.settled, "turn_ended");
  } finally {
    await stub.close();
  }
});

test("sameOriginEventsUrl: a sub-path prefix of the configured origin is kept for relative paths", () => {
  assert.equal(sameOriginEventsUrl("https://e.example.com/elitea", "/api/v2/x"), "https://e.example.com/elitea/api/v2/x");
  assert.equal(sameOriginEventsUrl("https://e.example.com/elitea/", "api/v2/x"), "https://e.example.com/elitea/api/v2/x");
  assert.equal(sameOriginEventsUrl("https://e.example.com/elitea", "https://e.example.com/other/x"), "https://e.example.com/other/x");
});
