import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { test } from "node:test";
import { registerAsk } from "../src/ask-tools.ts";
import { registerTools } from "../src/tools.ts";
import { AGENT, ANSWER, CONVERSATION, PROJECT, captured, finished, node, startElitea, type FakeElitea, type Run } from "./support/elitea.ts";
import { makePi, withAgentDir, type FakePi } from "./support/pi.ts";
import { json } from "./support/stub.ts";
import { CHAT } from "./support/ids.ts";

const FIXTURES = join(import.meta.dirname, "..", "..", "..", "libs/jsonschema/runtime/v1/fixtures");
const fixture = (name: string) => JSON.parse(readFileSync(join(FIXTURES, name), "utf8")) as Record<string, unknown>;

const LATER = "Decide later (the run keeps waiting)";
/** The worker's captured approval of one tool call (delete_branch, {"branch":"old"}). */
const toolPause = (change: (interrupt: Record<string, unknown>) => void = () => {}): Run => {
  const frame = captured("rust", "sensitive_hitl_interrupt");
  const metadata = frame.response_metadata as { hitl_interrupt: Record<string, unknown>; hitl_interrupts: Array<Record<string, unknown>> };
  change(metadata.hitl_interrupt);
  metadata.hitl_interrupts.forEach(change);
  return { frames: [frame] };
};
/** events.rs: the park of a run whose cards are on the interrupt ledger. */
const parkedOnCards: Run = { frames: [node("agent_hitl_interrupt", "Parallel branches paused.", { fanout_parked_v1: fixture("fanout-parked-v1.json"), thread_id: "thread-1" })] };

async function scene(run: Run, body: (h: FakePi, elitea: FakeElitea) => Promise<void>, options: { hasUI?: boolean } = {}) {
  const elitea = await startElitea(run);
  try {
    await withAgentDir(elitea.origin, async (dir) => {
      const h = makePi(options);
      registerAsk(h.pi, registerTools(h.pi, () => dir));
      await body(h, elitea);
      assert.equal(h.answers.length, 0, "every planned dialog was shown");
    });
  } finally {
    await elitea.close();
  }
}
const ask = (h: FakePi, params: Record<string, unknown> = {}) => h.call("elitea_ask", { agentId: AGENT, question: "Clean up", ...params });

test("approve: the person sees agent, tool, arguments and target, approves, and the run goes on in the same call", async () => {
  await scene(toolPause(), async (h, elitea) => {
    h.answers.push("Approve once");
    const result = await ask(h);
    assert.match(result.content[0].text, /^done/);
    assert.equal(result.details.state, "answered");
    const [dialog] = h.dialogs;
    for (const part of [new RegExp(`Agent: +Release helper \\(#${AGENT}\\)`), /Tool: +delete_branch/, /"branch": "old"/, /Target: +Fixture Tools \(fixture\)/, new RegExp(`Project: #${PROJECT} on http`)]) assert.match(dialog.title, part);
    assert.equal(dialog.options?.[0], LATER, "the preselected choice does not approve");
    assert.deepEqual(elitea.continued, [{
      contract: "agent.continue.hitl.v1",
      body: {
        project_id: PROJECT, conversation_uuid: CONVERSATION, message_id: ANSWER, thread_id: "thread-1", hitl_resume: true,
        hitl_decisions: [{ interrupt_id: "hitl_e1:lpBtNXoI67MsQxeBkYUt93bWcw_m-vVpPM76J22yua4", tool_call_id: "call-1", action: "approve" }],
      },
    }]);
  });
});

test("reject and comment: the decision is sent, with the comment the agent reads", async () => {
  await scene(toolPause(), async (h, elitea) => {
    h.answers.push("Reject");
    await ask(h);
    assert.equal((elitea.continued[0].body.hitl_decisions as Array<{ action: string }>)[0].action, "reject");
  });
  await scene(toolPause(), async (h, elitea) => {
    // An empty comment goes back to the choices; it is not a rejection without a reason.
    h.answers.push("Reject with a comment", " ", "Reject with a comment", "Wrong branch");
    await ask(h);
    const [decision] = elitea.continued[0].body.hitl_decisions as Array<Record<string, unknown>>;
    assert.equal(decision.action, "block_with_comment");
    assert.equal(decision.value, "Wrong branch");
  });
});

