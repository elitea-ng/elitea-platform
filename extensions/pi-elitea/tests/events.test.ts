import assert from "node:assert/strict";
import { test } from "node:test";
import { ApiError } from "../src/api.ts";
import { SseParser, readEvents } from "../src/events.ts";

const SSE = [
  "id: 1\nevent: execution.node_event\ndata: {\"type\":\"agent_llm_chunk\",\"content\":\"Hello \"}",
  "",
  "id: 2\nevent: execution.node_event\ndata: {\"type\":\"agent_llm_chunk\",\"content\":\"world\"}",
  "",
  "id: 3\nevent: execution.node_event\ndata: {\"type\":\"agent_response\",\"response_metadata\":{\"finish_reason\":\"stop\"}}",
  "",
].join("\n");

test("SseParser dispatches frames across chunks", () => {
  const parser = new SseParser();
  const first = parser.push(SSE.slice(0, 40));
  assert.equal(first.length, 0); // no complete blank line yet
  const second = parser.push(SSE.slice(40));
  assert.ok(second.length >= 2);
  const frames = parser.push("");
  const all = [...first, ...second, ...frames];
  const text = all.map((f) => f.data);
  assert.ok(text.some((d) => d.includes("Hello")));
  assert.ok(text.some((d) => d.includes("world")));
});

test("readEvents: accumulates text and ends on the final agent_response", async () => {
  const original = globalThis.fetch;
  globalThis.fetch = async () => new Response(SSE, { status: 200, headers: { "content-type": "text/event-stream" } });
  try {
    const result = await readEvents("https://elitea.example.com/events", {
      token: null, timeoutMs: 5000, signal: new AbortController().signal,
    });
    assert.equal(result.fold.text, "Hello world");
    assert.equal(result.stop, "ended");
    assert.equal(result.fold.end, "answered");
    assert.equal(result.fold.failure, undefined);
  } finally {
    globalThis.fetch = original;
  }
});

test("readEvents: execution.failed ends the stream with the failure", async () => {
  const original = globalThis.fetch;
  const body = [
    "event: execution.failed\ndata: {\"code\":\"model_gateway.incomplete_stream\",\"safe_message\":\"A model failed\",\"retryable\":true}",
    "",
  ].join("\n");
  globalThis.fetch = async () => new Response(body, { status: 200 });
  try {
    const result = await readEvents("https://elitea.example.com/events", {
      token: null, timeoutMs: 5000, signal: new AbortController().signal,
    });
    assert.equal(result.fold.failure?.code, "model_gateway.incomplete_stream");
    assert.equal(result.fold.end, "failed");
  } finally {
    globalThis.fetch = original;
  }
});

test("readEvents: a refused events request is a typed error", async () => {
  const original = globalThis.fetch;
  globalThis.fetch = async () => new Response(JSON.stringify({ error: "not found" }), { status: 404 });
  try {
    await assert.rejects(
      () => readEvents("https://elitea.example.com/events", { token: null, timeoutMs: 5000, signal: new AbortController().signal }),
      (error: unknown) => error instanceof ApiError && error.kind === "not-found",
    );
  } finally {
    globalThis.fetch = original;
  }
});

test("readEvents: an abort cancels the wait", async () => {
  const original = globalThis.fetch;
  const body = new ReadableStream({ start() {} }); // never enqueues — the reader hangs
  globalThis.fetch = async () => new Response(body, { status: 200 });
  const controller = new AbortController();
  setTimeout(() => controller.abort(), 10);
  try {
    const result = await readEvents("https://elitea.example.com/events", { token: null, timeoutMs: 200, signal: controller.signal });
    assert.equal(result.stop, "cancelled");
  } finally {
    globalThis.fetch = original;
  }
});

const frameOf = (parser: SseParser, text: string) => parser.push(text);

test("SseParser: CRLF framing yields one frame per event (was: empty frame + a second 'message' frame)", () => {
  const parser = new SseParser();
  const frames = frameOf(parser, "id: 1\r\nevent: execution.node_event\r\ndata: {\"content\":\"hi\"}\r\n\r\n");
  assert.equal(frames.length, 1);
  assert.equal(frames[0].event, "execution.node_event");
  assert.equal(frames[0].data, "{\"content\":\"hi\"}");
  assert.equal(frames[0].id, "1");
});

test("SseParser: a CRLF split across chunks is one terminator", () => {
  const parser = new SseParser();
  const all = [
    ...parser.push("event: execution.node_event\r"),
    ...parser.push("\ndata: {\"a\":1}\r"),
    ...parser.push("\n\r"),
    ...parser.push("\n"),
  ];
  assert.equal(all.length, 1);
  assert.equal(all[0].event, "execution.node_event");
  assert.equal(all[0].data, "{\"a\":1}");
});

test("SseParser: lone CR terminators work, and the stream tail flushes", () => {
  const parser = new SseParser();
  const frames = [...parser.push("event: e\rdata: x\r\r"), ...parser.end()];
  assert.equal(frames.length, 1);
  assert.equal(frames[0].data, "x");
  const tail = new SseParser();
  tail.push("data: last");
  assert.equal(tail.end()[0].data, "last");
});

test("SseParser: only one leading space is stripped from a value (was: full trim)", () => {
  const parser = new SseParser();
  const frames = parser.push("data:   two leading, trailing  \ndata:\ndata: x\n\n");
  assert.equal(frames[0].data, "  two leading, trailing  \n\nx");
});

test("readEvents: a CRLF server's answer is read in full", async () => {
  const original = globalThis.fetch;
  const body = [
    "id: 1\r\nevent: execution.node_event\r\ndata: {\"type\":\"agent_llm_chunk\",\"content\":\"Hello \"}\r\n\r\n",
    "id: 2\r\nevent: execution.node_event\r\ndata: {\"type\":\"agent_llm_chunk\",\"content\":\"CRLF\"}\r\n\r\n",
    "id: 3\r\nevent: execution.node_event\r\ndata: {\"type\":\"agent_response\",\"response_metadata\":{\"finish_reason\":\"stop\"}}\r\n\r\n",
  ].join("");
  globalThis.fetch = async () => new Response(body, { status: 200 });
  try {
    const result = await readEvents("https://elitea.example.com/events", { token: "t", timeoutMs: 1000 });
    assert.equal(result.fold.text, "Hello CRLF");
    assert.equal(result.stop, "ended");
    assert.equal(result.fold.end, "answered");
  } finally {
    globalThis.fetch = original;
  }
});

test("readEvents: a connection without a byte for too long is lost, so the reader can reconnect", async () => {
  const original = globalThis.fetch;
  globalThis.fetch = async () => new Response(new ReadableStream({ start() {} }), { status: 200 });
  try {
    const result = await readEvents("https://elitea.example.com/events", { token: "t", timeoutMs: 5_000, silenceMs: 20, cursor: "7" });
    assert.equal(result.stop, "lost");
    assert.equal(result.cursor, "7");
  } finally {
    globalThis.fetch = original;
  }
});
