import assert from "node:assert/strict";
import { test } from "node:test";
import { AGENT, ANSWER, CONVERSATION, PARTICIPANT, PROJECT, chunk, failed, finished, node } from "../../../extensions/pi-elitea/tests/support/elitea.ts";
import { run } from "./support/harness.ts";
import { OTHER_AGENT } from "./support/ids.ts";
import { inWorld } from "./support/world.ts";

test("ask: the answer is the only thing on standard output; the project and the wait are said on standard error", async () => {
  await inWorld({ run: { frames: [node("agent_start", null, {}), chunk("Hel"), chunk("lo"), ...finished("Hello there")] } }, async (w) => {
    await w.signIn();
    const result = await run(w.setup(), "ask", AGENT, "What", "is", "up?");
    assert.equal(result.code, 0, result.err);
    assert.equal(result.out, "Hello there\n");
    assert.match(result.err, new RegExp(`Asking agent #${AGENT} in Personal \\(#${PROJECT}, your personal project\\)`));
    // What the server received is what the contract says: the participant row, the question id, the project.
    assert.equal(w.deployment.sent.length, 1);
    assert.equal(w.deployment.sent[0].participant_id, PARTICIPANT);
    assert.deepEqual(w.deployment.sent[0].payload, { user_input: "What is up?" });
    const [create] = w.deployment.bodies("/conversations/");
    assert.equal(create.name, `CLI ask — agent #${AGENT}: What is up?`);
  });
});

test("ask --json: one document with the answer, the ids and the web link; nothing else on standard output", async () => {
  await inWorld({}, async (w) => {
    await w.signIn();
    const result = await run(w.setup(), "ask", AGENT, "why?", "--json");
    assert.equal(result.code, 0);
    assert.deepEqual(JSON.parse(result.out), {
      state: "answered", answer: "ok", conversation: CONVERSATION, answer_id: ANSWER, execution_id: "exec-1",
      project_id: PROJECT, link: `${w.deployment.origin}/app/${PROJECT}/chat/${CONVERSATION}`,
    });
  });
});

test("ask: the question can come from standard input, and a missing one or a name instead of an id is a usage error", async () => {
  await inWorld({}, async (w) => {
    await w.signIn();
    assert.equal((await run(w.setup({ stdin: ["line one", "line two"] }), "ask", AGENT)).code, 0);
    assert.deepEqual(w.deployment.sent[0].payload, { user_input: "line one\nline two" });
    assert.equal((await run(w.setup({ stdinIsTTY: true }), "ask", AGENT)).code, 2);
    const named = await run(w.setup(), "ask", "release-helper", "hi");
    assert.equal(named.code, 2);
    assert.match(named.err, /the agent is its id/);
    // An old agent number is refused with a way forward, and nothing is sent.
    const old = await run(w.setup(), "ask", "5", "hi");
    assert.equal(old.code, 2);
    assert.match(old.err, /5 is an old agent number.*GUID/);
    assert.equal(w.deployment.sent.length, 1, "only the first question of this test was sent");
    assert.equal((await run(w.setup({ stdin: ["  "] }), "ask", AGENT, "-")).code, 2);
    assert.equal((await run(w.setup(), "ask", AGENT, "q", "--timeout", "0")).code, 2);
  });
});

test("ask: a run that fails is exit 1 with the reason on standard error and nothing on standard output", async () => {
  await inWorld({ run: { frames: [chunk("par"), failed("MODEL_ERROR", "The model could not answer.", true)] } }, async (w) => {
    await w.signIn();
    const result = await run(w.setup(), "ask", AGENT, "q");
    assert.equal(result.code, 1);
    assert.equal(result.out, "");
    assert.match(result.err, /The run failed: The model could not answer\./);
    assert.match(result.err, /new try can work/);
  });
});

test("ask: a lost connection is resumed from the cursor, and the answer is whole", async () => {
  await inWorld({ run: { frames: [chunk("Hel"), chunk("lo "), chunk("world"), ...finished("Hello world")], breakAfter: 2 } }, async (w) => {
    await w.signIn();
    const result = await run(w.setup(), "ask", AGENT, "q");
    assert.equal(result.code, 0, result.err);
    assert.equal(result.out, "Hello world\n");
    const streams = w.deployment.requests.filter((r) => r.url.includes("/events"));
    assert.equal(streams.length, 2, "the stream was opened again");
    assert.equal(streams[0].headers["last-event-id"], undefined);
    assert.equal(streams[1].headers["last-event-id"], "102", "from the last frame that was read");
  });
});

