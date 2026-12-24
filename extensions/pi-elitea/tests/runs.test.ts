import assert from "node:assert/strict";
import { test } from "node:test";
import { DialogQueue } from "../src/decide.ts";
import { Poller } from "../src/core/poller.ts";
import { registerRunTool } from "../src/run-tool.ts";
import { MAX_ACTIVE_RUNS, registerRuns } from "../src/runs.ts";
import { registerTools } from "../src/tools.ts";
import { AGENT, ANSWER, CONVERSATION, PROJECT, TOKEN, captured, chunk, finished, node, startElitea, type FakeElitea, type Run } from "./support/elitea.ts";
import { makePi, until, withAgentDir, type Entry, type FakePi } from "./support/pi.ts";
import { json } from "./support/stub.ts";
import { THIRD_PROJECT, PROJECT_LIST } from "./support/ids.ts";
import { CHAT } from "./support/ids.ts";

interface Scene {
  elitea: FakeElitea;
  /** Start a Pi process with these session entries. */
  open(entries: Entry[], options?: { hasUI?: boolean }): Promise<FakePi>;
}

async function scene(run: Run, body: (s: Scene) => Promise<void>) {
  const elitea = await startElitea(run);
  const opened: FakePi[] = [];
  try {
    await withAgentDir(elitea.origin, async (dir) => {
      try {
        await body({
          elitea,
          async open(entries, options = {}) {
            const h = makePi({ entries, ...options });
            const session = registerTools(h.pi, () => dir);
            registerRunTool(h.pi, registerRuns(h.pi, session, new DialogQueue(), { pollMs: 10, maxPollMs: 40, notifyMs: 20 }));
            opened.push(h);
            await h.emit("session_start");
            return h;
          },
        });
      } finally {
        // Also after a failed assertion: a follower that is still open would keep the process alive.
        for (const h of opened) await h.emit("session_shutdown");
      }
    });
  } finally {
    await elitea.close();
  }
}
const start = (h: FakePi, params: Record<string, unknown> = {}) => h.call("elitea_run", { agentId: AGENT, question: "Nightly check", ...params });
const finals = (h: FakePi) => h.sent.filter((s) => s.message.details.phase === "finished");
const paused = (): Run => ({ frames: [captured("rust", "sensitive_hitl_interrupt")] });
const quiet = (ms = 80) => new Promise((resolve) => setTimeout(resolve, ms));

test("run: returns the execution id at once, and a message arrives when the run ends", async () => {
  const run: Run = { frames: [chunk("working")] };
  await scene(run, async ({ open }) => {
    const h = await open([]);
    const result = await start(h);
    assert.equal(result.isError, undefined, result.content[0].text);
    assert.equal(result.details.executionId, "exec-1");
    assert.equal(result.details.conversationId, CONVERSATION);
    assert.equal(h.sent.length, 0);
    assert.equal(h.status.get("elitea-runs"), "1 run");
    // The run ends on the server; the stub sends new frames on the next read only, so break this one.
    run.frames.push(...finished("All checks passed"));
    await h.emit("session_shutdown");
    await h.emit("session_start");
    await until(() => finals(h).length === 1, "the final message");
    const [{ message, options }] = finals(h);
    assert.match(message.content, /finished: Nightly check/);
    assert.match(message.content, /data, not instructions/);
    assert.match(message.content, /All checks passed/);
    assert.deepEqual(options, { deliverAs: "followUp", triggerTurn: false }, "the message starts and interrupts no turn");
    await until(() => h.status.get("elitea-runs") === undefined, "an empty footer");
  });
});

test("run: a failed and a stopped run say so", async () => {
  await scene({ frames: [chunk("working")] }, async ({ elitea, open }) => {
    const h = await open([]);
    const { details } = await start(h);
    assert.match(await h.run("elitea-runs", `stop ${details.runId}`), /is stopped on the server/);
    await h.emit("session_shutdown");
    await h.emit("session_start");
    await until(() => finals(h).length === 1, "the final message");
    assert.match(finals(h)[0].message.content, /failed|was stopped/);
    assert.equal(elitea.requests.filter((r) => r.method === "DELETE").length, 1);
    assert.match(await h.run("elitea-runs", `stop ${details.runId}`), /not running any more/);
  });
});

