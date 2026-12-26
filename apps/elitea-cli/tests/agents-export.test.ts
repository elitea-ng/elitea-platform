import assert from "node:assert/strict";
import { mkdir, mkdtemp, readFile, readdir, stat, symlink, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { agentFile, guid, serveAgents, type FakeAgent } from "./support/agents.ts";
import { run } from "./support/harness.ts";
import { inWorld, type World } from "./support/world.ts";

const KEY = "elitea_pat_0f9a8b7c_5e4d3c2b1a09f8e7d6c5b4a39281706f";

async function target(): Promise<string> {
  return join(await mkdtemp(join(tmpdir(), "elitea-agents-")), "agents");
}

const three: FakeAgent[] = [
  { id: guid(1), name: "Billing Helper", key: "billing-helper", bytes: agentFile("Billing Helper", "billing-helper") },
  { id: guid(2), name: "Nightly Report", key: "nightly-report", agentType: "pipeline", bytes: agentFile("Nightly Report", "nightly-report", "state: {}") },
  { id: guid(3), name: "With Avatar", key: "with-avatar", zip: true, bytes: Buffer.from("PK\u0003\u0004 not a real archive, only bytes") },
];

async function exporting(w: World, dir: string, ...args: string[]) {
  return run(w.setup(), "agents", "export", dir, ...args);
}

test("export: one file per agent or pipeline, named by its key; an agent with avatar files is a .agent.zip", async () => {
  await inWorld({}, async (w) => {
    serveAgents(w.deployment, three);
    await w.signIn();
    const dir = await target();
    const result = await exporting(w, dir);
    assert.equal(result.code, 0, result.err);
    assert.deepEqual((await readdir(dir)).sort(), ["billing-helper.agent.md", "nightly-report.agent.md", "with-avatar.agent.zip"]);
    assert.deepEqual(await readFile(join(dir, "billing-helper.agent.md")), three[0].bytes);
    assert.deepEqual(await readFile(join(dir, "with-avatar.agent.zip")), three[2].bytes, "a file is written as the server sent it");
    assert.match(result.out, /written\s+billing-helper\.agent\.md/);
  });
});

test("export: asks for each agent's file alone, without the agents it attaches", async () => {
  await inWorld({}, async (w) => {
    serveAgents(w.deployment, three.slice(0, 1));
    await w.signIn();
    await exporting(w, await target());
    const asked = w.deployment.requests.filter((r) => r.url.includes("/export_import/"));
    assert.equal(asked.length, 1);
    assert.match(asked[0].url, /format=md&include_nested=false$/);
  });
});

test("export: a second run is byte-identical and touches no file", async () => {
  await inWorld({}, async (w) => {
    serveAgents(w.deployment, three);
    await w.signIn();
    const dir = await target();
    await exporting(w, dir);
    const before = await Promise.all((await readdir(dir)).map(async (n) => [n, (await stat(join(dir, n))).mtimeMs, await readFile(join(dir, n), "base64")]));
    await new Promise((r) => setTimeout(r, 20));
    const again = await exporting(w, dir);
    assert.equal(again.code, 0);
    assert.equal(again.out, "", "nothing was written");
    assert.match(again.err, /3 files: 0 written, 0 updated, 3 unchanged/);
    const after = await Promise.all((await readdir(dir)).map(async (n) => [n, (await stat(join(dir, n))).mtimeMs, await readFile(join(dir, n), "base64")]));
    assert.deepEqual(after, before);
  });
});

test("export: a changed agent updates its file, and a file the server no longer lists stays", async () => {
  await inWorld({}, async (w) => {
    const agents = structuredClone(three.slice(0, 2)).map((a, i) => ({ ...a, bytes: three[i].bytes }));
    serveAgents(w.deployment, agents);
    await w.signIn();
    const dir = await target();
    await exporting(w, dir);
    agents[0].bytes = agentFile("Billing Helper", "billing-helper", "A changed instruction.");
    agents.splice(1, 1);
    const result = await exporting(w, dir, "--json");
    assert.equal(result.code, 0);
    const doc = JSON.parse(result.out);
    assert.deepEqual(doc.exported.map((e: { file: string; result: string }) => [e.file, e.result]), [["billing-helper.agent.md", "updated"]]);
    assert.deepEqual(doc.not_on_server, ["nightly-report.agent.md"]);
    assert.ok((await readdir(dir)).includes("nightly-report.agent.md"), "nothing is ever deleted");
  });
});

test("export: a key from the file names the file when the list has none, and a key that disagrees is not written", async () => {
  await inWorld({}, async (w) => {
    serveAgents(w.deployment, [
      { id: guid(1), name: "A", key: null, bytes: agentFile("A", "from-the-file") },
      { id: guid(2), name: "B", key: "listed", bytes: agentFile("B", "other") },
      { id: guid(3), name: "C", key: "fine", bytes: agentFile("C", null) },
    ]);
    await w.signIn();
    const dir = await target();
    const result = await exporting(w, dir);
    assert.equal(result.code, 1);
    assert.deepEqual((await readdir(dir)).sort(), ["fine.agent.md", "from-the-file.agent.md"]);
    assert.match(result.err, /not written: B: the key in the file differs/);
  });
});

test("export: a file name that is not a key never leaves the directory", async () => {
  await inWorld({}, async (w) => {
    const hostile = ["../escape", "a/b", "..", ".", "A-Upper", "with space", "x".repeat(65), "", "a\\b", "%2e%2e", "ok\u0000", "nul.agent.md/../../x"];
    serveAgents(w.deployment, hostile.map((key, i) => ({ id: guid(10 + i), name: `n${i}`, key, bytes: agentFile(`n${i}`, null) })));
    await w.signIn();
    const outer = await mkdtemp(join(tmpdir(), "elitea-outer-"));
    const dir = join(outer, "agents");
    const result = await exporting(w, dir);
    assert.equal(result.code, 1);
    assert.deepEqual(await readdir(dir), [], "nothing was written");
    assert.deepEqual(await readdir(outer), ["agents"], "and nothing next to it");
    assert.equal((result.err.match(/not written:/g) ?? []).length, hostile.length);
  });
});

test("export: a symbolic link in the place of a file is not followed", { skip: process.platform === "win32" }, async () => {
  await inWorld({}, async (w) => {
    serveAgents(w.deployment, three.slice(0, 1));
    await w.signIn();
    const dir = await target();
    await mkdir(dir, { recursive: true });
    const outside = join(await mkdtemp(join(tmpdir(), "elitea-outside-")), "precious.txt");
    await writeFile(outside, "keep me");
    await symlink(outside, join(dir, "billing-helper.agent.md"));
    const result = await exporting(w, dir);
    assert.equal(result.code, 1);
    assert.equal(await readFile(outside, "utf8"), "keep me");
    assert.match(result.err, /not a plain file/);
  });
});

test("export: a file that holds an access token is not written", async () => {
  await inWorld({}, async (w) => {
    serveAgents(w.deployment, [
      { id: guid(1), name: "Leaky", key: "leaky", bytes: agentFile("Leaky", "leaky", `use ${KEY}`) },
      { id: guid(2), name: "Clean", key: "clean", bytes: agentFile("Clean", "clean") },
    ]);
    w.deployment.apiKeys.add(KEY);
    const dir = await target();
    const env = { ...w.env, ELITEA_API_KEY: KEY };
    const result = await run({ env }, "agents", "export", dir, "--project", "254d24d7-d582-43db-8eba-218657890e39");
    assert.equal(result.code, 1);
    assert.deepEqual(await readdir(dir), ["clean.agent.md"]);
    assert.ok(!`${result.out}${result.err}`.includes(KEY));
    assert.match(result.err, /holds an access token/);
  });
});

test("export: a deployment that gives agents no key cannot name files (exit 4), and writes nothing", async () => {
  await inWorld({}, async (w) => {
    serveAgents(w.deployment, [{ id: guid(1), name: "Old", bytes: agentFile("Old", null) }]);
    await w.signIn();
    const dir = await target();
    const result = await exporting(w, dir);
    assert.equal(result.code, 4);
    assert.match(result.err, /does not give agents a key/);
    assert.deepEqual(await readdir(dir), []);
  });
});

test("export: two agents with one key give one file and a problem, not an overwrite", async () => {
  await inWorld({}, async (w) => {
    serveAgents(w.deployment, [
      { id: guid(1), name: "First", key: "same", bytes: agentFile("First", "same") },
      { id: guid(2), name: "Second", key: "same", bytes: agentFile("Second", "same") },
    ]);
    await w.signIn();
    const dir = await target();
    const result = await exporting(w, dir);
    assert.equal(result.code, 1);
    assert.match(await readFile(join(dir, "same.agent.md"), "utf8"), /name: First/);
    assert.match(result.err, /already gave the file same\.agent\.md/);
  });
});

test("export: every page of a long list is read, and --json is stable and holds no id of the server", async () => {
  await inWorld({}, async (w) => {
    const many = Array.from({ length: 230 }, (_, i) => ({ id: guid(100 + i), name: `Agent ${i}`, key: `agent-${String(i).padStart(3, "0")}`, bytes: agentFile(`Agent ${i}`, `agent-${String(i).padStart(3, "0")}`) }));
    serveAgents(w.deployment, many);
    await w.signIn();
    const dir = await target();
    const first = await exporting(w, dir, "--json");
    const second = await exporting(w, dir, "--json");
    assert.equal((await readdir(dir)).length, 230);
    const a = JSON.parse(first.out);
    const b = JSON.parse(second.out);
    assert.equal(a.counts.written, 230);
    assert.equal(b.counts.unchanged, 230);
    assert.deepEqual(a.exported.map((e: { key: string }) => e.key), [...a.exported.map((e: { key: string }) => e.key)].sort());
    assert.ok(!first.out.includes(guid(100)), "the output names entities by key, not by id");
  });
});

test("export: a directory that is a file is a usage error; a missing one is made", async () => {
  await inWorld({}, async (w) => {
    serveAgents(w.deployment, three.slice(0, 1));
    await w.signIn();
    const dir = await target();
    await mkdir(join(dir, ".."), { recursive: true });
    await writeFile(dir, "a file");
    assert.equal((await exporting(w, dir)).code, 2);
    assert.equal((await run(w.setup(), "agents", "export")).code, 2);
    assert.equal((await run(w.setup(), "agents", "export", join(dir, "a"), "--force")).code, 2, "--force is not an option of export");
  });
});

test("export: a key that Windows keeps for a device is written under a safe name, and read back as the key", async () => {
  await inWorld({}, async (w) => {
    const keys = ["con", "nul", "com1", "lpt9", "console"];
    serveAgents(w.deployment, keys.map((key, n) => ({ id: guid(10 + n), name: key, key, bytes: agentFile(key, key) })));
    await w.signIn();
    const dir = await target();
    const result = await exporting(w, dir);
    assert.equal(result.code, 0, result.err);
    assert.deepEqual((await readdir(dir)).sort(), ["_com1.agent.md", "_con.agent.md", "_lpt9.agent.md", "_nul.agent.md", "console.agent.md"]);
    // Run again: the files that are there are known by their keys, not left over.
    const again = await exporting(w, dir);
    assert.equal(again.code, 0, again.err);
    assert.doesNotMatch(again.out, /not on the server|left over|only in the directory/i);
  });
});