test("ask: a run that is still working when the wait ends is exit 6 with the command that reads it later; resume then gets the answer", async () => {
  await inWorld({ run: { frames: [chunk("Hel")] } }, async (w) => {
    await w.signIn();
    const waited = await run(w.setup(), "ask", AGENT, "q", "--timeout", "1");
    assert.equal(waited.code, 6);
    assert.equal(waited.out, "", "a partial answer is never on standard output");
    assert.match(waited.err, /The run continues on the server/);
    const hint = /elitea resume (\S+) (\S+) --project ([0-9a-f-]{36})/.exec(waited.err);
    assert.ok(hint, waited.err);
    assert.deepEqual([hint[1], hint[2], hint[3]], [CONVERSATION, ANSWER, PROJECT]);
    // The run finishes at the server meanwhile.
    const exec = w.deployment.runs.get("exec-1")!;
    exec.frames = [chunk("Hel"), ...finished("Hello, later")];
    const resumed = await run(w.setup(), "resume", hint[1], hint[2], "--project", hint[3]);
    assert.equal(resumed.code, 0, resumed.err);
    assert.equal(resumed.out, "Hello, later\n");
    // Ids that are not ids, and an answer that does not exist.
    assert.equal((await run(w.setup(), "resume", "x", "y")).code, 2);
    const missing = await run(w.setup(), "resume", CONVERSATION, "bb5ea578-4aae-55a8-a361-08dae0136a9e");
    assert.equal(missing.code, 1);
    assert.match(missing.err, /No such answer/);
  });
});

test("ask: Ctrl-C stops waiting, says the run goes on and how to read it, and exits 130", async () => {
  await inWorld({ run: { frames: [chunk("Hel")] } }, async (w) => {
    await w.signIn();
    const stop = new AbortController();
    const pending = run(w.setup({ signal: stop.signal }), "ask", AGENT, "q");
    // Once the stream is open the person presses Ctrl-C.
    for (let i = 0; i < 200 && !w.deployment.requests.some((r) => r.url.includes("/events")); i++) await new Promise((r) => setTimeout(r, 10));
    stop.abort();
    const result = await pending;
    assert.equal(result.code, 130);
    assert.equal(result.out, "");
    assert.match(result.err, /elitea resume /);
  });
});

test("ask: text from the server is made safe before it reaches the terminal", async () => {
  const hostile = "ok \u001b[31mred\u001b[0m \u202ereversed \u009b2J end";
  for (const flags of [[], ["--json"]]) {
    await inWorld({ run: { frames: finished(hostile) } }, async (w) => {
      await w.signIn();
      const result = await run(w.setup(), "ask", AGENT, "q", ...flags);
      assert.equal(result.code, 0);
      assert.ok(!/[\u001b\u202e\u009b]/.test(result.out), `an escape or bidirectional character reached standard output (${flags.join(" ")})`);
      if (flags.length === 0) assert.match(result.out, /\\u\{1b\}\[31mred/);
    });
  }
});

test("ask: an agent that is not in the project or a server that refuses is said plainly", async () => {
  await inWorld({}, async (w) => {
    await w.signIn();
    w.deployment.sent.length = 0;
    const original = w.deployment.intercept;
    w.deployment.intercept = async (req, res) => {
      if (req.method === "POST" && req.url.includes("/conversations/")) {
        res.writeHead(403, { "content-type": "application/json" }).end(JSON.stringify({ error: "forbidden", message: "You may not use this agent." }));
        return true;
      }
      return original ? original(req, res) : false;
    };
    const result = await run(w.setup(), "ask", OTHER_AGENT, "q");
    assert.equal(result.code, 1);
    assert.match(result.err, /Permission denied/);
    assert.equal(w.deployment.sent.length, 0, "no run was started");
  });
});

test("ask: signed out is exit 3, and a busy server (503) is exit 5", async () => {
  await inWorld({}, async (w) => {
    assert.equal((await run(w.setup(), "ask", AGENT, "q")).code, 3);
    await w.signIn();
    const original = w.deployment.intercept;
    w.deployment.intercept = async (req, res) => {
      if (req.url.includes("/projects/project/default")) { res.writeHead(503, { "retry-after": "1" }).end("{}"); return true; }
      return original ? original(req, res) : false;
    };
    assert.equal((await run(w.setup(), "ask", AGENT, "q")).code, 5);
  });
});