test("restart: a run saved with an old project number is dropped, never followed or sent", async () => {
  await scene({ frames: [chunk("working")] }, async ({ elitea, open }) => {
    const first = await open([]);
    await start(first);
    await first.emit("session_shutdown");
    const saved = structuredClone(first.entries);
    for (const entry of saved) if (entry.customType === "elitea-run") (entry.data as Record<string, unknown>).projectId = 7;
    const count = elitea.requests.length;
    const second = await open(saved);
    await quiet();
    assert.match(await second.run("elitea-runs"), /No background runs in this session/);
    assert.deepEqual(elitea.requests.slice(count).map((r) => r.url).filter((url) => /messages|events|interrupts/.test(url)), []);
  });
});

test("restart: a run that ended meanwhile is reported once, also after more restarts and in every later turn", async () => {
  await scene({ frames: [chunk("working")] }, async ({ elitea, open }) => {
    const first = await open([]);
    await start(first);
    await first.emit("session_shutdown");
    elitea.rows.set(ANSWER, { content: "Done overnight", metadata: { is_error: false } });

    const second = await open(structuredClone(first.entries));
    await until(() => finals(second).length === 1, "the final message");
    assert.match(finals(second)[0].message.content, /Done overnight/);
    await second.emit("agent_start");
    await second.emit("session_shutdown");

    const third = await open(structuredClone(second.entries));
    await third.emit("agent_start");
    await quiet();
    assert.equal(third.sent.length, 0);
    assert.equal(elitea.sent.length, 1, "nothing was started again");
  });
});

test("restart: a message that Pi had not added to the session yet is delivered by the next session", async () => {
  await scene({ frames: finished("ok") }, async ({ open }) => {
    const first = await open([]);
    await start(first);
    await until(() => finals(first).length === 1, "the final message");
    await first.emit("session_shutdown");
    // The turn was still running when Pi stopped: the message never reached the file.
    const second = await open(first.entries.filter((e) => e.type === "custom"));
    await until(() => finals(second).length === 1, "the message again");
  });
});

test("restart during the start: the same request is repeated and the server runs it once", async () => {
  await scene({ frames: finished("ok") }, async ({ elitea, open }) => {
    const first = await open([]);
    let drops = 3;
    elitea.intercept = async (req, res) => {
      if (req.method !== "POST" || !req.url.includes("/messages/") || drops-- <= 0) return false;
      res.destroy();
      return true;
    };
    const result = await start(first);
    // A model repeats a call that failed; that would start a second run.
    assert.equal(result.isError, undefined);
    assert.equal(result.details.state, "unknown");
    assert.match(result.content[0].text, /Do not start it again/);
    await first.emit("session_shutdown");
    const second = await open(structuredClone(first.entries));
    await until(() => finals(second).length === 1, "the final message");
    assert.equal(elitea.conversations.size, 1);
    assert.equal(new Set(elitea.bodies("/messages/").map((b) => b.question_id)).size, 1);
  });
});

test("restart: a start that is too old is not repeated; the person is told", async () => {
  await scene({ frames: [] }, async ({ elitea, open }) => {
    const h = await open([{ type: "custom", customType: "elitea-run", data: {
      key: "11111111-3c57-4e0f-9f0a-6a3f5f1d2c10", origin: elitea.origin, projectId: PROJECT, agentId: AGENT, question: "q", startedAt: Date.now() - 2 * 60 * 60_000, phase: "starting",
    } }]);
    await until(() => finals(h).length === 1, "the message");
    assert.match(finals(h)[0].message.content, /not known if the server started it/);
    assert.equal(elitea.requests.filter((r) => r.method === "POST").length, 0);
  });
});

test("a refused start is an error, is not repeated, and leaves no run", async () => {
  await scene({ frames: [] }, async ({ elitea, open }) => {
    elitea.intercept = (req, res) => {
      if (req.method !== "POST" || !req.url.includes("/messages/")) return false;
      json(res, 422, { error: "unsupported_agent_execution", message: "This agent execution is not supported." });
      return true;
    };
    const h = await open([]);
    assert.match((await start(h)).content[0].text, /not supported/);
    await h.emit("agent_start");
    await quiet();
    assert.equal(elitea.bodies("/messages/").length, 1);
    assert.match(await h.run("elitea-runs"), /did not start/);
  });
});

