import assert from "node:assert/strict";
import { mkdtemp, readdir, rm, stat, utimes, writeFile, readFile } from "node:fs/promises";
import { hostname, tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { FileTokenStore, HostTokenStore, TokenStoreError, type StoredSession } from "../src/token-store.ts";

const SESSION: StoredSession = { origin: "https://a.example", credentials: { access: "acc-1", refresh: "ref-1", expires: Date.now() + 60_000, device_id: "d1" } };

async function inTemp<T>(fn: (dir: string) => Promise<T>): Promise<T> {
  const dir = await mkdtemp(join(tmpdir(), "elitea-store-"));
  try {
    return await fn(dir);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
}

test("file store: the session round-trips; the file is 0600 and its new directory 0700", async () => {
  await inTemp(async (dir) => {
    const path = join(dir, "state", "session.json");
    const store = new FileTokenStore(path);
    assert.equal(await store.read(), undefined);
    await store.write(SESSION);
    assert.deepEqual(await store.read(), SESSION);
    assert.equal((await stat(path)).mode & 0o777, 0o600);
    assert.equal((await stat(join(dir, "state"))).mode & 0o777, 0o700);
  });
});

test("file store: a write replaces the file whole and leaves no temporary file behind", async () => {
  await inTemp(async (dir) => {
    const path = join(dir, "session.json");
    const store = new FileTokenStore(path);
    await store.write(SESSION);
    await Promise.all(Array.from({ length: 20 }, (_, i) => store.write({ ...SESSION, credentials: { ...SESSION.credentials, access: `acc-${i}` } })));
    const read = await store.read();
    assert.ok(read && /^acc-\d+$/.test(read.credentials.access), "a whole session, never half of one");
    assert.deepEqual(await readdir(dir), ["session.json"]);
  });
});

test("file store: a record that is not a session reads as signed out; a file others can read is tightened", async () => {
  await inTemp(async (dir) => {
    const path = join(dir, "session.json");
    const store = new FileTokenStore(path);
    await writeFile(path, "{not json", { mode: 0o644 });
    assert.equal(await store.read(), undefined);
    await writeFile(path, JSON.stringify({ origin: "x", credentials: { access: 1 } }));
    assert.equal(await store.read(), undefined);
    await store.write(SESSION);
    await import("node:fs/promises").then((fs) => fs.chmod(path, 0o666));
    await store.read();
    assert.equal((await stat(path)).mode & 0o077, 0);
    await store.clear();
    await store.clear();
    assert.equal(await store.read(), undefined);
  });
});

test("file store: a read error never carries the file's text", async () => {
  await inTemp(async (dir) => {
    const path = join(dir, "session.json");
    await writeFile(path, JSON.stringify(SESSION));
    const error = await new FileTokenStore(dir).read().then(() => null, (e: unknown) => e);
    assert.ok(error instanceof TokenStoreError);
    assert.doesNotMatch(error.message, /acc-1|ref-1/);
  });
});

test("file store: calls in one process take the lock one at a time", async () => {
  await inTemp(async (dir) => {
    const store = new FileTokenStore(join(dir, "session.json"));
    let inside = 0;
    let overlap = false;
    await Promise.all(Array.from({ length: 6 }, () => store.withLock(async () => {
      inside++;
      if (inside > 1) overlap = true;
      await new Promise((resolve) => setTimeout(resolve, 5));
      inside--;
    })));
    assert.equal(overlap, false);
    assert.deepEqual(await readdir(dir), [], "the lock file is gone");
  });
});

test("file store: a lock whose owner process is gone is broken", async () => {
  await inTemp(async (dir) => {
    const path = join(dir, "session.json");
    // A pid that cannot belong to a live process on this host.
    await writeFile(`${path}.lock`, JSON.stringify({ id: "dead", pid: 2 ** 22 + 12345, host: hostname(), at: Date.now() }));
    const ran = await new FileTokenStore(path, { lockTimeoutMs: 2_000 }).withLock(async () => "ran");
    assert.equal(ran, "ran");
  });
});

test("file store: a lock of a live process that keeps touching it is not broken, however old its record", async () => {
  await inTemp(async (dir) => {
    const path = join(dir, "session.json");
    const holder = new FileTokenStore(path, { staleAfterMs: 400 });
    let release!: () => void;
    const held = new Promise<void>((resolve) => { release = resolve; });
    let entered!: () => void;
    const inside = new Promise<void>((resolve) => { entered = resolve; });
    const run = holder.withLock(async () => { entered(); await held; });
    await inside;
    const error = await new FileTokenStore(path, { lockTimeoutMs: 1_200, lockPollMs: 20, staleAfterMs: 400 }).withLock(async () => "ran").then(() => null, (e: unknown) => e);
    assert.ok(error instanceof TokenStoreError && error.kind === "locked", "three times the stale time passed with the holder alive");
    release();
    await run;
  });
});

test("file store: a lock that nobody touches is broken even when its process id is alive (the id was reused)", async () => {
  await inTemp(async (dir) => {
    const path = join(dir, "session.json");
    await writeFile(`${path}.lock`, JSON.stringify({ id: "crashed", pid: process.pid, host: hostname(), at: Date.now() - 600_000 }));
    const old = new Date(Date.now() - 600_000);
    await utimes(`${path}.lock`, old, old);
    assert.equal(await new FileTokenStore(path, { lockTimeoutMs: 2_000, staleAfterMs: 1_000 }).withLock(async () => "ran"), "ran");
  });
});

test("file store: a lock of another host is judged by age alone", async () => {
  await inTemp(async (dir) => {
    const path = join(dir, "session.json");
    await writeFile(`${path}.lock`, JSON.stringify({ id: "far", pid: process.pid, host: "some-other-host", at: Date.now() }));
    const fresh = await new FileTokenStore(path, { lockTimeoutMs: 200, lockPollMs: 20, staleAfterMs: 60_000 }).withLock(async () => "ran").then(() => null, (e: unknown) => e);
    assert.ok(fresh instanceof TokenStoreError);
    const aged = await new FileTokenStore(path, { lockTimeoutMs: 2_000, lockPollMs: 20, staleAfterMs: 1 });
    await new Promise((resolve) => setTimeout(resolve, 20));
    assert.equal(await aged.withLock(async () => "ran"), "ran");
  });
});

test("file store: waiting for the lock can be cancelled", async () => {
  await inTemp(async (dir) => {
    const path = join(dir, "session.json");
    await writeFile(`${path}.lock`, JSON.stringify({ id: "mine", pid: process.pid, host: hostname(), at: Date.now() }));
    const controller = new AbortController();
    setTimeout(() => controller.abort(), 50);
    const error = await new FileTokenStore(path, { lockTimeoutMs: 5_000, lockPollMs: 20 }).withLock(async () => 1, controller.signal).then(() => null, (e: unknown) => e);
    assert.ok(error instanceof TokenStoreError && error.kind === "cancelled");
  });
});

test("a call that is waiting behind another in this process stops waiting when its signal aborts, and the ones behind it still run", async () => {
  await inTemp(async (dir) => {
    for (const store of [new FileTokenStore(join(dir, "session.json")), new HostTokenStore({ read: () => undefined, write: () => {}, clear: () => {} })]) {
      let release!: () => void;
      let entered!: () => void;
      const inside = new Promise<void>((resolve) => { entered = resolve; });
      const first = store.withLock(() => new Promise<void>((resolve) => { release = resolve; entered(); }));
      await inside;
      const controller = new AbortController();
      const second = store.withLock(async () => "second", controller.signal).then(() => null, (e: unknown) => e);
      const third = store.withLock(async () => "third");
      controller.abort();
      const error = await second;
      assert.ok(error instanceof TokenStoreError && error.kind === "cancelled");
      release();
      await first;
      assert.equal(await third, "third");
    }
  });
});

test("host store: the host's callbacks hold the session; calls are serialised and the host's own lock is used", async () => {
  let held: StoredSession | undefined = SESSION;
  let hostLocks = 0;
  const store = new HostTokenStore({
    read: () => held,
    write: (s) => { held = s; },
    clear: () => { held = undefined; },
    lock: async (fn) => { hostLocks++; return fn(); },
  });
  assert.deepEqual(await store.read(), SESSION);
  let inside = 0;
  let overlap = false;
  await Promise.all([1, 2, 3].map(() => store.withLock(async () => {
    if (++inside > 1) overlap = true;
    await new Promise((resolve) => setTimeout(resolve, 5));
    inside--;
  })));
  assert.equal(overlap, false);
  assert.equal(hostLocks, 3);
  await store.clear();
  assert.equal(await store.read(), undefined);
});
