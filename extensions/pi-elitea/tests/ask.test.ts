import assert from "node:assert/strict";
import { test } from "node:test";
import "../src/profile.ts";
import { ApiClient } from "../src/core/api.ts";
import { MAX_ANSWER_CHARS, createConversation, describeOutcome, newQuestionId, sendQuestion, startedIds, webLink } from "../src/core/ask.ts";
import { followTurn, type FollowOptions } from "../src/core/turn.ts";
import {
  AGENT, ANSWER, CONVERSATION, PARTICIPANT, PROJECT, TOKEN, capturedStream, captured, chunk, failed, finished, node, startElitea, type FakeElitea, type Run,
} from "./support/elitea.ts";
import { json } from "./support/stub.ts";
import { OTHER_PROJECT, THIRD_PROJECT, CHAT } from "./support/ids.ts";

async function withElitea(run: Run | undefined, body: (elitea: FakeElitea) => Promise<void>) {
  const elitea = await startElitea(run);
  try {
    await body(elitea);
  } finally {
    await elitea.close();
  }
}

const depsOf = (elitea: FakeElitea) => {
  const getToken = async () => TOKEN;
  return { origin: elitea.origin, getToken, client: new ApiClient(elitea.origin, getToken, { backoffMs: 1 }) };
};

async function ask(elitea: FakeElitea, options: Partial<FollowOptions> & { question?: string } = {}) {
  const deps = depsOf(elitea);
  const questionId = newQuestionId();
  const base = { projectId: PROJECT, question: options.question ?? "why?", questionId, stepMs: 5 };
  const conversation = await createConversation(deps.client, { ...base, agentId: AGENT });
  const ref = await sendQuestion(deps.client, { ...base, conversation });
  return followTurn(deps, ref, { timeoutMs: 5_000, stepMs: 5, ...options });
}

test("ask: a finished run is answered at once, on a stream the server keeps open", async () => {
  await withElitea({ frames: [node("agent_start", null, {}), chunk("Hel"), chunk("lo"), ...finished("Hello")] }, async (elitea) => {
    const from = Date.now();
    const outcome = await ask(elitea);
    assert.equal(outcome.state, "answered");
    assert.equal(outcome.text, "Hello");
    assert.ok(Date.now() - from < 4_000, "the answer must not wait for the timeout");
  });
});

test("ask: the send names the conversation's participant row, not the agent id", async () => {
  await withElitea(undefined, async (elitea) => {
    await ask(elitea, { question: "What is the\nmeaning of life?" });
    assert.equal(elitea.sent[0].participant_id, PARTICIPANT);
    assert.deepEqual(elitea.sent[0].payload, { user_input: "What is the\nmeaning of life?" });
    const [create] = elitea.bodies("/conversations/");
    assert.equal(create.name, `Pi ask — agent #${AGENT}: What is the meaning of life?`);
    assert.equal(create.is_private, true);
    assert.equal(create.client_request_id, elitea.sent[0].question_id);
  });
});

test("ask: only the asked agent's reply is the answer (tool output, thinking and sub-agent text are not)", async () => {
  const child = node("agent_llm_chunk", "child talk", { tool_run_id: "x", metadata: { parent_agent_name: "planner" } });
  await withElitea({
    frames: [captured("rust", "tool_start"), captured("rust", "tool_end"), captured("python", "tool_error"), captured("rust", "subagent_started"), child, node("agent_llm_chunk", null, {}), ...finished("Two results.")],
  }, async (elitea) => {
    assert.equal((await ask(elitea)).text, "Two results.");
  });
});

test("ask: the final reply replaces the streamed text; an intermediate reply does not end the turn", async () => {
  await withElitea({
    frames: [node("agent_response", "Step one.", {}), chunk("Draft"), node("agent_response", "Final.", { finish_reason: "stop", thread_id: "t" })],
  }, async (elitea) => {
    assert.equal((await ask(elitea)).text, "Final.");
  });
});

