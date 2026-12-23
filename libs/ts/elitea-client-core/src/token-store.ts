/**
 * Where a client keeps the signed-in session, and how two processes share it.
 *
 * Refresh tokens rotate: the server accepts each one once, and a second use
 * is read as theft and kills the whole device family. Two terminals that both
 * see an expired access token and both refresh would do exactly that, so every
 * refresh runs under `withLock`, and the process that waited reads the
 * session again before it spends the refresh token it saw earlier.
 *
 * Three ways to hold a session, one interface:
 *  - `FileTokenStore`: a file (mode 0600, replaced atomically) and a lock file.
 *  - `HostTokenStore`: the host owns the credential (Pi does) and gives the
 *    core a way to read and write it; the host's own lock, if any, is the lock.
 *  - Anything else that fits `TokenStore` (an operating-system keychain, for
 *    one, needs no change here: implement the interface and a lock).
 *
 * A token is never put in a message, an error or a log line in this file.
 */
import { randomBytes } from "node:crypto";
import { chmod, link, mkdir, open, readFile, rename, stat, unlink, utimes, writeFile } from "node:fs/promises";
import { hostname } from "node:os";
import { dirname } from "node:path";
import type { Credentials } from "./auth.ts";
import { sleepFor } from "./api.ts";

/** A session is bound to the deployment that issued it: its origin, no trailing slash. */
export interface StoredSession {
  origin: string;
  credentials: Credentials;
}

export interface TokenStore {
  /** The stored session, or undefined when signed out (or the record is unreadable). */
  read(): Promise<StoredSession | undefined>;
  write(session: StoredSession): Promise<void>;
  clear(): Promise<void>;
  /**
   * Runs `fn` while no other caller (in this process or another) holds the
   * lock. The lock is released when `fn` settles. Throws TokenStoreError
   * `locked` when it cannot be taken in time.
   */
  withLock<T>(fn: () => Promise<T>, signal?: AbortSignal): Promise<T>;
}

export class TokenStoreError extends Error {
  constructor(readonly kind: "locked" | "unreadable" | "cancelled", message: string) {
    super(message);
    this.name = "TokenStoreError";
  }
}

export function normalizeOrigin(origin: string): string {
  return origin.replace(/\/+$/, "");
}

function isSession(value: unknown): value is StoredSession {
  if (typeof value !== "object" || value === null) return false;
  const { origin, credentials } = value as Record<string, unknown>;
  if (typeof origin !== "string" || typeof credentials !== "object" || credentials === null) return false;
  const c = credentials as Record<string, unknown>;
  return typeof c.access === "string" && typeof c.refresh === "string" && typeof c.expires === "number" && Number.isFinite(c.expires);
}

/** A promise chain that runs one function at a time: the in-process half of a lock. */
export class Mutex {
  private tail: Promise<unknown> = Promise.resolve();

  /** Runs `fn` after the calls before it. A call whose signal aborts while it waits never runs. */
  async run<T>(fn: () => Promise<T>, signal?: AbortSignal): Promise<T> {
    const turn = this.tail;
    let release!: () => void;
    this.tail = new Promise<void>((resolve) => { release = resolve; });
    try {
      await new Promise<void>((resolve, reject) => {
        if (signal?.aborted) return reject(new TokenStoreError("cancelled", "Waiting for the sign-in lock was cancelled."));
        const onAbort = () => reject(new TokenStoreError("cancelled", "Waiting for the sign-in lock was cancelled."));
        signal?.addEventListener("abort", onAbort, { once: true });
        turn.then(() => { signal?.removeEventListener("abort", onAbort); resolve(); });
      });
    } catch (error) {
      // The turns behind this one wait for the one before it, as they would have.
      void turn.then(release);
      throw error;
    }
    try {
      return await fn();
    } finally {
      release();
    }
  }
}

export interface HostTokenStoreOptions {
  read(): Promise<StoredSession | undefined> | StoredSession | undefined;
  write(session: StoredSession): Promise<void> | void;
  clear(): Promise<void> | void;
  /** The host's own cross-process lock, when it has one. Without it, calls in this process are still serialised. */
  lock?<T>(fn: () => Promise<T>): Promise<T>;
}

/** The host (Pi, an editor) owns the credential; the core reads and writes it through these callbacks. */
export class HostTokenStore implements TokenStore {
  private readonly mutex = new Mutex();

  constructor(private readonly host: HostTokenStoreOptions) {}

  async read(): Promise<StoredSession | undefined> {
    const session = await this.host.read();
    return isSession(session) ? session : undefined;
  }

  async write(session: StoredSession): Promise<void> {
    await this.host.write(session);
  }

  async clear(): Promise<void> {
    await this.host.clear();
  }