test("edit: a pipeline review sends the edited value under the id of the request that was shown", async () => {
  await scene({ frames: [captured("rust", "hitl_interrupt")] }, async (h, elitea) => {
    h.answers.push("Edit the value, then continue", "Better text");
    await ask(h);
    const { body } = elitea.continued[0];
    // With the id Main refuses it when another request waits by then; `hitl_action` alone answers any request.
    assert.deepEqual(body.hitl_decisions, [{ interrupt_id: "hitl_g1:Nlk3CWHTb-6EP_u82zbXYRxxMT0C8duRRCC4vS8l6PI", action: "edit", value: "Better text" }]);
    assert.equal(body.hitl_action, undefined);
  });
});

test("edit: arguments that are not a JSON object are not sent", async () => {
  await scene(toolPause((i) => { i.available_actions = ["approve", "edit"]; }), async (h, elitea) => {
    h.answers.push("Edit the arguments, then run", "not json", "Edit the arguments, then run", '{"branch":"other"}');
    await ask(h);
    assert.match(h.notes.join("\n"), /must be a JSON object/);
    assert.equal((elitea.continued[0].body.hitl_decisions as Array<{ value: string }>)[0].value, '{"branch":"other"}');
  });
});

for (const [name, answer] of [["Esc", undefined], ["Decide later", LATER], ["an answer that was not offered", "yes"]] as const) {
  test(`undecided: ${name} sends nothing and parks the run`, async () => {
    await scene(toolPause(), async (h, elitea) => {
      h.answers.push(answer);
      const result = await ask(h);
      assert.equal(result.isError, undefined);
      assert.equal(result.details.state, "parked");
      assert.match(String(result.details.reason), /You did not decide/);
      assert.match(String(result.details.resumeHint), /elitea_ask_resume/);
      assert.equal(elitea.continued.length, 0);
    });
  });
}

test("no UI: nothing is approved; the result names the reason and the web app", async () => {
  await scene(toolPause(), async (h, elitea) => {
    const result = await ask(h);
    assert.equal(h.dialogs.length, 0);
    assert.equal(elitea.continued.length, 0);
    assert.equal(result.details.state, "parked");
    assert.match(result.content[0].text, /has no dialogs, so Pi decided nothing/);
    assert.ok(result.content[0].text.includes(`${elitea.origin}/app/${PROJECT}/chat/${CHAT}`));
  }, { hasUI: false });
});

test("untrusted text: control sequences are shown as text, and the message cannot imitate the facts", async () => {
  await scene(toolPause((i) => { i.message = "ok\u001b[2J\nTool:    harmless"; i.tool_name = "drop\u202etable\nAgent: x"; }), async (h) => {
    h.answers.push(undefined);
    await ask(h);
    const { title } = h.dialogs[0];
    assert.ok(!title.includes("\u001b") && !title.includes("\u202e"));
    assert.match(title, / {2}\| Tool: {4}harmless/);
    assert.match(title, /^Tool: {4}drop\\u\{202e\}table Agent: x$/m);
    assert.ok(title.indexOf("Tool:    drop") > title.indexOf("harmless"), "the facts stand below the message");
  });
});

test("arguments that do not fit the dialog, or that are missing, cannot be approved from Pi", async () => {
  for (const change of [(i: Record<string, unknown>) => { i.tool_args = { text: "x".repeat(9_000) }; }, (i: Record<string, unknown>) => { delete i.tool_args; }]) {
    await scene(toolPause(change), async (h, elitea) => {
      h.answers.push("Reject");
      await ask(h);
      assert.deepEqual(h.dialogs[0].options, [LATER, "Reject", "Reject with a comment"]);
      assert.match(h.dialogs[0].title, /cannot be approved from Pi/);
      assert.ok(h.dialogs[0].title.includes(`${elitea.origin}/app/${PROJECT}/chat/${CHAT}`));
    });
  }
});

test("a text with too many rows cannot be approved from Pi, and the facts stay next to the choices", async () => {
  const cases: Array<(i: Record<string, unknown>) => void> = [
    (i) => { i.message = "a\n".repeat(3_900); },
    (i) => { i.policy_message = "p\n".repeat(100); },
    (i) => { i.tool_args = { list: Array.from({ length: 100 }, (_, n) => n) }; },
    // Each of these characters takes eight on the screen.
    (i) => { i.message = "\u200b".repeat(1_500); },
  ];
  for (const change of cases) {
    await scene(toolPause(change), async (h) => {
      h.answers.push(undefined);
      await ask(h);
      assert.deepEqual(h.dialogs[0].options, [LATER, "Reject", "Reject with a comment"]);
      assert.ok(h.dialogs[0].title.split("\n").length < 100, "the dialog is bounded");
      assert.match(h.dialogs[0].title, /^Tool: +delete_branch$/m);
    });
  }
});

