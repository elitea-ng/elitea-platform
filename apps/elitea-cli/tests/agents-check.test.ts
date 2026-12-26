import assert from "node:assert/strict";
import { mkdir, mkdtemp, readFile, readdir, stat, symlink, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { file, serveAgentFiles, type AgentFilesState } from "./support/agent-files.ts";
import { agentFile, guid, serveAgents } from "./support/agents.ts";
import { run } from "./support/harness.ts";
import { inWorld, type World } from "./support/world.ts";

const KEY = "elitea_pat_0f9a8b7c_5e4d3c2b1a09f8e7d6c5b4a39281706f";

async function directory(files: Record<string, Buffer | string>): Promise<string> {
  const dir = await mkdtemp(join(tmpdir(), "elitea-files-"));
  for (const [name, bytes] of Object.entries(files)) {
    await mkdir(join(dir, name, ".."), { recursive: true });
    await writeFile(join(dir, name), bytes);
  }
  return dir;
}

async function ready(w: World): Promise<AgentFilesState> {
  const state = serveAgentFiles(w.deployment);
  await w.signIn();
  return state;
}

const snapshot = async (dir: string) => Promise.all((await readdir(dir)).sort().map(async (n) => [n, await readFile(join(dir, n), "base64"), (await stat(join(dir, n))).mtimeMs]));

test("validate: a file with a problem exits 7 and names the path; the others are still checked", async () => {
  await inWorld({}, async (w) => {
    const state = await ready(w);
    state.problems.set("broken", [{ code: "unknown_key", message: "the key tier is not part of the file", path: "tier" }]);
    const dir = await directory({ "ok.agent.md": file("ok"), "sub/broken.agent.md": file("broken") });
    const result = await run(w.setup(), "agents", "validate", dir);
    assert.equal(result.code, 7);
    assert.match(result.out, /^problem\s+sub\/broken\.agent\.md$/m);
    assert.match(result.out, /tier: the key tier is not part of the file \(unknown_key\)/);
    assert.match(result.out, /^create\s+ok\.agent\.md$/m);
    assert.match(result.err, /2 files, 1 problem\./);
  });
});

test("validate: clean files exit 0, and nothing is written in the directory or on the server", async () => {
  await inWorld({}, async (w) => {
    const state = await ready(w);
    const dir = await directory({ "a.agent.md": file("a"), "b.agent.md": file("b") });
    const before = await snapshot(dir);
    const result = await run(w.setup(), "agents", "validate", dir);
    assert.equal(result.code, 0, result.err);
    assert.equal(state.applies.length, 0);
    assert.equal(state.plans.length, 2);
    assert.deepEqual(await snapshot(dir), before);
    assert.deepEqual(w.deployment.requests.filter((r) => r.method !== "GET" && !r.url.endsWith(":plan") && !r.url.includes("/auth/")).map((r) => r.method + r.url), []);
  });
});

test("validate --json: one stable document, the same twice, with exit 7 for a problem and no secret", async () => {
  await inWorld({}, async (w) => {
    const state = await ready(w);
    w.deployment.apiKeys.add(KEY);
    state.problems.set("b", [{ code: "bad", message: `the value ${KEY} is a credential` }]);
    const dir = await directory({ "a.agent.md": file("a"), "b.agent.md": file("b") });
    const env = { ...w.env, ELITEA_API_KEY: KEY };
    const first = await run({ env }, "agents", "validate", dir, "--json");
    const second = await run({ env }, "agents", "validate", dir, "--json");
    assert.equal(first.code, 7);
    assert.equal(first.out, second.out);
    const doc = JSON.parse(first.out);
    assert.deepEqual(doc.files.map((f: { path: string }) => f.path), ["a.agent.md", "b.agent.md"]);
    assert.equal(doc.problems, 1);
    assert.ok(!`${first.out}${first.err}`.includes(KEY));
    assert.match(first.out, /elitea_pat_\[hidden\]/);
  });
});

test("diff: shows each path that would change, what changed outside Git, and a server agent with no file as information", async () => {
  await inWorld({}, async (w) => {
    const state = await ready(w);
    state.entities.set("changed", { key: "changed", revision: 3, digest: "old", appliedRevision: 2 });
    state.entities.set("same", { key: "same", revision: 1, digest: "x", appliedRevision: 1 });
    serveAgents(w.deployment, [
      { id: guid(1), name: "Changed", key: "changed", bytes: Buffer.alloc(0) },
      { id: guid(2), name: "Only On Server", key: "only-on-server", bytes: Buffer.alloc(0) },
    ]);
    const dir = await directory({ "changed.agent.md": file("changed", "new text") });
    const result = await run(w.setup(), "agents", "diff", dir);
    assert.equal(result.code, 0, result.err);
    assert.match(result.out, /^update\s+changed\.agent\.md/m);
    assert.match(result.out, /instructions: "old" -> "new"/);
    assert.match(result.out, /changed outside Git: instructions: "a" -> "b"/);
    assert.match(result.out, /^on server\s+only-on-server\s+\(Only On Server\): no file here; apply never deletes/m);
    const asJson = JSON.parse((await run(w.setup(), "agents", "diff", dir, "--json")).out);
    assert.equal(asJson.files[0].changed_outside_git.length, 1);
    assert.deepEqual(asJson.on_server_only, [{ key: "only-on-server", name: "Only On Server" }]);
  });
});

test("diff: marks a version that runs live, and what --allow-live would do", async () => {
  await inWorld({}, async (w) => {
    const state = await ready(w);
    serveAgents(w.deployment, []);
    state.entities.set("nightly", { key: "nightly", revision: 1, digest: "x", appliedRevision: 1 });
    state.live.set("nightly", [{ kind: "schedule" }, { kind: "webhook", state: "paused", granted: true }]);
    const dir = await directory({ "nightly.agent.md": file("nightly", "changed") });
    const plain = await run(w.setup(), "agents", "diff", dir);
    assert.match(plain.out, /runs live: schedule/);
    assert.match(plain.out, /runs live: webhook \(paused\), with a grant to run without asking/);
    assert.match(plain.out, /apply is refused without --allow-live/);
    const allowed = await run(w.setup(), "agents", "diff", dir, "--allow-live");
    assert.match(allowed.out, /--allow-live is used for this file/);
    assert.equal(state.plans.at(-1)?.query.allow_live, "true");
    assert.equal(state.plans.at(0)?.query.allow_live, undefined);
  });
});

test("validate: a symbolic link, two files with one key, a circle of attached agents and an empty directory are each reported", { skip: process.platform === "win32" }, async () => {
  await inWorld({}, async (w) => {
    const state = await ready(w);
    state.dependsOn.set("a", ["b"]);
    state.dependsOn.set("b", ["a"]);
    const dir = await directory({ "a.agent.md": file("a"), "b.agent.md": file("b"), "x/dup.agent.md": file("a"), "ok.agent.md": file("ok") });
    const outside = await directory({ "real.agent.md": file("real") });
    await symlink(join(outside, "real.agent.md"), join(dir, "linked.agent.md"));
    const result = await run(w.setup(), "agents", "validate", dir);
    assert.equal(result.code, 7);
    assert.match(result.out, /the key "a" is also the key of a\.agent\.md/);
    assert.match(result.out, /agents attach each other in a circle: (a -> b -> a|b -> a -> b)/);
    assert.match(result.out, /linked\.agent\.md: not read \(a symbolic link is not followed\)/);
    assert.ok(!state.plans.some((p) => p.key === "real"), "the link's target was not read");
    const empty = await directory({ "README.md": "nothing here" });
    assert.equal((await run(w.setup(), "agents", "validate", empty)).code, 2);
  });
});

test("validate: a rejected file reading by the server (400) is that file's problem; signed out is exit 3", async () => {
  await inWorld({}, async (w) => {
    const dir = await directory({ "a.agent.md": file("a") });
    assert.equal((await run(w.setup(), "agents", "validate", dir)).code, 3, "not signed in");
    await ready(w);
    const inner = w.deployment.intercept;
    w.deployment.intercept = async (req, res) => {
      if (req.url.endsWith(":plan")) {
        res.writeHead(400, { "content-type": "application/json" }).end(JSON.stringify({ error: "invalid_file", message: "front matter is not valid YAML" }));
        return true;
      }
      return (await inner?.(req, res)) ?? false;
    };
    const result = await run(w.setup(), "agents", "validate", dir);
    assert.equal(result.code, 7);
    assert.match(result.out, /front matter is not valid YAML/);
  });
});
