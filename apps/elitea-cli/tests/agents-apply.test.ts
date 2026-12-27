import assert from "node:assert/strict";
import { mkdtemp, mkdir, readdir, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { file, serveAgentFiles, type AgentFilesState } from "./support/agent-files.ts";
import { run } from "./support/harness.ts";
import { inWorld, type World } from "./support/world.ts";

const KEY = "elitea_pat_0f9a8b7c_5e4d3c2b1a09f8e7d6c5b4a39281706f";

/** A working directory whose .elitea/project.json names the project, as a repository of a pipeline has. */
const CWD = await (async () => {
  const dir = await mkdtemp(join(tmpdir(), "elitea-repo-"));
  await mkdir(join(dir, ".elitea"));
  await writeFile(join(dir, ".elitea", "project.json"), JSON.stringify({ version: 1, project_id: "254d24d7-d582-43db-8eba-218657890e39" }));
  return dir;
})();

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

const applied = (state: AgentFilesState) => state.applies.map((a) => a.key);

test("apply: writes in dependency order, whatever the order of the files", async () => {
  await inWorld({}, async (w) => {
    const state = await ready(w);
    // a attaches b, b attaches c: c, b, a. The file names sort the other way.
    state.attaches.set("a", ["b"]);
    state.attaches.set("b", ["c"]);
    const dir = await directory({ "a.agent.md": file("a"), "b.agent.md": file("b"), "c.agent.md": file("c") });
    const result = await run(w.setup({ cwd: CWD }), "agents", "apply", dir, "--yes");
    assert.equal(result.code, 0, result.err);
    assert.deepEqual(applied(state), ["c", "b", "a"]);
    assert.match(result.err, /Applied 3 drafts\. Nothing was published, and nothing was deleted\./);
  });
});

test("apply: stops at the first refusal, says what was written, and a rerun continues after it", async () => {
  await inWorld({}, async (w) => {
    const state = await ready(w);
    state.refuse.set("b", { status: 409, code: "drift", message: "the agent changed in the web app", paths: ["instructions"] });
    const dir = await directory({ "a.agent.md": file("a"), "b.agent.md": file("b"), "c.agent.md": file("c") });
    const first = await run(w.setup({ cwd: CWD }), "agents", "apply", dir, "--yes");
    assert.equal(first.code, 7);
    assert.deepEqual(applied(state), ["a", "b"], "c was not tried");
    assert.match(first.out, /^applied\s+a\.agent\.md\s+\(created\)$/m);
    assert.match(first.err, /Refused: b\.agent\.md: drift: the agent changed in the web app \(instructions\)/);
    assert.match(first.err, /1 draft was written before this\. The files after it were not tried/);
    state.refuse.clear();
    state.applies.length = 0;
    const second = await run(w.setup({ cwd: CWD }), "agents", "apply", dir, "--yes");
    assert.equal(second.code, 0, second.err);
    assert.deepEqual(applied(state), ["b", "c"], "a is already done, so the rerun goes on from b");
    const third = await run(w.setup({ cwd: CWD }), "agents", "apply", dir, "--yes");
    assert.equal(third.code, 0);
    assert.match(third.err, /Nothing to apply/);
    assert.deepEqual(applied(state), ["b", "c"], "nothing more was sent");
  });
});

test("apply: every file and reference is checked first; with a problem nothing is written (exit 7)", async () => {
  await inWorld({}, async (w) => {
    const state = await ready(w);
    state.problems.set("c", [{ code: "reference_missing", path: "toolkits[0].ref", message: "No toolkit has the name billing-db.", names: ["crm", "docs"] }]);
    const dir = await directory({ "a.agent.md": file("a"), "b.agent.md": file("b"), "c.agent.md": file("c") });
    const result = await run(w.setup({ cwd: CWD }), "agents", "apply", dir, "--yes");
    assert.equal(result.code, 7);
    assert.equal(state.applies.length, 0);
    assert.match(result.out, /toolkits\[0\]\.ref: No toolkit has the name billing-db\. \(crm, docs\) \[reference_missing\]/);
    assert.match(result.err, /1 problem in the files\. Nothing was written\./);
  });
});

test("apply --dry-run: shows the plan, writes nothing, exit 0 (7 with a problem)", async () => {
  await inWorld({}, async (w) => {
    const state = await ready(w);
    const dir = await directory({ "a.agent.md": file("a") });
    const result = await run(w.setup({ cwd: CWD }), "agents", "apply", dir, "--dry-run");
    assert.equal(result.code, 0, result.err);
    assert.match(result.out, /^create\s+a\.agent\.md/m);
    assert.match(result.err, /Dry run: 1 draft would be written/);
    assert.equal(state.applies.length, 0);
    state.problems.set("a", [{ code: "import_invalid", path: "run_caps", message: "no" }]);
    assert.equal((await run(w.setup({ cwd: CWD }), "agents", "apply", dir, "--dry-run")).code, 7);
  });
});

test("apply: outside a terminal --yes is needed; in a terminal the person is asked, and anything but yes writes nothing", async () => {
  await inWorld({}, async (w) => {
    const state = await ready(w);
    const dir = await directory({ "a.agent.md": file("a") });
    const piped = await run(w.setup({ cwd: CWD }), "agents", "apply", dir);
    assert.equal(piped.code, 2);
    assert.match(piped.err, /pass --yes/);
    assert.equal(state.applies.length, 0);
    const no = await run(w.setup({ cwd: CWD,  stdinIsTTY: true, stdin: ["n"] }), "agents", "apply", dir);
    assert.equal(no.code, 7);
    assert.match(no.err, /Write 1 draft to Personal\? Nothing is published\. \[y\/N\]/);
    assert.equal(state.applies.length, 0);
    const empty = await run(w.setup({ cwd: CWD,  stdinIsTTY: true, stdin: [] , signal: AbortSignal.abort() }), "agents", "apply", dir);
    assert.notEqual(empty.code, 0);
    assert.equal(state.applies.length, 0);
    const yes = await run(w.setup({ cwd: CWD,  stdinIsTTY: true, stdin: ["y"] }), "agents", "apply", dir);
    assert.equal(yes.code, 0, yes.err);
    assert.deepEqual(applied(state), ["a"]);
  });
});

test("apply --allow-live: sent only when it is on the command line; --yes, --force, a file and the environment do not imply it", async () => {
  await inWorld({}, async (w) => {
    const state = await ready(w);
    state.entities.set("a", { key: "a", revision: 1, digest: "old", appliedRevision: 1 });
    const dir = await directory({ "a.agent.md": Buffer.from(`---\nschema: elitea.agent/v1\nname: a\nkey: a\nallow_live: true\nallow-live: true\n---\n\nnew\n`) });
    assert.equal(state.plans.length, 0);
    const env = { ...w.env, ELITEA_ALLOW_LIVE: "1", ELITEA_ALLOW_LIVE_BINDINGS: "true", ALLOW_LIVE: "1" };
    const without = await run({ env, cwd: CWD }, "agents", "apply", dir, "--yes", "--force", "--adopt");
    assert.equal(without.code, 0, without.err);
    assert.equal(state.applies.at(-1)?.request.allow_live, undefined);
    assert.equal(state.plans.at(-1)?.request.allow_live, undefined);
    assert.equal(state.applies.at(-1)?.request.force, true);
    state.entities.set("a", { key: "a", revision: 2, digest: "old", appliedRevision: 2 });
    const withFlag = await run({ env: w.env, cwd: CWD }, "agents", "apply", dir, "--yes", "--allow-live");
    assert.equal(withFlag.code, 0, withFlag.err);
    assert.equal(state.applies.at(-1)?.request.allow_live, true);
    assert.equal(state.plans.at(-1)?.request.allow_live, true);
  });
});

test("apply --allow-live: a version that a granted webhook runs is refused in the plan (nothing is written), and a refusal that comes later is exit 7 too, without a secret", async () => {
  await inWorld({}, async (w) => {
    const state = await ready(w);
    w.deployment.apiKeys.add(KEY);
    state.entities.set("hooked", { key: "hooked", revision: 1, digest: "old", appliedRevision: 1 });
    state.bindings.set("hooked", [{ kind: "webhook", state: "active", name: "Nightly trigger", grant: true }]);
    state.problems.set("hooked", [{ code: "live_binding", path: "version", message: "A webhook runs this version.", reason: "active_grant", bindings: [{ kind: "webhook", state: "active", name: "Nightly trigger", grant: true }] }]);
    const dir = await directory({ "hooked.agent.md": file("hooked", "new") });
    const env = { ...w.env, ELITEA_API_KEY: KEY };
    const planned = await run({ env, cwd: CWD }, "agents", "apply", dir, "--yes", "--allow-live");
    assert.equal(planned.code, 7);
    assert.equal(state.applies.length, 0, "the plan refused, so nothing was sent to apply");
    assert.equal(state.plans.at(-1)?.request.allow_live, true, "the flag was passed on, the server decided");
    assert.match(planned.out, /\[live_binding\]/);
    assert.match(planned.out, /--allow-live is refused for this file: above the low risk tier, or a webhook holds a grant/);
    // A refusal at the apply itself (the state changed after the plan).
    state.problems.clear();
    state.refuse.set("hooked", { status: 409, code: "live_binding", message: `a webhook with a grant runs this version (sent with ${KEY})` });
    const raced = await run({ env, cwd: CWD }, "agents", "apply", dir, "--yes", "--allow-live");
    assert.equal(raced.code, 7);
    assert.match(raced.err, /Refused: hooked\.agent\.md: live_binding: a webhook with a grant runs this version/);
    assert.ok(!`${planned.out}${planned.err}${raced.out}${raced.err}`.includes(KEY));
    assert.equal(state.applies.at(-1)?.request.allow_live, true);
  });
});

test("apply: a file that is removed removes nothing on the server, and the CLI has no way to delete", async () => {
  await inWorld({}, async (w) => {
    const state = await ready(w);
    state.entities.set("gone", { key: "gone", revision: 1, digest: "x", appliedRevision: 1 });
    const dir = await directory({ "kept.agent.md": file("kept") });
    const result = await run(w.setup({ cwd: CWD }), "agents", "apply", dir, "--yes");
    assert.equal(result.code, 0, result.err);
    assert.ok(state.entities.has("gone"));
    assert.equal(state.methods.filter((m) => m !== "POST" && m !== "GET").length, 0);
    assert.deepEqual(applied(state), ["kept"]);
    for (const flag of ["--prune", "--delete"]) assert.equal((await run(w.setup({ cwd: CWD }), "agents", "apply", dir, "--yes", flag)).code, 2, flag);
  });
});

test("apply: sends the revision the plan named, --force and --adopt only when given, and adopts only the file that needs it", async () => {
  await inWorld({}, async (w) => {
    const state = await ready(w);
    state.entities.set("a", { key: "a", revision: 7, digest: "old", appliedRevision: 7 });
    state.problems.set("n", [{ code: "adopt_needed", path: "key", message: "An agent of this name exists and has no key." }]);
    const dir = await directory({ "a.agent.md": file("a", "new"), "n.agent.md": file("n") });
    const refused = await run(w.setup({ cwd: CWD }), "agents", "apply", dir, "--yes");
    assert.equal(refused.code, 7);
    assert.match(refused.out, /An agent of this name exists and has no key\. \[adopt_needed\]; an agent of this name exists without a key; apply --adopt binds the file to it/);
    assert.equal(state.applies.length, 0, "nothing is written when one file needs adoption");
    const ok = await run(w.setup({ cwd: CWD }), "agents", "apply", dir, "--yes", "--adopt");
    assert.equal(ok.code, 0, ok.err);
    const a = state.applies.find((x) => x.key === "a")!;
    const n = state.applies.find((x) => x.key === "n")!;
    assert.equal(a.request.expected_revision, 7);
    assert.equal(a.request.adopt, undefined, "only a file that needs adoption is adopted");
    assert.equal(a.request.force, undefined);
    assert.equal(n.request.adopt, true);
  });
});

test("apply: the refusal of an adoption that matches none or several agents is the server's and is exit 7", async () => {
  await inWorld({}, async (w) => {
    const state = await ready(w);
    state.refuse.set("n", { status: 409, code: "adopt_ambiguous", message: "2 agents have the name n" });
    const dir = await directory({ "n.agent.md": file("n") });
    const result = await run(w.setup({ cwd: CWD }), "agents", "apply", dir, "--yes", "--adopt");
    assert.equal(result.code, 7);
    assert.match(result.err, /adopt_ambiguous: 2 agents have the name n/);
  });
});

test("apply: a definition changed in the web app is refused as drift before anything is written, and --force goes on", async () => {
  await inWorld({}, async (w) => {
    const state = await ready(w);
    state.entities.set("a", { key: "a", revision: 4, digest: "old", appliedRevision: 3 });
    const dir = await directory({ "a.agent.md": file("a", "new") });
    const refused = await run(w.setup({ cwd: CWD }), "agents", "apply", dir, "--yes");
    assert.equal(refused.code, 7);
    assert.match(refused.out, /changed outside Git: the version was saved after the last apply/);
    assert.match(refused.out, /\(instructions\) \[drift\]; the version was saved after the last apply; --force writes the file over it/);
    assert.equal(state.applies.length, 0);
    const forced = await run(w.setup({ cwd: CWD }), "agents", "apply", dir, "--yes", "--force");
    assert.equal(forced.code, 0, forced.err);
    assert.equal(state.plans.at(-1)?.request.force, true);
    assert.equal(state.applies.at(-1)?.request.force, true);
  });
});

test("apply: a refusal at the apply itself (the server moved after the plan) is exit 7 and names the paths", async () => {
  await inWorld({}, async (w) => {
    const state = await ready(w);
    state.refuse.set("a", { status: 409, code: "drift", message: "The version was saved after revision 4.", paths: ["instructions"] });
    const dir = await directory({ "a.agent.md": file("a") });
    const result = await run(w.setup({ cwd: CWD }), "agents", "apply", dir, "--yes");
    assert.equal(result.code, 7);
    assert.match(result.err, /Refused: a\.agent\.md: drift: The version was saved after revision 4\. \(instructions\)/);
  });
});

test("apply: a token that is bound to another project is a refusal (exit 7), not a retry in another project", async () => {
  await inWorld({}, async (w) => {
    const state = await ready(w);
    const dir = await directory({ "a.agent.md": file("a") });
    state.boundTo = "850fe5f8-922f-41ae-9a89-10ad6999b6ab";
    const result = await run(w.setup({ cwd: CWD }), "agents", "apply", dir, "--yes");
    assert.equal(result.code, 7, result.err);
    assert.match(result.out, /token_project_mismatch/);
    assert.equal(state.applies.length, 0);
  });
});

test("apply: a dropped connection is a temporary problem (5) that still says what was written; --json carries the same", async () => {
  await inWorld({}, async (w) => {
    const state = await ready(w);
    state.drop.add("b");
    const dir = await directory({ "a.agent.md": file("a"), "b.agent.md": file("b"), "c.agent.md": file("c") });
    const text = await run(w.setup({ cwd: CWD }), "agents", "apply", dir, "--yes");
    assert.equal(text.code, 5);
    assert.match(text.err, /Stopped: b\.agent\.md/);
    assert.match(text.err, /1 draft was written before this/);
    state.applies.length = 0;
    state.entities.delete("a");
    const asJson = await run(w.setup({ cwd: CWD }), "agents", "apply", dir, "--yes", "--json");
    assert.equal(asJson.code, 5);
    const doc = JSON.parse(asJson.out);
    assert.deepEqual(doc.applied.map((x: { key: string }) => x.key), ["a"]);
    assert.equal(doc.refused.path, "b.agent.md");
  });
});

test("apply --json: one document on standard output for a success and for a refusal", async () => {
  await inWorld({}, async (w) => {
    const state = await ready(w);
    const dir = await directory({ "a.agent.md": file("a"), "b.agent.md": file("b") });
    const done = await run(w.setup({ cwd: CWD }), "agents", "apply", dir, "--yes", "--json");
    assert.equal(done.code, 0);
    assert.deepEqual(JSON.parse(done.out).applied.map((x: { key: string }) => x.key), ["a", "b"]);
    state.refuse.set("a", { status: 409, code: "published", message: "this version is published" });
    state.entities.delete("a");
    const refused = await run(w.setup({ cwd: CWD }), "agents", "apply", dir, "--yes", "--json");
    assert.equal(refused.code, 7);
    assert.equal(JSON.parse(refused.out).refused.key, "a");
    const problem = await run(w.setup({ cwd: CWD }), "agents", "apply", await directory({ "x.agent.md": file("x") }), "--yes", "--json", "--dry-run");
    assert.equal(JSON.parse(problem.out).dry_run, true);
  });
});

test("apply: a key in use never appears, and no session file is written", async () => {
  await inWorld({}, async (w) => {
    const state = serveAgentFiles(w.deployment);
    w.deployment.apiKeys.add(KEY);
    state.refuse.set("a", { status: 409, code: "drift", message: `bad ${KEY}` });
    const dir = await directory({ "a.agent.md": file("a") });
    const env = { ...w.env, ELITEA_API_KEY: KEY };
    for (const args of [["--yes"], ["--yes", "--json"], ["--dry-run"]]) {
      const result = await run({ env, cwd: CWD }, "agents", "apply", dir, ...args);
      assert.ok(!`${result.out}${result.err}`.includes(KEY), args.join(" "));
    }
    assert.deepEqual(await readdir(w.dir), []);
  });
});
