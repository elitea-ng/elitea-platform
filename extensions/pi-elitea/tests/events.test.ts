import assert from "node:assert/strict";
import { test } from "node:test";
import { SseParser, consumeEventsStream } from "../src/events.ts";

const SSE = [
  "id: 1\nevent: execution.node_event\ndata: {\"type\":\"text_delta\",\"content\":\"Hello \"}",
  "",
  "id: 2\nevent: execution.node_event\ndata: {\"type\":\"text_delta\",\"content\":\"world\"}",
  "",
  "id: 3\nevent: execution.node_event\ndata: {\"type\":\"turn_ended\"}",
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

test("consumeEventsStream: accumulates text and ends on turn_ended", async () => {
  const original = globalThis.fetch;
  globalThis.fetch = async () => new Response(SSE, { status: 200, headers: { "content-type": "text/event-stream" } });
  try {
    const result = await consumeEventsStream("https://elitea.example.com/events", {
      token: null, timeoutMs: 5000, signal: new AbortController().signal,
    });
    assert.equal(result.text, "Hello world");
    assert.equal(result.settled, "turn_ended");
    assert.equal(result.failure, undefined);
  } finally {
    globalThis.fetch = original;
  }
});

test("consumeEventsStream: execution.failed ends the stream with the failure", async () => {
  const original = globalThis.fetch;
  const body = [
    "event: execution.failed\ndata: {\"code\":\"model_gateway.incomplete_stream\",\"safe_message\":\"A model failed\",\"retryable\":true}",
    "",
  ].join("\n");
  globalThis.fetch = async () => new Response(body, { status: 200 });
  try {
    const result = await consumeEventsStream("https://elitea.example.com/events", {
      token: null, timeoutMs: 5000, signal: new AbortController().signal,
    });
    assert.equal(result.failure?.code, "model_gateway.incomplete_stream");
    assert.equal(result.settled, "execution.failed");
  } finally {
    globalThis.fetch = original;
  }
});

test("consumeEventsStream: a non-OK events response is a server error", async () => {
  const original = globalThis.fetch;
  globalThis.fetch = async () => new Response(JSON.stringify({ error: "not found" }), { status: 404 });
  try {
    await assert.rejects(
      () => consumeEventsStream("https://elitea.example.com/events", { token: null, timeoutMs: 5000, signal: new AbortController().signal }),
      /Events request failed/,
    );
  } finally {
    globalThis.fetch = original;
  }
});

test("consumeEventsStream: an abort cancels the wait", async () => {
  const original = globalThis.fetch;
  const body = new ReadableStream({ start() {} }); // never enqueues — the reader hangs
  globalThis.fetch = async () => new Response(body, { status: 200 });
  const controller = new AbortController();
  setTimeout(() => controller.abort(), 10);
  try {
    await assert.rejects(
      () => consumeEventsStream("https://elitea.example.com/events", { token: null, timeoutMs: 200, signal: controller.signal }),
      /cancelled/,
    );
  } finally {
    globalThis.fetch = original;
  }
});