test("ask: a reply too large for one frame is put together from agent_result_chunk", async () => {
  // events.rs `finish`: fragments with result_chunk_v1, then pipeline_finish and agent_response with null content.
  const piece = (text: string, offset: number, final: boolean) => node("agent_result_chunk", text, { result_chunk_v1: { offset_bytes: offset, total_bytes: 6, sha256: "x", final } });
  await withElitea({
    frames: [chunk("abc"), piece("abc", 0, false), piece("def", 3, true), node("pipeline_finish", null, { finish_reason: "finished" }), node("agent_response", null, { finish_reason: "stop" })],
  }, async (elitea) => {
    assert.equal((await ask(elitea)).text, "abcdef");
  });
});

test("ask: pipeline_finish without a following agent_response still ends the turn", async () => {
  await withElitea({ frames: [chunk("done"), node("pipeline_finish", null, { finish_reason: "finished" })] }, async (elitea) => {
    const outcome = await ask(elitea);
    assert.equal(outcome.state, "answered");
    assert.equal(outcome.text, "done");
  });
});

test("ask: execution.failed is a failure with the server's safe message", async () => {
  // transport/runtimegrpc/output/server.go budgetScopePolicy.
  await withElitea({ frames: [chunk("part"), failed("MEMBER_BUDGET_EXHAUSTED", "Your budget in this project is exhausted.")] }, async (elitea) => {
    const outcome = await ask(elitea);
    assert.equal(outcome.state, "failed");
    const { text } = describeOutcome(outcome, elitea.origin);
    assert.match(text, /Your budget in this project is exhausted/);
    assert.match(text, /part/);
  });
});

test("ask: an llm_error frame ends the turn as failed", async () => {
  await withElitea({ frames: [node("llm_error", "The provider refused the request.", {})] }, async (elitea) => {
    const outcome = await ask(elitea);
    assert.equal(outcome.state, "failed");
    assert.equal(outcome.failure?.message, "The provider refused the request.");
  });
});

test("ask: a run stopped elsewhere is stopped, not failed (stream captured from a stack)", async () => {
  await withElitea(undefined, async (elitea) => {
    elitea.intercept = (req, res) => {
      if (!req.url.endsWith("/events")) return false;
      res.writeHead(200, { "content-type": "text/event-stream" });
      res.write(capturedStream("cancelled.sse"));
      return true;
    };
    const outcome = await ask(elitea);
    assert.equal(outcome.state, "stopped");
    assert.equal(outcome.text, "MOCK: [[mock:slow]] stop ");
  });
});

for (const [worker, name] of [["rust", "sensitive_hitl_interrupt"], ["rust", "hitl_interrupt"], ["python", "hitl_interrupt"], ["python", "mcp_authorization_terminal"]] as const) {
  test(`ask: ${worker}/${name} parks the run: no failure, no hang, and a way to go on`, async () => {
    await withElitea({ frames: [captured(worker, name)] }, async (elitea) => {
      const outcome = await ask(elitea);
      assert.equal(outcome.state, "parked");
      const { text, details } = describeOutcome(outcome, elitea.origin);
      assert.equal(details.state, "parked");
      assert.ok(details.reason);
      assert.equal(details.resumeHint, `elitea_ask_resume conversationId=${CONVERSATION} answerId=${ANSWER}`);
      assert.match(text, /did not fail/);
      assert.ok(text.includes(`${elitea.origin}/app/${PROJECT}/chat/${CHAT}`));
      assert.equal(elitea.bodies("/continue_predict/").length, 0);
    });
  });
}

test("ask: progress pauses do not end the turn (mcp progress, fan-out child, pause_progress)", async () => {
  const child = node("agent_hitl_interrupt", "child", { metadata: { parent_agent_name: "planner", child_thread_id: "child-1" } });
  const progress = { ...captured("rust", "hitl_interrupt") };
  progress.response_metadata = { ...(progress.response_metadata as object), pause_progress: true };
  await withElitea({ frames: [captured("python", "mcp_authorization_progress"), child, progress, ...finished("on")] }, async (elitea) => {
    assert.equal((await ask(elitea)).state, "answered");
  });
});