  withLock<T>(fn: () => Promise<T>, signal?: AbortSignal): Promise<T> {
    return this.mutex.run(() => (this.host.lock ? this.host.lock(fn) : fn()), signal);
  }
}

export interface FileTokenStoreOptions {
  /** How long to wait for the lock before giving up (default 30 s). */
  lockTimeoutMs?: number;
  /** Poll interval while waiting (default 50 ms, plus jitter). */
  lockPollMs?: number;
  /** A lock of another host, or one we cannot judge, counts as stale after this long (default 2 min). */
  staleAfterMs?: number;
}

interface LockRecord {
  id: string;
  pid: number;
  host: string;
  at: number;
}

const DEFAULT_LOCK_TIMEOUT_MS = 30_000;
const DEFAULT_LOCK_POLL_MS = 50;
const DEFAULT_STALE_AFTER_MS = 120_000;

function isErrno(error: unknown, ...codes: string[]): boolean {
  return typeof error === "object" && error !== null && codes.includes((error as { code?: string }).code ?? "");
}

/** True when a process with this id exists on this host (EPERM means it exists, owned by another user). */
function processAlive(pid: number): boolean {
  try {
    process.kill(pid, 0);
    return true;
  } catch (error) {
    return !isErrno(error, "ESRCH");
  }
}

/**
 * The session in one JSON file, with `<file>.lock` beside it.
 *
 * The file and its directory are created owner-only (0600, 0700) and replaced
 * by writing a temporary file in the same directory and renaming it, so a
 * reader sees the old session or the new one, never half of one.
 *
 * The lock is a file that appears whole, holding its owner's process id: it is
 * written under another name and hard-linked into place, which fails when a lock
 * is there. So a process killed at any moment leaves no lock, or one that names
 * it. A lock whose owner is gone (a crash) is broken. A lock whose owner is a
 * live process on this host is never broken while the owner keeps touching the
 * file (it does, every quarter of `staleAfterMs`), because it may be spending
 * a refresh token; a lock nobody touches for `staleAfterMs` is broken even if
 * its process id now belongs to another program. Breaking is itself serialised
 * by a second exclusive file, so two waiters never both break and then both
 * take it. A lock written by another host (a shared home directory) cannot be
 * checked for a live owner and is judged by age alone.
 */
export class FileTokenStore implements TokenStore {
  private readonly lockPath: string;
  private readonly mutex = new Mutex();
  private readonly options: Required<FileTokenStoreOptions>;

  constructor(private readonly path: string, options: FileTokenStoreOptions = {}) {
    this.lockPath = `${path}.lock`;
    this.options = {
      lockTimeoutMs: options.lockTimeoutMs ?? DEFAULT_LOCK_TIMEOUT_MS,
      lockPollMs: options.lockPollMs ?? DEFAULT_LOCK_POLL_MS,
      staleAfterMs: options.staleAfterMs ?? DEFAULT_STALE_AFTER_MS,
    };
  }

  async read(): Promise<StoredSession | undefined> {
    let text: string;
    try {
      text = await readFile(this.path, "utf8");
    } catch (error) {
      if (isErrno(error, "ENOENT")) return undefined;
      throw new TokenStoreError("unreadable", "The stored sign-in could not be read.");
    }
    // A file that others can read is tightened, not trusted.
    await stat(this.path).then(async (s) => { if (s.mode & 0o077) await chmod(this.path, 0o600); }, () => undefined);
    let value: unknown;
    try {
      value = JSON.parse(text);
    } catch {
      return undefined;
    }
    return isSession(value) ? value : undefined;
  }

  async write(session: StoredSession): Promise<void> {
    await mkdir(dirname(this.path), { recursive: true, mode: 0o700 });
    const temporary = `${this.path}.${process.pid}.${randomBytes(6).toString("hex")}.tmp`;
    const handle = await open(temporary, "wx", 0o600);
    try {
      await handle.writeFile(JSON.stringify(session), "utf8");
      await handle.sync();
    } catch (error) {
      await handle.close().catch(() => undefined);
      await unlink(temporary).catch(() => undefined);
      throw error;
    }
    await handle.close();
    try {
      await rename(temporary, this.path);
    } catch (error) {
      await unlink(temporary).catch(() => undefined);
      throw error;
    }
  }

  async clear(): Promise<void> {
    await unlink(this.path).catch((error: unknown) => {
      if (!isErrno(error, "ENOENT")) throw error;
    });
  }

  withLock<T>(fn: () => Promise<T>, signal?: AbortSignal): Promise<T> {
    return this.mutex.run(async () => {
      const id = await this.acquire(signal);
      // A live holder keeps its lock's modification time current; a lock that
      // stops being touched belongs to a process that is gone, even if another
      // program has since been given the same process id.
      const beat = setInterval(() => {
        const now = new Date();
        void utimes(this.lockPath, now, now).catch(() => undefined);
      }, Math.max(10, this.options.staleAfterMs / 4));
      beat.unref();
      try {
        return await fn();
      } finally {
        clearInterval(beat);
        await this.release(id);
      }
    }, signal);
  }

