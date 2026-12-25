import assert from "node:assert/strict";
import { mkdtemp, readFile, readdir, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { registerAsk } from "../src/ask-tools.ts";
import { registerChats } from "../src/chats.ts";
import { registerTools } from "../src/tools.ts";
import { AGENT, CONVERSATION, startElitea, type FakeElitea } from "./support/elitea.ts";
import { CHAT, OTHER_AGENT, OTHER_PROJECT, PROJECT } from "./support/ids.ts";
import { makePi, withAgentDir, type Entry, type FakePi } from "./support/pi.ts";
import { json } from "./support/stub.ts";

async function scene(body: (h: FakePi, elitea: FakeElitea, session: (entries: Entry[]) => FakePi) => Promise<void>) {
  const elitea = await startElitea();
  try {
    await withAgentDir(elitea.origin, async (dir) => {
      for (let i = 2; i < 6; i++) elitea.runs.set(`exec-${i}`, elitea.runs.get("exec-1")!);
      const session = (entries: Entry[]) => {
        const h = makePi({ entries });
        const shared = registerTools(h.pi, () => dir);
        registerAsk(h.pi, shared);
        registerChats(h.pi, shared);
        return h;
      };
      await body(session([]), elitea, session);
    });
  } finally {
    await elitea.close();
  }
}
const ask = (h: FakePi, params: Record<string, unknown> = {}) => h.call("elitea_ask", { agentId: AGENT, question: "q", ...params });
const uuids = (elitea: FakeElitea) => elitea.sent.map((s) => s.conversation_uuid);

test("continuity: a second question goes to the same conversation, also after /resume or /fork", async () => {
  await scene(async (h, elitea, session) => {
    await ask(h);
    await ask(h);
    // A new Pi process with the entries of the session file.
    await ask(session(structuredClone(h.entries)));
    assert.deepEqual(uuids(elitea), [CONVERSATION, CONVERSATION, CONVERSATION]);
    assert.equal(elitea.conversations.size, 1);
    assert.equal(new Set(elitea.sent.map((s) => s.question_id)).size, 3);
    // A session without the entry does not know the conversation.
    await ask(session([]));
    assert.equal(elitea.conversations.size, 2);
  });
});

test("continuity: 'new' starts a new conversation, and another agent has its own", async () => {
  await scene(async (h, elitea) => {
    await ask(h);
    await ask(h, { conversationId: "new" });
    assert.equal(elitea.conversations.size, 2);
    await ask(h, { agentId: OTHER_AGENT });
    assert.equal(elitea.conversations.size, 3);
  });
});

test("continuity: an id is used only on the deployment and in the project it came from", async () => {
  await scene(async (h, elitea, session) => {
    await ask(h);
    const entry = h.entries[0].data as Record<string, unknown>;
    for (const change of [{ projectId: OTHER_PROJECT }, { origin: "https://elsewhere.example.com" }]) {
      await ask(session([{ type: "custom", customType: "elitea-conversation", data: { ...entry, ...change } }]));
    }
    assert.equal(elitea.conversations.size, 3);
  });
});

test("continuity: an explicit conversation is checked and never replaced", async () => {
  await scene(async (h, elitea) => {
    await ask(h);
    assert.equal((await ask(h, { conversationId: CONVERSATION })).details.conversationId, CONVERSATION);
    const other = await ask(h, { conversationId: "99999999-3c57-4e0f-9f0a-6a3f5f1d2c10" });
    assert.equal(other.isError, true);
    assert.match(other.content[0].text, /Not found/);
    assert.match((await ask(h, { conversationId: CONVERSATION, agentId: OTHER_AGENT })).content[0].text, new RegExp(`Agent #${OTHER_AGENT} does not take part`));
    assert.match((await ask(h, { conversationId: "0192f5e2/../x" })).content[0].text, /must be a UUID/);
    assert.equal(elitea.sent.length, 2);
    assert.equal(elitea.conversations.size, 1);
  });
});

test("continuity: a deleted or busy remembered conversation gives a new one; a named one gives the error", async () => {
  await scene(async (h, elitea) => {
    await ask(h);
    elitea.conversations.delete(CONVERSATION);
    assert.equal((await ask(h)).details.state, "answered");
    assert.notEqual(uuids(elitea).at(-1), CONVERSATION);
    // route.go ErrConversationTurnInFlight.
    const busy = uuids(elitea).at(-1);
    elitea.intercept = (req, res) => {
      if (req.method !== "POST" || !req.url.includes(`/messages/prompt_lib/${PROJECT}/${busy}`)) return false;
      json(res, 409, { error: "agent_regeneration_pending", message: "Another answer in this conversation is still being written.", retryable: true });
      return true;
    };
    assert.match((await ask(h, { conversationId: busy })).content[0].text, /still being written/);
    assert.equal((await ask(h)).details.state, "answered");
    assert.notEqual(uuids(elitea).at(-1), busy);
  });
});

test("/elitea-chats: lists with the state, and completes ids", async () => {
  await scene(async (h) => {
    await ask(h);
    const text = await h.run("elitea-chats", "list");
    assert.match(text, new RegExp(`#${CHAT} Pi ask — agent #${AGENT}: q · 2026-12-21 00:00 · needs you`));
    await h.emit("session_start");
    const complete = h.commands.get("elitea-chats")!.getArgumentCompletions!;
    assert.deepEqual((await complete("res"))?.map((c) => c.value), ["resume "]);
    assert.deepEqual((await complete("resume 0192"))?.map((c) => c.value), [`resume ${CHAT}`]);
    assert.equal(await complete("resume 9999"), null);
    h.token = null;
    assert.match(await h.run("elitea-chats", "list"), /Not signed in/);
  });
});

test("/elitea-chats resume: the next question continues the chosen conversation; new forgets it", async () => {
  await scene(async (h, elitea, session) => {
    await ask(h);
    const other = session([]);
    assert.match(await other.run("elitea-chats", `resume ${CHAT}`), new RegExp(`The next question to Release helper \\(#${AGENT}\\) continues`));
    await ask(other);
    assert.equal(uuids(elitea).at(-1), CONVERSATION);
    await other.run("elitea-chats", `new ${AGENT}`);
    await ask(other);
    assert.notEqual(uuids(elitea).at(-1), CONVERSATION);
  });
});

test("/elitea-chats: the picker resumes, shows and exports", async () => {
  await scene(async (h, elitea) => {
    await ask(h);
    const dir = await mkdtemp(join(tmpdir(), "pi-chats-"));
    (h.ctx as { cwd: string }).cwd = dir;
    try {
      const pick = (d: { options?: string[] }) => d.options?.[0];
      h.answers.push(pick, "Export as Markdown");
      assert.match(await h.run("elitea-chats"), /Exported/);
      await h.run("elitea-chats", `export ${CHAT} json`);
      const files = (await readdir(dir)).sort();
      assert.equal(files.length, 2);
      const markdown = files.find((f) => f.endsWith(".md")) ?? "";
      assert.match(markdown, new RegExp(`^elitea-chat-${PROJECT}-${CHAT}-`));
      assert.match(await readFile(join(dir, markdown), "utf8"), /^# Pi ask/);
      elitea.rows.clear();
      elitea.rows.set("u", { role: "assistant", content: "stored\u001b[2J", metadata: { is_error: false } } as never);
      const shown = await h.run("elitea-chats", `show ${CHAT}`);
      assert.match(shown, /\[assistant\] stored\\u\{1b\}/);
      h.answers.push(undefined);
      await h.run("elitea-chats");
      assert.match(await h.run("elitea-chats", `delete ${CHAT}`), /^Usage/);
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  });
});