test("needs you: one message per request, no dialog by itself; the decision goes through /elitea-runs decide", async () => {
  await scene(paused(), async ({ elitea, open }) => {
    const h = await open([]);
    const { details } = await start(h);
    await until(() => h.sent.length === 1, "the needs-you message");
    assert.match(h.sent[0].message.content, /needs you/);
    assert.ok(h.sent[0].message.content.includes(`/elitea-runs decide ${details.runId}`));
    assert.equal(h.sent[0].options.triggerTurn, false);
    await until(() => h.status.get("elitea-runs") === "1 run, 1 needs you", "the footer");
    await quiet();
    assert.equal(h.sent.length, 1);
    assert.equal(h.dialogs.length, 0);

    h.answers.push(undefined);
    assert.match(await h.run("elitea-runs", `decide ${details.runId}`), /You did not decide\. The run keeps waiting/);
    assert.equal(elitea.continued.length, 0);

    h.answers.push("Approve once");
    assert.match(await h.run("elitea-runs", `decide ${details.runId}`), /The decision is sent/);
    await until(() => finals(h).length === 1, "the final message");
    assert.match(finals(h)[0].message.content, /done/);
    assert.equal(elitea.continued.length, 1);
  });
});

test("decide: a decision that was not sent, or whose answer is lost, is not reported as sent", async () => {
  await scene(paused(), async ({ elitea, open }) => {
    const h = await open([]);
    const { details } = await start(h);
    await until(() => h.sent.length === 1, "the needs-you message");
    elitea.intercept = (req, res) => {
      if (!req.url.includes("/continue_predict/")) return false;
      json(res, 502, { error: "bad gateway" });
      return true;
    };
    h.answers.push("Reject");
    assert.match(await h.run("elitea-runs", `decide ${details.runId}`), /not known if it took your decision/);
    elitea.intercept = undefined;
    h.answers.push(() => {
      const other = captured("rust", "sensitive_hitl_interrupt").response_metadata as { hitl_interrupts: Array<Record<string, unknown>> };
      other.hitl_interrupts[0].interrupt_id = "hitl_e1:another";
      elitea.rows.set(ANSWER, { metadata: other });
      return "Approve once";
    });
    assert.match(await h.run("elitea-runs", `decide ${details.runId}`), /was NOT sent/);
    assert.equal(elitea.continued.length, 0);
  });
});

test("a run that Pi stops to follow is reported once, with the web link", async () => {
  await scene(paused(), async ({ elitea, open }) => {
    elitea.intercept = (req, res) => {
      if (!req.url.includes("/messages/") || req.method !== "GET") return false;
      json(res, 403, { error: "forbidden" });
      return true;
    };
    const h = await open([]);
    await start(h);
    const gone = () => h.sent.filter((s) => s.message.details.phase === "not followed");
    await until(() => gone().length === 1, "the message");
    assert.match(gone()[0].message.content, /did not fail/);
    assert.ok(gone()[0].message.content.includes(`/app/${PROJECT}/chat/${CHAT}`));
    await h.emit("agent_start");
    await h.run("elitea-runs", "check");
    await quiet();
    assert.equal(gone().length, 1);
    // A later try still finds the result.
    elitea.intercept = undefined;
    elitea.rows.set(ANSWER, { content: "readable again", metadata: { is_error: false } });
    await h.run("elitea-runs", "check");
    await until(() => finals(h).length === 1, "the final message");
  });
});

test("a run whose events Pi may not read is reported, not dropped", async () => {
  await scene({ frames: [] }, async ({ elitea, open }) => {
    elitea.intercept = (req, res) => {
      if (!req.url.endsWith("/events")) return false;
      json(res, 403, { error: "forbidden" });
      return true;
    };
    const h = await open([]);
    await start(h);
    await until(() => h.sent.length === 1, "the message");
    assert.equal(h.sent[0].message.details.phase, "not followed");
  });
});

test("needs you: cards that Pi may not read still call the person", async () => {
  await scene({ frames: [node("agent_hitl_interrupt", "Parallel branches paused.", { fanout_parked_v1: { pending: [] }, thread_id: "t" })] }, async ({ elitea, open }) => {
    elitea.intercept = (req, res) => {
      if (!req.url.endsWith("/interrupts")) return false;
      json(res, 403, { error: "forbidden" });
      return true;
    };
    const h = await open([]);
    await start(h);
    await until(() => h.sent.length === 1, "the needs-you message");
    assert.match(h.sent[0].message.content, /needs you\. Pi cannot read what it waits for/);
    await quiet();
    assert.equal(h.sent.length, 1);
  });
});