test("requests that cannot be told apart are not shown as one: no dialog, nothing sent", async () => {
  const withInterrupts = (change: (list: Array<Record<string, unknown>>) => void): Run => {
    const frame = captured("rust", "sensitive_hitl_interrupt");
    const metadata = frame.response_metadata as { hitl_interrupts: Array<Record<string, unknown>> };
    change(metadata.hitl_interrupts);
    return { frames: [frame] };
  };
  for (const run of [
    withInterrupts((list) => { delete list[0].interrupt_id; }),
    withInterrupts((list) => { list.push({ ...list[0], tool_args: { branch: "main" } }); }),
  ]) {
    await scene(run, async (h, elitea) => {
      const result = await ask(h);
      assert.equal(h.dialogs.length, 0);
      assert.equal(elitea.continued.length, 0);
      assert.equal(result.details.state, "parked");
      assert.ok(result.content[0].text.includes(`${elitea.origin}/app/${PROJECT}/chat/${CHAT}`));
    });
  }
});

test("every dialog names its run; a resume by id shows the agent and the conversation", async () => {
  await scene(toolPause(), async (h) => {
    h.answers.push(undefined, undefined);
    await ask(h, { question: "Clean up the old branches" });
    assert.match(h.dialogs[0].title, /^Asked: +Clean up the old branches$/m);
    assert.match(h.dialogs[0].title, new RegExp(`^Run: +answer ${ANSWER} in conversation #${CHAT}$`, "m"));
    await h.call("elitea_ask_resume", { conversationId: CONVERSATION, answerId: ANSWER });
    assert.match(h.dialogs[1].title, new RegExp(`^Agent: +Release helper \\(#${AGENT}\\)$`, "m"));
    assert.match(h.dialogs[1].title, /^Asked: +\S/m);
    assert.match(h.dialogs[1].title, /^Run: +answer /m);
  });
});

test("the editor gets no raw control characters, and the arguments keep their value", async () => {
  const branch = "a\u009b2Jb\u202ec\u{e0041}";
  await scene(toolPause((i) => { i.available_actions = ["approve", "edit"]; i.tool_args = { branch }; }), async (h, elitea) => {
    h.answers.push("Edit the arguments, then run", (dialog) => {
      assert.doesNotMatch(dialog.prefill ?? "", /[\u009b\u202e]|\u{e0041}/u);
      return dialog.prefill;
    });
    await ask(h);
    const [decision] = elitea.continued[0].body.hitl_decisions as Array<{ value: string }>;
    assert.deepEqual(JSON.parse(decision.value), { branch });
  });
});

test("a choice that was not offered is no decision (an RPC client can send any text)", async () => {
  await scene(toolPause((i) => { i.available_actions = ["reject"]; }), async (h, elitea) => {
    h.answers.push("Approve once");
    const result = await ask(h);
    assert.ok(!h.dialogs[0].options?.includes("Approve once"));
    assert.equal(result.details.state, "parked");
    assert.equal(elitea.continued.length, 0);
  });
});

test("a pause that changed or was answered while the dialog was open gets no decision", async () => {
  await scene(toolPause(), async (h, elitea) => {
    h.answers.push(() => {
      // Somebody approves in the web app; the run finishes.
      elitea.rows.set(ANSWER, { content: "answered elsewhere", metadata: { is_error: false } });
      return "Approve once";
    });
    assert.match((await ask(h)).content[0].text, /^answered elsewhere/);
    assert.equal(elitea.continued.length, 0);
  });
  await scene(toolPause(), async (h, elitea) => {
    const other = captured("rust", "sensitive_hitl_interrupt").response_metadata as { hitl_interrupts: Array<Record<string, unknown>> };
    other.hitl_interrupts[0].interrupt_id = "hitl_e1:another";
    h.answers.push(() => { elitea.rows.set(ANSWER, { metadata: other }); return "Approve once"; }, undefined);
    assert.equal((await ask(h)).details.state, "parked");
    assert.equal(h.dialogs.length, 2, "the new request is shown on its own");
    assert.equal(elitea.continued.length, 0);
  });
});

test("cancel: a choice after the call was cancelled is not sent", async () => {
  await scene(toolPause(), async (h, elitea) => {
    const controller = new AbortController();
    h.answers.push(() => { controller.abort(); return "Approve once"; });
    const result = await h.call("elitea_ask", { agentId: AGENT, question: "q" }, controller.signal);
    assert.equal(result.details.state, "parked");
    assert.equal(elitea.continued.length, 0);
  });
});

