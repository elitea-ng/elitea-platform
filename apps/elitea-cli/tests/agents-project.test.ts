import assert from "node:assert/strict";
import { mkdir, mkdtemp, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { file, serveAgentFiles } from "./support/agent-files.ts";
import { serveAgents } from "./support/agents.ts";
import { run } from "./support/harness.ts";
import { PROJECT } from "./support/ids.ts";
import { inWorld } from "./support/world.ts";

const KEY = "elitea_pat_0f9a8b7c_5e4d3c2b1a09f8e7d6c5b4a39281706f";

async function repo(bound: boolean): Promise<string> {
  const dir = await mkdtemp(join(tmpdir(), "elitea-repo-"));
  await mkdir(join(dir, "agents"));
  await writeFile(join(dir, "agents", "a.agent.md"), file("a"));
  if (bound) {
    await mkdir(join(dir, ".elitea"));
    await writeFile(join(dir, ".elitea", "project.json"), JSON.stringify({ version: 1, project_id: PROJECT }));
  }
  return dir;
}

const COMMANDS = [["export", "out"], ["validate", "agents"], ["diff", "agents"], ["apply", "agents", "--yes"], ["apply", "agents", "--dry-run"]];

test("apply: with no project named, outside a terminal, it is a usage error and nothing is asked of the server (also --dry-run)", async () => {
  await inWorld({}, async (w) => {
    const state = serveAgentFiles(w.deployment);
    await w.signIn();
    const cwd = await repo(false);
    for (const flag of ["--yes", "--dry-run"]) {
      const result = await run(w.setup({ cwd }), "agents", "apply", "agents", flag);
      assert.equal(result.code, 2, flag);
      assert.match(result.err, /needs the project to be named outside a terminal/);
    }
    assert.equal(state.plans.length + state.applies.length, 0);
  });
});

test("apply: the project named by --project or by the repository's .elitea/project.json is used", async () => {
  await inWorld({}, async (w) => {
    const state = serveAgentFiles(w.deployment);
    await w.signIn();
    const bound = await repo(true);
    assert.equal((await run(w.setup({ cwd: bound }), "agents", "apply", "agents", "--yes")).code, 0);
    const bare = await repo(false);
    assert.equal((await run(w.setup({ cwd: bare }), "agents", "apply", "agents", "--yes", "--project", PROJECT)).code, 0);
    assert.equal(state.applies.length, 1, "the second run finds nothing to change");
  });
});

test("apply: in a terminal it asks, naming the project; anything but yes stops before the server is asked", async () => {
  await inWorld({}, async (w) => {
    const state = serveAgentFiles(w.deployment);
    await w.signIn();
    const cwd = await repo(false);
    const no = await run(w.setup({ cwd, stdinIsTTY: true, stdin: ["n"] }), "agents", "apply", "agents", "--yes");
    assert.equal(no.code, 2);
    assert.match(no.err, /would be Personal \(#254d24d7-d582-43db-8eba-218657890e39, your personal project\)\. Use it\? \[y\/N\]/);
    assert.equal(state.plans.length, 0);
    const yes = await run(w.setup({ cwd, stdinIsTTY: true, stdin: ["y"] }), "agents", "apply", "agents", "--yes");
    assert.equal(yes.code, 0, yes.err);
    assert.equal(state.applies.length, 1);
  });
});

test("with ELITEA_API_KEY set, all four commands need the project named, even in a terminal", async () => {
  await inWorld({}, async (w) => {
    const state = serveAgentFiles(w.deployment);
    serveAgents(w.deployment, []);
    w.deployment.apiKeys.add(KEY);
    const env = { ...w.env, ELITEA_API_KEY: KEY };
    const cwd = await repo(false);
    for (const [sub, dir, ...rest] of COMMANDS) {
      const result = await run({ env, cwd, stdinIsTTY: true, stdin: ["y", "y"] }, "agents", sub, dir, ...rest);
      assert.equal(result.code, 2, sub + rest.join(" "));
      assert.match(result.err, /ELITEA_API_KEY needs the project to be named/);
    }
    assert.equal(state.plans.length + state.applies.length, 0);
    const ok = await run({ env, cwd }, "agents", "validate", "agents", "--project", PROJECT);
    assert.equal(ok.code, 0, ok.err);
  });
});

test("an empty --project is a usage error for all four commands, with a key and without", async () => {
  await inWorld({}, async (w) => {
    const state = serveAgentFiles(w.deployment);
    serveAgents(w.deployment, []);
    w.deployment.apiKeys.add(KEY);
    await w.signIn();
    const cwd = await repo(true);
    for (const env of [w.env, { ...w.env, ELITEA_API_KEY: KEY }]) {
      for (const [sub, dir, ...rest] of COMMANDS) {
        const result = await run({ env, cwd }, "agents", sub, dir, ...rest, "--project", "");
        assert.equal(result.code, 2, sub);
        assert.match(result.err, /--project is empty/);
      }
    }
    assert.equal(state.plans.length + state.applies.length, 0);
  });
});