test("ask: a lost connection resumes after the last cursor and loses no text", async () => {
  await withElitea({ frames: [chunk("one "), chunk("two "), chunk("three"), node("pipeline_finish", null, {})], breakAfter: 2 }, async (elitea) => {
    const outcome = await ask(elitea);
    assert.equal(outcome.state, "answered");
    assert.equal(outcome.text, "one two three");
    const reads = elitea.requests.filter((r) => r.url.endsWith("/events"));
    assert.equal(reads.length, 2);
    assert.equal(reads[1].headers["last-event-id"], "102");
    assert.equal(elitea.sent.length, 1);
  });
});

test("ask: a streamed answer over the limit is read whole from the transcript, or says that it is cut", async () => {
  const long = "x".repeat(50_000);
  await withElitea({ frames: finished(long) }, async (elitea) => {
    // The row is final when the stream ends.
    elitea.intercept = (req) => { if (req.url.endsWith("/events")) elitea.rows.set(ANSWER, { content: long, metadata: { is_error: false } }); return false; };
    const outcome = await ask(elitea, { maxChars: MAX_ANSWER_CHARS });
    assert.equal(outcome.text.length, long.length);
    assert.match(describeOutcome(outcome, elitea.origin).text, /10000 more characters/);
  });
  await withElitea({ frames: finished(long) }, async (elitea) => {
    elitea.intercept = (req, res) => {
      if (req.method !== "GET" || !req.url.includes("/messages/")) return false;
      res.writeHead(403).end();
      return true;
    };
    assert.match(describeOutcome(await ask(elitea, { maxChars: MAX_ANSWER_CHARS }), elitea.origin).text, /This is not the whole answer/);
  });
});

test("ask: ids that are not plain ids start no run and reach no terminal", () => {
  assert.throws(() => startedIds({ execution_id: "exec-1", response_message_id: "x\u001b]0;t" }), /started no run/);
  assert.deepEqual(startedIds({ execution_id: "exec-1", response_message_id: ANSWER }), { executionId: "exec-1", messageId: ANSWER });
});

test("ask: many short connections that each bring a frame are not a lost connection", async () => {
  const parts = ["a", "b", "c", "d", "e", "f", "g", "h"];
  await withElitea({ frames: [...parts.map(chunk), node("pipeline_finish", null, {})], breakAlways: true }, async (elitea) => {
    const outcome = await ask(elitea);
    assert.equal(outcome.state, "answered");
    assert.equal(outcome.text, parts.join(""));
    // Without an answer row the transcript cannot help: only the stream did.
    assert.ok(elitea.requests.filter((r) => r.url.endsWith("/events")).length >= parts.length);
  });
});

test("ask: when the stream does not come back, the transcript gives the answer", async () => {
  await withElitea(undefined, async (elitea) => {
    elitea.intercept = (req, res) => {
      if (!req.url.endsWith("/events")) return false;
      // The run finishes while nobody can read its stream.
      elitea.rows.set(ANSWER, { content: "stored answer", metadata: { is_error: false } });
      res.destroy();
      return true;
    };
    const outcome = await ask(elitea);
    assert.equal(outcome.state, "answered");
    assert.equal(outcome.text, "stored answer");
  });
});

test("ask: pruned frames (execution.replay_reset) are filled from the transcript", async () => {
  await withElitea({ frames: [{ sse: "execution.replay_reset", reason: "progress_retention_window_elapsed" }, chunk("tail"), node("agent_response", null, { finish_reason: "stop" })] }, async (elitea) => {
    elitea.intercept = (req) => {
      if (req.url.endsWith("/events")) elitea.rows.set(ANSWER, { content: "the whole answer", metadata: { is_error: false } });
      return false;
    };
    assert.equal((await ask(elitea)).text, "the whole answer");
  });
});

test("ask: a timeout returns the text so far and says that the run continues", async () => {
  await withElitea({ frames: [chunk("Part one. ")] }, async (elitea) => {
    const outcome = await ask(elitea, { timeoutMs: 200 });
    assert.equal(outcome.state, "running");
    assert.equal(outcome.ended, "timeout");
    const { text } = describeOutcome(outcome, elitea.origin);
    assert.match(text, /Part one\./);
    assert.match(text, /continues on the server/);
    assert.match(text, /elitea_ask_resume/);
  });
});