  private async acquire(signal?: AbortSignal): Promise<string> {
    await mkdir(dirname(this.path), { recursive: true, mode: 0o700 });
    const id = randomBytes(12).toString("hex");
    const record: LockRecord = { id, pid: process.pid, host: hostname(), at: Date.now() };
    const deadline = Date.now() + this.options.lockTimeoutMs;
    for (;;) {
      if (signal?.aborted) throw new TokenStoreError("cancelled", "Waiting for the sign-in lock was cancelled.");
      if (await this.createLock(record)) return id;
      if (await this.breakIfStale()) continue;
      if (Date.now() >= deadline) {
        throw new TokenStoreError("locked", "Another process is refreshing the sign-in. Try again in a moment.");
      }
      await sleepFor(this.options.lockPollMs + Math.random() * this.options.lockPollMs, signal);
    }
  }

  /** Creates the lock with its owner in it. False when there is a lock already. */
  private async createLock(record: LockRecord): Promise<boolean> {
    const text = JSON.stringify(record);
    const temporary = `${this.lockPath}.${record.id}.tmp`;
    try {
      await writeFile(temporary, text, { flag: "wx", mode: 0o600 });
      await link(temporary, this.lockPath);
      return true;
    } catch (error) {
      if (isErrno(error, "EEXIST")) return false;
      if (!isErrno(error, "EPERM", "ENOTSUP", "EOPNOTSUPP", "ENOSYS", "EMLINK")) throw error;
    } finally {
      await unlink(temporary).catch(() => undefined);
    }
    // A file system without hard links: create, then write. A process killed in
    // between leaves a lock without an owner, which is judged by age.
    try {
      await writeFile(this.lockPath, text, { flag: "wx", mode: 0o600 });
      return true;
    } catch (error) {
      if (isErrno(error, "EEXIST")) return false;
      throw error;
    }
  }

  private async readLock(): Promise<{ record?: LockRecord; modified: number } | undefined> {
    let text: string;
    let modified: number;
    try {
      text = await readFile(this.lockPath, "utf8");
      modified = (await stat(this.lockPath)).mtimeMs;
    } catch (error) {
      if (isErrno(error, "ENOENT")) return undefined;
      throw error;
    }
    try {
      const value = JSON.parse(text) as Partial<LockRecord>;
      if (typeof value.id === "string" && typeof value.pid === "number" && typeof value.host === "string") {
        return { record: value as LockRecord, modified };
      }
    } catch { /* no owner in it (see createLock): judged by age below */ }
    return { modified };
  }

  private isStale(lock: { record?: LockRecord; modified: number }): boolean {
    const age = Date.now() - lock.modified;
    // No readable owner: without hard links its writer may be between create and write.
    if (!lock.record) return age > this.options.staleAfterMs;
    // Another host's owner cannot be looked up. On this host, a gone process is
    // stale at once; a live one only while its lock is still being touched.
    if (lock.record.host === hostname() && !processAlive(lock.record.pid)) return true;
    return age > this.options.staleAfterMs;
  }

  /** Removes the lock when its owner is gone. Returns true when the lock file is no longer there to wait on. */
  private async breakIfStale(): Promise<boolean> {
    const seen = await this.readLock();
    if (!seen) return true;
    if (!this.isStale(seen)) return false;
    const guardPath = `${this.lockPath}.break`;
    let guard;
    try {
      guard = await open(guardPath, "wx", 0o600);
    } catch (error) {
      if (!isErrno(error, "EEXIST")) throw error;
      // A breaker that died holding the guard must not block for ever.
      const held = await stat(guardPath).then((s) => s.mtimeMs, () => undefined);
      if (held !== undefined && Date.now() - held > this.options.staleAfterMs) await unlink(guardPath).catch(() => undefined);
      return false;
    }
    try {
      await guard.close();
      // Judge again under the guard: the lock may have changed hands since.
      const again = await this.readLock();
      if (!again) return true;
      if (again.record?.id !== seen.record?.id || !this.isStale(again)) return false;
      await unlink(this.lockPath).catch((error: unknown) => {
        if (!isErrno(error, "ENOENT")) throw error;
      });
      return true;
    } finally {
      await unlink(guardPath).catch(() => undefined);
    }
  }

  private async release(id: string): Promise<void> {
    const lock = await this.readLock().catch(() => undefined);
    // Only the owner removes it: a lock that was broken and retaken is not ours.
    if (lock?.record?.id === id) await unlink(this.lockPath).catch(() => undefined);
  }
}
