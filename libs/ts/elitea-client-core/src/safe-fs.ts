/**
 * File access that keeps to a root directory.
 *
 * Names come from a model, a server or a file in a repository, so none of them
 * is trusted: a `..` segment, an absolute path, a drive letter, a backslash and
 * a symbolic link that leads out of the root all end in a refusal. Nothing in
 * here imports Pi, so a later shared core can take it as it is.
 */
import { link, lstat, mkdir, readdir, realpath, rename, unlink } from "node:fs/promises";
import { createWriteStream } from "node:fs";
import { Transform } from "node:stream";
import { pipeline } from "node:stream/promises";
import { randomBytes } from "node:crypto";
import { basename, dirname, isAbsolute, join, relative, resolve, sep } from "node:path";
import { ApiError } from "./api.ts";

/** `inner` is `root` or lies under it. Both are real paths. */
export function isInside(root: string, inner: string): boolean {
  const rel = relative(root, inner);
  return rel === "" || (!isAbsolute(rel) && rel.split(sep)[0] !== "..");
}

/** The segments of a relative path that is written under a root; throws for anything that could leave it. */
export function relativeSegments(value: string, what = "path"): string[] {
  if (typeof value !== "string" || value === "" || value.length > 1_000) throw new ApiError("bad-input", `${what} must be a relative path of at most 1000 characters`);
  if (value.includes("\0") || value.includes("\\")) throw new ApiError("bad-input", `${what} must not contain a NUL character or a backslash`);
  if (value.startsWith("/") || /^[A-Za-z]:/.test(value)) throw new ApiError("bad-input", `${what} must be relative to the working directory`);
  const segments = value.split("/");
  if (segments.some((s) => s === "" || s === "." || s === "..")) throw new ApiError("bad-input", `${what} must not contain empty, "." or ".." segments`);
  return segments;
}

/**
 * The directory a file goes in, made one level at a time. A level that is a
 * link, or a file, is refused: a link in the middle of a path is how a write
 * leaves the root.
 */
async function ensureDirectories(root: string, segments: string[]): Promise<string> {
  let current = root;
  for (const segment of segments) {
    const next = join(current, segment);
    const info = await lstat(next).catch((error: NodeJS.ErrnoException) => (error.code === "ENOENT" ? null : Promise.reject(error)));
    if (info === null) {
      await mkdir(next, { mode: 0o755 });
    } else if (info.isSymbolicLink()) {
      throw new ApiError("bad-input", `${segment} is a symbolic link; files are not written through links`);
    } else if (!info.isDirectory()) {
      throw new ApiError("bad-input", `${segment} exists and is not a directory`);
    }
    current = next;
  }
  return current;
}

export interface Destination {
  /** The absolute file name. */
  file: string;
  /** Present when a file is already there. */
  exists: boolean;
}

/** The file `rel` under `root` (a real path), after the checks above; the directories are created. */
export async function prepareDestination(root: string, rel: string, overwrite: boolean): Promise<Destination> {
  const segments = relativeSegments(rel, "path");
  const dir = await ensureDirectories(root, segments.slice(0, -1));
  const name = segments[segments.length - 1] as string;
  const file = join(dir, name);
  const info = await lstat(file).catch((error: NodeJS.ErrnoException) => (error.code === "ENOENT" ? null : Promise.reject(error)));
  if (info?.isSymbolicLink()) throw new ApiError("bad-input", `${name} is a symbolic link; files are not written through links`);
  if (info && !info.isFile()) throw new ApiError("bad-input", `${name} exists and is not a file`);
  if (info && !overwrite) throw new ApiError("conflict", `${name} already exists; pass overwrite to replace it`);
  return { file, exists: info !== null };
}

/** A counter that stops a stream that is longer than allowed. */
function limit(max: number): Transform {
  let seen = 0;
  return new Transform({
    transform(chunk: Buffer, _encoding, done) {
      seen += chunk.length;
      if (seen > max) done(new ApiError("bad-input", `The file is larger than the limit of ${max} bytes`));
      else done(null, chunk);
    },
  });
}

/**
 * Write a stream to `destination` through a temporary file next to it. The
 * target appears whole or not at all; without `overwrite` an existing file is
 * never replaced (link fails when the name is taken).
 */
export async function writeStreamTo(destination: Destination, source: NodeJS.ReadableStream, maxBytes: number, overwrite: boolean, mode = 0o644): Promise<number> {
  const temp = join(dirname(destination.file), `.elitea-${randomBytes(6).toString("hex")}.part`);
  let written = 0;
  const counter = limit(maxBytes);
  counter.on("data", (chunk: Buffer) => { written += chunk.length; });
  try {
    await pipeline(source, counter, createWriteStream(temp, { flags: "wx", mode }));
    if (overwrite) await rename(temp, destination.file);
    else {
      await link(temp, destination.file).catch((error: NodeJS.ErrnoException) => {
        throw error.code === "EEXIST" ? new ApiError("conflict", `${basename(destination.file)} already exists; pass overwrite to replace it`) : error;
      });
      await unlink(temp);
    }
    return written;
  } catch (error) {
    await unlink(temp).catch(() => undefined);
    throw error;
  }
}