test("ask: Esc ends the wait, keeps the ids, and does not stop the run", async () => {
  await withElitea({ frames: [chunk("x")] }, async (elitea) => {
    const controller = new AbortController();
    setTimeout(() => controller.abort(), 100);
    const outcome = await ask(elitea, { signal: controller.signal });
    assert.equal(outcome.state, "running");
    assert.equal(outcome.ended, "cancelled");
    assert.equal(outcome.ref.messageId, ANSWER);
    assert.equal(elitea.requests.filter((r) => r.method === "DELETE").length, 0);
  });
});

test("ask: a lost answer to the send is repeated with the same question id and starts one run", async () => {
  await withElitea(undefined, async (elitea) => {
    let drops = 1;
    elitea.intercept = async (req, res) => {
      if (req.method !== "POST" || !req.url.includes("/messages/") || drops-- <= 0) return false;
      res.destroy();
      return true;
    };
    assert.equal((await ask(elitea)).state, "answered");
    const ids = elitea.bodies("/messages/").map((b) => b.question_id);
    assert.equal(ids.length, 2);
    assert.equal(ids[0], ids[1]);
  });
});

test("ask: a full server (503 with Retry-After) is retried; a conflict is not", async () => {
  await withElitea(undefined, async (elitea) => {
    let busy = 1;
    elitea.intercept = (req, res) => {
      if (req.method !== "POST" || !req.url.includes("/messages/") || busy-- <= 0) return false;
      json(res, 503, { error: "execution_capacity_busy" }, { "retry-after": "0" });
      return true;
    };
    assert.equal((await ask(elitea)).state, "answered");
  });
  await withElitea(undefined, async (elitea) => {
    elitea.intercept = (req, res) => {
      if (req.method !== "POST" || !req.url.includes("/messages/")) return false;
      json(res, 409, { error: "local_work_thread", message: "This thread works on files on a computer.", retryable: false });
      return true;
    };
    await assert.rejects(() => ask(elitea), /This thread works on files on a computer/);
    assert.equal(elitea.bodies("/messages/").length, 1);
  });
});

test("ask: a refused events request is named, and the run is still there", async () => {
  await withElitea(undefined, async (elitea) => {
    elitea.runs.clear();
    const outcome = await ask(elitea);
    assert.equal(outcome.state, "running");
    assert.equal(outcome.ended, "refused");
    assert.match(outcome.reason ?? "", /Permission denied/);
  });
});

test("ask: an agent that is not in the created conversation is an error before anything is sent", async () => {
  await withElitea(undefined, async (elitea) => {
    elitea.intercept = (req, res) => {
      if (req.method !== "POST" || !req.url.includes("/conversations/")) return false;
      json(res, 201, { id: "1", uuid: CONVERSATION, participants: [{ id: "00000000-0000-4000-8000-004000000001", entity_name: "user", entity_meta: { id: AGENT } }] });
      return true;
    };
    await assert.rejects(() => ask(elitea), new RegExp(`Agent #${AGENT} is not in the new conversation`));
    assert.equal(elitea.sent.length, 0);
  });
});

test("describeOutcome: server text cannot carry terminal control sequences", () => {
  const outcome = {
    state: "answered" as const, text: "a\u001b[2Jb\u202ec\r\nd",
    ref: { projectId: OTHER_PROJECT, conversationUuid: CONVERSATION, messageId: ANSWER, executionId: "e" },
  };
  const { text } = describeOutcome(outcome, "https://elitea.example.com");
  assert.ok(text.startsWith("a\\u{1b}[2Jb\\u{202e}c\nd"));
});

test("webLink: names the project, so the web app opens the right one", () => {
  assert.equal(webLink("https://elitea.example.com/", { projectId: THIRD_PROJECT, conversationUuid: CONVERSATION }), `https://elitea.example.com/app/${THIRD_PROJECT}/chat/${CONVERSATION}`);
});

test("requireAgent takes a GUID and refuses the rest; an old number is told to use the GUID", async () => {
  const { requireAgent } = await import("../src/ask-tools.ts");
  assert.equal(requireAgent(AGENT.toUpperCase()), AGENT);
  for (const bad of [0, -1, 1.5, "", "abc", null, undefined, {}]) assert.throws(() => requireAgent(bad));
  for (const old of [7, "7"]) assert.throws(() => requireAgent(old), /old agent number.*GUID/);
});
