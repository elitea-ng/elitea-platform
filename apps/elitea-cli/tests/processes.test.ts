// The command as a real process: two terminals at once, Ctrl-C, and standard output through a pipe.
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { test } from "node:test";
import { AGENT, chunk } from "../../../extensions/pi-elitea/tests/support/elitea.ts";
import { inWorld, type World } from "./support/world.ts";

const CLI = join(import.meta.dirname, "..", "src", "cli.ts");

interface Child {
  out: string;
  err: string;
  done: Promise<{ code: number | null; signal: NodeJS.Signals | null }>;
  kill(signal: NodeJS.Signals): void;
}

function cli(w: World, ...args: string[]): Child {
  const child = spawn(process.execPath, ["--import", "tsx", CLI, ...args], { env: { ...w.env, NODE_OPTIONS: "" }, stdio: ["ignore", "pipe", "pipe"] });
  const result: Child = {
    out: "", err: "",
    done: new Promise((resolve) => child.on("exit", (code, signal) => resolve({ code, signal }))),
    kill: (signal) => child.kill(signal),
  };
  child.stdout.on("data", (c: Buffer) => { result.out += c.toString(); });
  child.stderr.on("data", (c: Buffer) => { result.err += c.toString(); });
  return result;
}

test("two terminals refresh one expired session at the same time: the refresh token is spent once, and both get the new token", async () => {
  // The strict reading of rotation: a second presentation of a spent token ends the device's whole session.
  await inWorld({ redelivery: false, refreshDelayMs: 400 }, async (w) => {
    await w.signIn();
    await w.age();
    const before = (await w.session()).credentials.refresh;
    const terminals = [cli(w, "token"), cli(w, "token"), cli(w, "token"), cli(w, "token")];
    const exits = await Promise.all(terminals.map((t) => t.done));
    assert.deepEqual(exits.map((e) => e.code), [0, 0, 0, 0], terminals.map((t) => t.err).join("|"));
    assert.equal(w.deployment.refreshes, 1, "one refresh for four terminals");
    assert.equal(w.deployment.reuses, 0, "no spent refresh token was presented again");
    const stored = await w.session();
    assert.notEqual(stored.credentials.refresh, before);
    for (const t of terminals) assert.equal(t.out, `${stored.credentials.access}\n`, "every terminal printed the new token, whole, through a pipe");
    // The session still works afterwards: nobody ended it.
    const again = cli(w, "token");
    assert.equal((await again.done).code, 0);
    assert.equal(again.out, `${stored.credentials.access}\n`);
  });
});

test("the control: without the lock the same race does end the session, so the test above measures something", async () => {
  await inWorld({ redelivery: false, refreshDelayMs: 200 }, async (w) => {
    await w.signIn();
    const { refresh } = (await w.session()).credentials;
    const endpoint = `${w.deployment.origin}/api/v2/auth/native/token`;
    const refreshNow = () => fetch(endpoint, {
      method: "POST",
      headers: { "content-type": "application/x-www-form-urlencoded", "x-client-version": "0.1.0" },
      body: new URLSearchParams({ grant_type: "refresh_token", client_id: "elitea-cli", refresh_token: refresh }),
    });
    const replies = await Promise.all([refreshNow(), refreshNow()]);
    assert.deepEqual(replies.map((r) => r.status).sort(), [200, 401]);
    assert.equal(w.deployment.reuses, 1);
    assert.equal([...w.deployment.families.values()].every((f) => f.revoked), true, "reuse revoked the device session");
  });
});

test("a process killed while it holds the session lock does not block the next terminal", async () => {
  await inWorld({ redelivery: false, refreshDelayMs: 1_500 }, async (w) => {
    await w.signIn();
    await w.age();
    const first = cli(w, "token");
    // It holds the lock while the server thinks about the refresh.
    for (let i = 0; i < 300 && !(await readFile(join(w.dir, "session.json.lock")).then(() => true, () => false)); i++) await new Promise((r) => setTimeout(r, 10));
    first.kill("SIGKILL");
    await first.done;
    w.deployment.tokenOutage = false;
    const next = cli(w, "token");
    // The killed process may or may not have been accepted by the server; either way the next terminal gets an answer, not a hang.
    const { code } = await next.done;
    assert.ok(code === 0 || code === 3, `exit ${code}: ${next.err}`);
  });
});

test("Ctrl-C while waiting for an answer: exit 130, the run goes on, and the way to read it is printed", { skip: process.platform === "win32" }, async () => {
  await inWorld({ run: { frames: [chunk("Hel")] } }, async (w) => {
    await w.signIn();
    const asking = cli(w, "ask", AGENT, "a long question");
    for (let i = 0; i < 500 && !w.deployment.requests.some((r) => r.url.includes("/events")); i++) await new Promise((r) => setTimeout(r, 20));
    assert.ok(w.deployment.requests.some((r) => r.url.includes("/events")), `the stream was never opened: ${asking.err}`);
    asking.kill("SIGINT");
    const { code } = await asking.done;
    assert.equal(code, 130);
    assert.equal(asking.out, "");
    assert.match(asking.err, /elitea resume /);
  });
});

test("through a pipe: the answer reaches standard output whole before the process exits", async () => {
  const long = "x".repeat(35_000);
  await inWorld({ run: { frames: [] } }, async (w) => {
    await w.signIn();
    const { finished } = await import("../../../extensions/pi-elitea/tests/support/elitea.ts");
    w.deployment.runs.get("exec-1")!.frames = finished(long);
    const asking = cli(w, "ask", AGENT, "q");
    assert.equal((await asking.done).code, 0, asking.err);
    assert.equal(asking.out, `${long}\n`);
  });
});

test("--version and --help need no deployment and no session", async () => {
  await inWorld({}, async (w) => {
    const version = cli(w, "--version");
    assert.equal((await version.done).code, 0);
    const pkg = JSON.parse(await readFile(join(import.meta.dirname, "..", "package.json"), "utf8")) as { version: string };
    assert.equal(version.out, `elitea ${pkg.version}\n`);
    const help = cli(w, "--help");
    assert.equal((await help.done).code, 0);
    assert.match(help.out, /Exit codes:/);
    const nothing = cli(w);
    assert.equal((await nothing.done).code, 2);
    const unknown = cli(w, "frobnicate");
    assert.equal((await unknown.done).code, 2);
    assert.match(unknown.err, /Unknown command/);
    for (const option of ["--token", "--refresh-token", "--api-key", "--password"]) {
      const refused = cli(w, "token", option, "elnat_secret");
      assert.equal((await refused.done).code, 2, option);
      assert.ok(!(refused.out + refused.err).includes("elnat_secret"));
    }
  });
});