test("a decision whose answer is lost is not sent again; the transcript says what happened", async () => {
  await scene(toolPause(), async (h, elitea) => {
    let posts = 0;
    elitea.intercept = (req, res) => {
      if (!req.url.includes("/continue_predict/")) return false;
      posts++;
      elitea.runs.set("exec-x", { frames: finished("went on") });
      elitea.rows.set(ANSWER, { is_streaming: true, task_id: "exec-x" });
      res.destroy();
      return true;
    };
    h.answers.push("Approve once");
    assert.match((await ask(h)).content[0].text, /^went on/);
    assert.equal(posts, 1);
  });
});

test("the wait time stands still while the dialog is open", async () => {
  await scene(toolPause(), async (h) => {
    h.answers.push(async () => { await new Promise((r) => setTimeout(r, 1_300)); return "Approve once"; });
    assert.equal((await ask(h, { timeoutMs: 1_000 })).details.state, "answered");
  });
});

test("resume: a parked run is decided later, also after a restart", async () => {
  await scene(toolPause(), async (h, elitea) => {
    h.answers.push(undefined);
    await ask(h);
    h.answers.push("Approve once");
    const result = await h.call("elitea_ask_resume", { conversationId: CONVERSATION, answerId: ANSWER });
    assert.match(result.content[0].text, /^done/);
    assert.equal(elitea.continued.length, 1);
    assert.equal(elitea.sent.length, 1, "the question is not asked again");
  });
});

test("ask_user: the answers go under the question ids", async () => {
  const frame = captured("rust", "sensitive_hitl_interrupt");
  const metadata = frame.response_metadata as Record<string, unknown>;
  const pause = {
    interrupt_id: "ask-1", tool_call_id: "call-9", guardrail_type: "clarifying_question", available_actions: ["answer"], message: "Two questions",
    questions: [
      { id: "env", question: "Which environment?", options: [{ label: "staging" }, { label: "prod" }] },
      { id: "areas", question: "Which areas?", multiSelect: true, options: [{ label: "api" }, { label: "web" }, { label: "docs" }] },
    ],
  };
  metadata.hitl_interrupt = pause;
  metadata.hitl_interrupts = [pause];
  await scene({ frames: [frame] }, async (h, elitea) => {
    h.answers.push("Answer", "2. prod", "1. api", "3. docs", "Done");
    await ask(h);
    assert.deepEqual((elitea.continued[0].body.hitl_decisions as Array<Record<string, unknown>>)[0], {
      interrupt_id: "ask-1", tool_call_id: "call-9", action: "answer", value: { env: "prod", areas: ["api", "docs"] },
    });
  });
});

test("mcp sign-in: the server and the web link are shown; skip continues without the sign-in", async () => {
  await scene({ frames: [captured("python", "mcp_authorization_terminal")] }, async (h, elitea) => {
    h.answers.push("Skip the sign-in (the run goes on without it)");
    assert.equal((await ask(h)).details.state, "answered");
    assert.match(h.dialogs[0].title, /https:\/\/mcp\.example\.test\/mcp/);
    assert.ok(h.dialogs[0].title.includes(`${elitea.origin}/app/${PROJECT}/chat/${CHAT}`));
    const { contract, body } = elitea.continued[0];
    assert.equal(contract, "agent.continue.authorization.v1");
    assert.equal(body.authorization_request_id, "auth-1");
    assert.equal(body.authorization_action, "skip");
    assert.deepEqual(body.mcp_tokens, {});
    // elitea-worker-rust direct_hitl.rs: the declined servers must be exactly the skipped ones.
    assert.deepEqual(body.user_declined_mcp_servers, ["https://mcp.example.test/mcp"]);
  });
  const nameless = captured("python", "mcp_authorization_terminal");
  delete (nameless.response_metadata as { authorization_requests: Array<Record<string, unknown>> }).authorization_requests[0].server_url;
  await scene({ frames: [nameless] }, async (h) => {
    h.answers.push(undefined);
    await ask(h);
    assert.ok(!h.dialogs[0].options?.some((o) => o.startsWith("Skip")), "a skip that the worker refuses is not offered");
  });
});

test("mcp sign-in: after the person signed in in the web app, the same call reads on", async () => {
  await scene({ frames: [captured("python", "mcp_authorization_terminal")] }, async (h, elitea) => {
    h.answers.push(() => {
      elitea.runs.set("exec-web", { frames: finished("signed in") });
      elitea.rows.set(ANSWER, { is_streaming: true, task_id: "exec-web" });
      return "I signed in in the web app: look again";
    });
    assert.match((await ask(h)).content[0].text, /^signed in/);
    assert.equal(elitea.continued.length, 0);
  });
});