/** A glob over a working directory: `*` and `?` inside a segment, `**` for any depth. No other syntax. */
export function globToRegExp(segment: string): RegExp {
  const body = segment.replace(/[.+^${}()|[\]\\]/g, "\\$&").replace(/\*/g, "[^/]*").replace(/\?/g, "[^/]");
  return new RegExp(`^${body}$`);
}

export function isGlob(value: string): boolean {
  return /[*?]/.test(value);
}

const SKIPPED_DIRECTORIES = new Set([".git", "node_modules"]);

/**
 * The files under `root` that match `pattern` (relative, `/`-separated), sorted,
 * at most `max + 1` so the caller can tell that there are more. A link is
 * listed, not followed: the caller's own check decides whether it leads out.
 */
export async function matchFiles(root: string, pattern: string, max: number): Promise<string[]> {
  const parts = relativeSegments(pattern, "pattern");
  // `build/**` means every file below build/.
  if (parts[parts.length - 1] === "**") parts.push("*");
  const found: string[] = [];
  const walk = async (dir: string, index: number, prefix: string): Promise<void> => {
    if (found.length > max) return;
    const part = parts[index] as string;
    const last = index === parts.length - 1;
    if (part === "**") {
      if (last) return;
      await walk(dir, index + 1, prefix);
      const entries = await readdir(dir, { withFileTypes: true }).catch(() => []);
      for (const entry of entries.sort((a, b) => a.name.localeCompare(b.name))) {
        // Like a shell glob, `**` does not go into hidden directories (.aws, .ssh, .git).
        if (entry.isDirectory() && !SKIPPED_DIRECTORIES.has(entry.name) && !entry.name.startsWith(".")) await walk(join(dir, entry.name), index, `${prefix}${entry.name}/`);
      }
      return;
    }
    const matcher = globToRegExp(part);
    const entries = await readdir(dir, { withFileTypes: true }).catch(() => []);
    for (const entry of entries.sort((a, b) => a.name.localeCompare(b.name))) {
      if (!matcher.test(entry.name)) continue;
      // `*` and `?` do not match a leading dot (.env, .npmrc); a segment that starts with one does.
      if (entry.name.startsWith(".") && !part.startsWith(".")) continue;
      if (last) {
        if (entry.isFile() || entry.isSymbolicLink()) found.push(`${prefix}${entry.name}`);
      } else if (entry.isDirectory() && !SKIPPED_DIRECTORIES.has(entry.name)) {
        await walk(join(dir, entry.name), index + 1, `${prefix}${entry.name}/`);
      }
    }
  };
  await walk(root, 0, "");
  return [...new Set(found)].sort();
}

export interface Source {
  /** What the person or the model typed. */
  given: string;
  /** The real file, links followed. */
  real: string;
  /** The file name that is sent (the last segment of the given path). */
  name: string;
  size: number;
  /** The real file is not under the working directory. */
  outside: boolean;
}

/** A regular file to read, relative to `cwd` or absolute; links are followed and the result says whether it left `cwd`. */
export async function resolveSource(cwd: string, given: string): Promise<Source> {
  if (typeof given !== "string" || given.trim() === "" || given.includes("\0")) throw new ApiError("bad-input", "path must be a file name");
  const root = await realpath(cwd);
  const absolute = resolve(root, given);
  let real: string;
  try {
    real = await realpath(absolute);
  } catch {
    throw new ApiError("not-found", `No such file: ${given}`);
  }
  const info = await lstat(real);
  if (!info.isFile()) throw new ApiError("bad-input", `${given} is not a regular file`);
  return { given, real, name: basename(absolute), size: info.size, outside: !isInside(root, real) };
}

/** The body of an answer, read with a bound: a longer one is refused before it is all in memory. */
export async function readBody(response: Response, maxBytes: number): Promise<Buffer> {
  const declared = Number(response.headers.get("content-length"));
  if (Number.isFinite(declared) && declared > maxBytes) {
    await response.body?.cancel().catch(() => undefined);
    throw new ApiError("bad-input", `The answer is ${declared} bytes; the limit is ${maxBytes}`);
  }
  const chunks: Buffer[] = [];
  let seen = 0;
  if (!response.body) return Buffer.alloc(0);
  const reader = response.body.getReader();
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    seen += value.length;
    if (seen > maxBytes) {
      await reader.cancel().catch(() => undefined);
      throw new ApiError("bad-input", `The answer is larger than the limit of ${maxBytes} bytes`);
    }
    chunks.push(Buffer.from(value));
  }
  return Buffer.concat(chunks);
}

const CONTROL_DIRECTORIES = new Set([".git", ".pi", ".elitea", ".claude", ".github", ".husky", ".vscode", "node_modules"]);
const CONTROL_FILES = new Set(["agents.md", "claude.md", "package.json", ".gitmodules", ".gitattributes", ".npmrc", ".envrc"]);

/**
 * Why a write to `rel` needs the person: it is under a directory, or is a file, that configures how tools
 * and agents run in the repository (a hook, a setting, an instruction file). Empty when it does not.
 */
export function controlPathReason(rel: string): string | null {
  const segments = rel.split("/");
  const hit = segments.find((s) => CONTROL_DIRECTORIES.has(s.toLowerCase()));
  if (hit) return `${hit} configures tools and agents of the repository`;
  const name = (segments[segments.length - 1] ?? "").toLowerCase();
  return CONTROL_FILES.has(name) ? `${segments[segments.length - 1]} configures tools and agents of the repository` : null;
}
