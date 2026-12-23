// The token store with real processes: two terminals, a crash, a live holder.
import assert from "node:assert/strict";
import { type ChildProcessByStdio, spawn } from "node:child_process";
import { readFileSync } from "node:fs";
import { mkdtemp, readFile, readdir, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import type { Readable } from "node:stream";
import { FileTokenStore } from "../src/token-store.ts";
import { json, startStub } from "./support/stub.ts";

const WORKER = join(import.meta.dirname, "support", "store-worker.ts");

type Worker = ChildProcessByStdio<null, Readable, Readable> & { lines: string[]; done: Promise<number | null> };

function worker(mode: string, args: Record<string, unknown>): Worker {
  const child = spawn(process.execPath, ["--import", "tsx", WORKER, mode, JSON.stringify(args)], { stdio: ["ignore", "pipe", "pipe"] }) as Worker;
  child.lines = [];
  let buffer = "";
  child.stdout.on("data", (chunk: Buffer) => {
    buffer += chunk.toString();
    for (let i = buffer.indexOf("\n"); i >= 0; i = buffer.indexOf("\n")) {
      child.lines.push(buffer.slice(0, i));
      buffer = buffer.slice(i + 1);
    }
  });
  let stderr = "";
  child.stderr.on("data", (chunk: Buffer) => { stderr += chunk.toString(); });
  child.done = new Promise((resolve) => child.on("exit", (code, signal) => {
    if (code !== 0 && signal === null) process.stderr.write(`worker ${mode} failed: ${stderr}\n`);
    resolve(code);
  }));
  return child;
}

async function until(condition: () => boolean, what: string, timeoutMs = 20_000): Promise<void> {
  const start = Date.now();
  while (!condition()) {
    if (Date.now() - start > timeoutMs) throw new Error(`timed out waiting for ${what}`);
    await new Promise((resolve) => setTimeout(resolve, 20));
  }
}

async function inTemp<T>(fn: (dir: string) => Promise<T>): Promise<T> {
  const dir = await mkdtemp(join(tmpdir(), "elitea-store-proc-"));
  try {
    return await fn(dir);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
}

test("two processes with an expired token refresh once: the rotating refresh token is spent once", async () => {
  await inTemp(async (dir) => {
    const path = join(dir, "session.json");
    let accepted = "r-0";
    let refreshes = 0;
    let reuses = 0;
    const stub = await startStub(async (req, res) => {
      if (req.url !== "/token") return json(res, 404, {});
      // Slow enough that the second process is waiting on the lock meanwhile.
      await new Promise((resolve) => setTimeout(resolve, 300));
      const presented = new URLSearchParams(req.body).get("refresh_token");
      if (presented !== accepted) {
        reuses++;
        return json(res, 400, { error: "invalid_grant" });
      }
      refreshes++;
      accepted = `r-${refreshes}`;
      return json(res, 200, { access_token: `acc-${refreshes}`, refresh_token: accepted, expires_in: 3600 });
    });
    try {
      await new FileTokenStore(path).write({ origin: stub.origin, credentials: { access: "stale", refresh: "r-0", expires: Date.now() - 1_000 } });
      const a = worker("refresh", { path, origin: stub.origin });
      const b = worker("refresh", { path, origin: stub.origin });
      assert.deepEqual(await Promise.all([a.done, b.done]), [0, 0]);
      assert.deepEqual([...a.lines, ...b.lines].sort(), ["token acc-1", "token acc-1"]);
      assert.equal(refreshes, 1);
      assert.equal(reuses, 0, "no refresh token was presented twice");
      const stored = JSON.parse(await readFile(path, "utf8")) as { credentials: { refresh: string } };
      assert.equal(stored.credentials.refresh, "r-1");
    } finally {
      await stub.close();
    }
  });
});

test("a process that crashes while it holds the lock does not block the next one for ever", async () => {
  await inTemp(async (dir) => {
    const path = join(dir, "session.json");
    const holder = worker("hold", { path, holdMs: 60_000 });
    await until(() => holder.lines.some((l) => l.startsWith("held")), "the holder to take the lock");
    holder.kill("SIGKILL");
    await holder.done;
    const next = worker("acquire", { path, timeoutMs: 15_000 });
    assert.equal(await next.done, 0);
    assert.deepEqual(next.lines, ["acquired"]);
  });
});

test("the lock is never there without its owner in it, so a process killed at any moment does not block the next one", async () => {
  await inTemp(async (dir) => {
    const path = join(dir, "session.json");
    const cycling = worker("cycle", { path, times: 1_500 });
    let exited = false;
    void cycling.done.then(() => { exited = true; });
    let seen = 0;
    let ownerless = 0;
    while (!exited) {
      // Synchronous reads in bursts: the state looked for lasts microseconds.
      for (let i = 0; i < 200; i++) {
        try {
          const text = readFileSync(`${path}.lock`, "utf8");
          seen++;
          if (!text.endsWith("}")) ownerless++;
        } catch (error) {
          assert.equal((error as NodeJS.ErrnoException).code, "ENOENT");
        }
      }
      await new Promise((resolve) => setImmediate(resolve));
    }
    assert.equal(await cycling.done, 0);
    assert.deepEqual(cycling.lines, ["done"]);
    assert.ok(seen > 0, "the lock was seen at least once");
    assert.equal(ownerless, 0, `${ownerless} of ${seen} reads found a lock without an owner`);
    assert.deepEqual(await readdir(dir), [], "no lock and no temporary file is left");
  });
});

test("a lock held by a live process is not taken, however short the stale time; it is taken once the holder is gone", async () => {
  await inTemp(async (dir) => {
    const path = join(dir, "session.json");
    // The holder stays until it is killed, so a slow start of the others cannot let it finish first.
    const holder = worker("hold", { path, holdMs: 120_000, staleAfterMs: 400 });
    await until(() => holder.lines.some((l) => l.startsWith("held")), "the holder to take the lock");
    // Three stale times pass while the holder is alive: its lock is old, and still its own.
    const early = worker("acquire", { path, timeoutMs: 1_300, staleAfterMs: 400 });
    assert.equal(await early.done, 0);
    assert.deepEqual(early.lines, ["locked"], "a live holder is never robbed");
    holder.kill("SIGKILL");
    await holder.done;
    const later = worker("acquire", { path, timeoutMs: 15_000, staleAfterMs: 400 });
    assert.equal(await later.done, 0);
    assert.deepEqual(later.lines, ["acquired"]);
  });
});

test("many processes at once: the lock is never held by two", async () => {
  await inTemp(async (dir) => {
    const path = join(dir, "session.json");
    // Each holds for 100 ms; with the lock, the held-to-released intervals cannot overlap.
    const workers = Array.from({ length: 4 }, () => worker("hold", { path, holdMs: 100 }));
    const codes = await Promise.all(workers.map((w) => w.done));
    assert.deepEqual(codes, [0, 0, 0, 0]);
    const spans = workers.map((w) => {
      assert.equal(w.lines.length, 2);
      return w.lines.map((l) => Number(l.split(" ")[1]));
    }).sort((x, y) => x[0] - y[0]);
    for (let i = 1; i < spans.length; i++) assert.ok(spans[i][0] >= spans[i - 1][1], `process ${i} took the lock before process ${i - 1} let go`);
  });
});