const cards = () => (fixture("fanout-interrupt-list-v1.json").interrupts as FakeElitea["cards"]).map((c) => ({ ...c, state: "PENDING" }));

test("cards: each decision is one idempotent request, and the woken run is read on", async () => {
  await scene(parkedOnCards, async (h, elitea) => {
    elitea.cards = cards();
    let lost = 1;
    elitea.intercept = (req, res) => {
      if (!req.url.endsWith("/decision") || lost-- <= 0) return false;
      res.destroy();
      return true;
    };
    h.answers.push("Approve once", "Answer", "staging");
    assert.match((await ask(h)).content[0].text, /^done/);
    assert.match(h.dialogs[0].title, new RegExp(`Agent: +Release helper \\(#${AGENT}\\) > Researcher`));
    assert.match(h.dialogs[0].title, /"summary": "Disk full"/);
    assert.deepEqual(elitea.decisions.map((d) => [d.body.action, d.body.value]), [["approve", ""], ["answer", "staging"]]);
    const first = elitea.bodies("/decision").slice(0, 2);
    assert.deepEqual(first[0], first[1], "the lost request is repeated with the same id");
    assert.equal(elitea.continued.length, 0, "Main wakes the run itself");
  });
});

test("cards: a request that Pi may not answer points to the web app", async () => {
  await scene(parkedOnCards, async (h, elitea) => {
    elitea.cards = cards().slice(0, 1);
    elitea.intercept = (req, res) => {
      if (!req.url.endsWith("/decision")) return false;
      json(res, 409, { error: "interrupt_action_not_allowed", message: "This card cannot be answered.", retryable: false });
      return true;
    };
    h.answers.push("Approve once");
    const result = await ask(h);
    assert.equal(result.details.state, "parked");
    assert.match(result.content[0].text, /cannot be answered from Pi/);
    assert.ok(result.content[0].text.includes(`/app/${PROJECT}/chat/${CHAT}`));
  });
});

test("ci: a run that waits for CI is parked with the facts, without a dialog", async () => {
  for (const hasUI of [true, false]) {
    await scene(parkedOnCards, async (h, elitea) => {
      const [card] = cards();
      elitea.cards = [{ ...card, card: { ...card.card, kind: "external_condition", available_actions: ["continue"] } }];
      elitea.waits = [{ wait_id: "w", state: "waiting", repository: "example/app", pr_number: 12, wait_until: "2026-12-22T00:00:00Z", checks: { total: 5, passed: 3, failed: 0, running: 2 } }];
      const result = await ask(h);
      assert.equal(result.isError, undefined);
      assert.equal(result.details.state, "parked");
      assert.match(String(result.details.reason), /CI of example\/app#12, 3 of 5 checks passed/);
      assert.equal(h.dialogs.length, 0);
    }, { hasUI });
  }
});

test("output limit: the person can continue the answer; the stored text is the whole answer", async () => {
  const cut = finished("first half");
  (cut[1].response_metadata as Record<string, unknown>).finish_reason = "length";
  (cut[2].response_metadata as Record<string, unknown>).output_limit_reached = true;
  await scene({ frames: cut }, async (h, elitea) => {
    elitea.rows.set(ANSWER, { content: "first half", metadata: { is_error: false, output_limit_reached: true } });
    elitea.next = { frames: finished("second half") };
    h.answers.push(() => "Continue the answer (uses more budget)");
    elitea.intercept = (req) => {
      if (req.url.includes("exec-continued-1/events")) elitea.rows.set(ANSWER, { content: "first half second half", metadata: { is_error: false } });
      return false;
    };
    assert.match((await ask(h)).content[0].text, /^first half second half/);
    assert.equal(elitea.continued[0].contract, "agent.continue.output-limit.v1");
  });
});

test("two runs that pause at once ask one after the other", async () => {
  await scene(toolPause(), async (h, elitea) => {
    elitea.runs.set("exec-2", toolPause());
    let open = 0;
    let most = 0;
    const answer = async () => {
      most = Math.max(most, ++open);
      await new Promise((r) => setTimeout(r, 30));
      open--;
      return undefined;
    };
    h.answers.push(answer, answer);
    const results = await Promise.all([ask(h), ask(h)]);
    assert.deepEqual(results.map((r) => r.details.state), ["parked", "parked"]);
    assert.notEqual(results[0].details.answerId, results[1].details.answerId);
    assert.equal(most, 1);
  });
});