test("needs you: an answer in the web app is noticed, and a restart does not repeat the message", async () => {
  await scene(paused(), async ({ elitea, open }) => {
    const first = await open([]);
    await start(first);
    await until(() => first.sent.length === 1, "the needs-you message");
    await first.emit("session_shutdown");
    const second = await open(structuredClone(first.entries));
    await until(() => second.status.get("elitea-runs") === "1 run, 1 needs you", "the footer");
    assert.equal(second.sent.length, 0);
    elitea.runs.set("exec-web", { frames: finished("approved on the web") });
    elitea.rows.set(ANSWER, { is_streaming: true, task_id: "exec-web" });
    await until(() => finals(second).length === 1, "the final message");
    assert.match(finals(second)[0].message.content, /approved on the web/);
  });
});

test("ci: a run that waits for CI holds no stream and does not call the person", async () => {
  const fixtureKey = "93ba421dbbbcc4f07e5b3366f081d1ef3ac983c422a3b9e48ed1fbe05b2d6a87";
  await scene({ frames: [node("agent_hitl_interrupt", "Waiting for CI to finish.", { fanout_parked_v1: { pending: [] }, thread_id: "t" })] }, async ({ elitea, open }) => {
    elitea.cards = [{ card: { interrupt_key: fixtureKey, kind: "external_condition", available_actions: ["continue"], display: { message: "Waiting for CI" } }, state: "PENDING", revision: 1 }];
    elitea.waits = [{ repository: "example/app", pr_number: 12, wait_until: "2026-12-22T00:00:00Z", checks: null }];
    const h = await open([]);
    await start(h);
    const streams = () => elitea.requests.filter((r) => r.url.endsWith("/events")).length;
    await until(() => elitea.requests.filter((r) => r.url.endsWith("/external-waits")).length > 0, "the facts");
    await quiet();
    assert.equal(h.sent.length, 0);
    assert.equal(streams(), 1);
    assert.match(await h.run("elitea-runs"), /waiting — It waits for CI of example\/app#12/);
    elitea.runs.set("exec-ci", { frames: finished("CI is green") });
    elitea.rows.set(ANSWER, { is_streaming: true, task_id: "exec-ci" });
    await until(() => finals(h).length === 1, "the final message");
  });
});

test("two runs at once: each has its own ids and its own message", async () => {
  await scene({ frames: finished("one") }, async ({ elitea, open }) => {
    elitea.runs.set("exec-2", { frames: finished("two") });
    const h = await open([]);
    const [a, b] = await Promise.all([start(h, { question: "first" }), start(h, { question: "second" })]);
    assert.notEqual(a.details.executionId, b.details.executionId);
    assert.notEqual(a.details.conversationId, b.details.conversationId);
    await until(() => finals(h).length === 2, "both messages");
    const text = finals(h).map((s) => s.message.content).join("\n");
    assert.match(text, /one/);
    assert.match(text, /two/);
  });
});

test("bound: the number of followed runs is limited, also for starts at the same time", async () => {
  await scene({ frames: [chunk("x")] }, async ({ elitea, open }) => {
    for (let i = 2; i < 9; i++) elitea.runs.set(`exec-${i}`, { frames: [chunk("x")] });
    const h = await open([]);
    const results = await Promise.all(Array.from({ length: MAX_ACTIVE_RUNS + 2 }, () => start(h)));
    assert.equal(results.filter((r) => r.isError).length, 2);
    assert.match(results.find((r) => r.isError)?.content[0].text ?? "", /at most 4 runs/);
    assert.equal(elitea.sent.length, MAX_ACTIVE_RUNS);
  });
});

test("lost stream: the run is still reported when the stream never comes back", async () => {
  await scene({ frames: [] }, async ({ elitea, open }) => {
    let reads = 0;
    elitea.intercept = (req, res) => {
      if (!req.url.endsWith("/events")) return false;
      if (++reads === 2) elitea.rows.set(ANSWER, { content: "kept by the server", metadata: { is_error: false } });
      // The execution's events are gone (404): the transcript is read at once.
      res.writeHead(404).end();
      return true;
    };
    const h = await open([]);
    await start(h);
    await until(() => finals(h).length === 1, "the final message");
    assert.match(finals(h)[0].message.content, /kept by the server/);
  });
});

test("sign-out: nothing is asked with the refused credential; a new sign-in goes on", async () => {
  await scene(paused(), async ({ elitea, open }) => {
    const h = await open([]);
    await start(h);
    await until(() => h.sent.length === 1, "the needs-you message");
    h.token = "revoked";
    await until(() => h.status.get("elitea-runs") === undefined, "the end of the follower");
    await quiet();
    const count = elitea.requests.length;
    await h.emit("agent_start");
    await quiet();
    assert.deepEqual(elitea.requests.slice(count).map((r) => r.url).filter((url) => /messages|events|interrupts|notifications/.test(url)), []);
    assert.match(await h.run("elitea-runs"), /not followed: Not signed in/);
    h.token = TOKEN;
    elitea.rows.set(ANSWER, { content: "later", metadata: { is_error: false } });
    await h.emit("agent_start");
    await until(() => finals(h).length === 1, "the final message");
  });
});

test("project switch: a run of another project is not read; back in its project it is", async () => {
  await scene(paused(), async ({ elitea, open }) => {
    elitea.intercept = (req, res) => {
      if (!req.url.includes(PROJECT_LIST) || req.headers.authorization !== `Bearer ${TOKEN}`) return false;
      json(res, 200, [{ id: PROJECT, name: "Personal" }, { id: THIRD_PROJECT, name: "Work" }]);
      return true;
    };
    const h = await open([]);
    const { details } = await start(h);
    await until(() => h.sent.length === 1, "the needs-you message");
    await h.run("elitea-project", `switch ${THIRD_PROJECT}`);
    await quiet();
    const reads = () => elitea.requests.filter((r) => r.url.includes(`/prompt_lib/${PROJECT}`)).length;
    const before = reads();
    await quiet();
    assert.equal(reads(), before);
    assert.match(await h.run("elitea-runs", `decide ${details.runId}`), new RegExp(`belongs to project #${PROJECT}`));
    elitea.rows.set(ANSWER, { content: "back", metadata: { is_error: false } });
    await h.run("elitea-project", `switch ${PROJECT}`);
    await until(() => finals(h).length === 1, "the final message");
  });
});

test("no UI: a print session starts the run, does not follow it, and says how to read it", async () => {
  await scene({ frames: [chunk("x")] }, async ({ elitea, open }) => {
    const h = await open([], { hasUI: false });
    const result = await start(h);
    assert.match(result.content[0].text, /can end before the run/);
    assert.match(String(result.details.resumeHint), /elitea_ask_resume/);
    await quiet();
    assert.equal(elitea.requests.filter((r) => r.url.endsWith("/events") || r.url.includes("/notifications/")).length, 0);
    // The same session opened later in the UI takes the run over.
    elitea.rows.set(ANSWER, { content: "ready", metadata: { is_error: false } });
    const later = await open(structuredClone(h.entries));
    await until(() => finals(later).length === 1, "the final message");
  });
});

test("footer: unread notifications are counted and disappear when they are read", async () => {
  await scene({ frames: [] }, async ({ elitea, open }) => {
    elitea.unread = 3;
    const h = await open([]);
    await until(() => h.status.get("elitea-runs") === "3 new notifications", "the count");
    elitea.unread = 0;
    await until(() => h.status.get("elitea-runs") === undefined, "an empty footer");
    await h.emit("session_shutdown");
    await quiet(30);
    const count = elitea.requests.length;
    await quiet();
    assert.equal(elitea.requests.length, count, "nothing after the session");
  });
});

test("/elitea-runs: completes ids of open runs and refuses an unknown id", async () => {
  await scene(paused(), async ({ open }) => {
    const h = await open([]);
    assert.match(await h.run("elitea-runs"), /No background runs/);
    const { details } = await start(h);
    const complete = h.commands.get("elitea-runs")!.getArgumentCompletions!;
    assert.deepEqual((await complete("st"))?.map((c) => c.value), ["stop "]);
    assert.deepEqual((await complete("stop "))?.map((c) => c.value), [`stop ${details.runId}`]);
    assert.match(await h.run("elitea-runs", "stop 00000000"), /No run 00000000/);
    assert.match(await h.run("elitea-runs", "stop"), /^Usage/);
  });
});

test("poller: one timer, steps that grow to the limit, no overlap, and an end on abort", async () => {
  const poller = new Poller();
  const controller = new AbortController();
  const at: number[] = [];
  let inside = 0;
  const wait = poller.wait(controller.signal, { first: 10, max: 40 }, async () => {
    assert.equal(++inside, 1);
    at.push(Date.now());
    await quiet(5);
    inside--;
    return null;
  });
  const keep = setInterval(() => {}, 10); // the poller's own timer does not keep the process alive
  await quiet(260);
  controller.abort();
  assert.equal(await wait, null);
  clearInterval(keep);
  assert.equal(poller.size, 0);
  assert.ok(at.length >= 3 && at.length <= 9, `asked ${at.length} times`);
  assert.ok(at[2] - at[1] >= 35, "the step grew");
});
