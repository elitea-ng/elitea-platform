/**
 * The agent files of a directory: finding them, reading them, writing them.
 *
 * The command line never parses a file; it finds the bytes and sends them. What
 * it does decide is where a file may be read from and written to: a name the
 * server gives never leaves the target directory, and a symbolic link is never
 * followed.
 */
import { lstat, mkdir, stat, open, readFile, readdir, realpath, rename, rm } from "node:fs/promises";
import { basename, join, resolve, sep } from "node:path";
import { safeLine } from "../core/safe-text.ts";
import { UsageError } from "../paths.ts";

/** The key of an agent in a project: the file is named by it. */
export const KEY = /^[a-z0-9_-]{1,64}$/;
export const FILE_NAME = /^([a-z0-9_-]{1,64})\.agent\.(md|zip)$/;
export const MAX_FILES = 500;

/**
 * Names that Windows keeps for devices, with any extension: a file called
 * `con.agent.md` cannot be made there. A key of one of these names is written
 * as `_<key>`, and read back by dropping that mark, so the same repository
 * works on every system.
 */
const RESERVED = /^(con|prn|aux|nul|com[0-9]|lpt[0-9])$/;
export const stemOf = (key: string): string => (RESERVED.test(key) ? `_${key}` : key);
export const keyOfStem = (stem: string): string => (stem.startsWith("_") && RESERVED.test(stem.slice(1)) ? stem.slice(1) : stem);
export const MAX_FILE_BYTES = 10 * 1024 * 1024;
const MAX_DEPTH = 6;
const SKIPPED_DIRECTORIES = new Set(["node_modules"]);

const keyOfName = (stem: string | undefined): string | null => (stem === undefined ? null : keyOfStem(stem));

export interface AgentFile {
  /** Path relative to the directory, with `/` on every system, for messages and for the server. */
  path: string;
  /** The key taken from the file name when it has the form `<key>.agent.md`, else null. */
  nameKey: string | null;
  kind: "md" | "zip";
  bytes: Buffer;
}

export interface Walk {
  files: AgentFile[];
  /** Entries that were not read, each with the reason: a link, a file that is too large, too many files. */
  skipped: Array<{ path: string; reason: string }>;
}

/** The directory a command works on: it must exist, and is named by the person (a link to a directory is theirs to choose). */
export async function directoryOf(cwd: string, word: string | undefined, what: string): Promise<string> {
  if (word === undefined || word.trim() === "") throw new UsageError(`elitea agents ${what} needs a directory: elitea agents ${what} <dir>`);
  const dir = resolve(cwd, word);
  let info;
  try {
    info = await lstat(dir);
    if (info.isSymbolicLink()) info = await lstat(await realpath(dir));
  } catch {
    throw new UsageError(`${safeLine(word, 120)} is not a directory that exists.`);
  }
  if (!info.isDirectory()) throw new UsageError(`${safeLine(word, 120)} is not a directory.`);
  return dir;
}

/** The directory an export writes to: made when it does not exist, never a file or a link to one. */
export async function exportDirectory(cwd: string, word: string | undefined): Promise<string> {
  if (word === undefined || word.trim() === "") throw new UsageError("elitea agents export needs a directory: elitea agents export <dir>");
  const dir = resolve(cwd, word);
  const info = await stat(dir).catch(() => null);
  if (info === null) await mkdir(dir, { recursive: true });
  else if (!info.isDirectory()) throw new UsageError(`${safeLine(word, 120)} exists and is not a directory.`);
  return dir;
}

/** Every `*.agent.md` and `*.agent.zip` under the directory, in a fixed order. A link is skipped and said. */
export async function walk(root: string): Promise<Walk> {
  const files: AgentFile[] = [];
  const skipped: Walk["skipped"] = [];
  const visit = async (dir: string, prefix: string, depth: number): Promise<void> => {
    const entries = (await readdir(dir, { withFileTypes: true })).sort((a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0));
    for (const entry of entries) {
      const path = `${prefix}${entry.name}`;
      if (entry.isSymbolicLink()) {
        if (/\.agent\.(md|zip)$/.test(entry.name)) skipped.push({ path, reason: "a symbolic link is not followed" });
        continue;
      }
      if (entry.isDirectory()) {
        if (entry.name.startsWith(".") || SKIPPED_DIRECTORIES.has(entry.name)) continue;
        if (depth >= MAX_DEPTH) skipped.push({ path, reason: "too deep" });
        else await visit(join(dir, entry.name), `${path}/`, depth + 1);
        continue;
      }
      const kind = /\.agent\.md$/.test(entry.name) ? "md" : /\.agent\.zip$/.test(entry.name) ? "zip" : null;
      if (!entry.isFile() || kind === null) continue;
      if (files.length >= MAX_FILES) {
        skipped.push({ path, reason: `more than ${MAX_FILES} files` });
        continue;
      }
      const full = join(dir, entry.name);
      const size = (await lstat(full)).size;
      if (size > MAX_FILE_BYTES) {
        skipped.push({ path, reason: `larger than ${MAX_FILE_BYTES / 1024 / 1024} MiB` });
        continue;
      }
      const bytes = await readFile(full);
      files.push({ path, nameKey: keyOfName(FILE_NAME.exec(entry.name)?.[1]), kind, bytes });
    }
  };
  await visit(root, "", 0);
  return { files, skipped };
}

/** The `key` of the front matter of a markdown file, for naming only; the server is the reader of the file. */
export function frontMatterKey(bytes: Buffer): string | null {
  const text = bytes.subarray(0, 64 * 1024).toString("utf8").replace(/\r\n?/g, "\n");
  if (!text.startsWith("---\n")) return null;
  const end = text.indexOf("\n---", 4);
  const head = end < 0 ? text : text.slice(4, end);
  const found = /^key:[ \t]*(?:"([^"\n]*)"|'([^'\n]*)'|([^\s#'"][^\n#]*?))[ \t]*(?:#.*)?$/m.exec(head);
  const value = found?.[1] ?? found?.[2] ?? found?.[3];
  return value !== undefined && KEY.test(value) ? value : null;
}

export type WriteResult = "written" | "updated" | "unchanged";

/**
 * Writes one exported file into the directory. `name` must be `<key>.agent.md`
 * or `<key>.agent.zip`: it is checked here again, so that no other caller can
 * hand it a path. An existing file that is not a plain file (a link, a
 * directory) is refused, never followed. The same bytes leave the file alone.
 */
export async function writeInto(root: string, name: string, bytes: Buffer): Promise<WriteResult> {
  if (!FILE_NAME.test(name) || basename(name) !== name) throw new UsageError(`"${safeLine(name, 80)}" is not a file name that an export may write.`);
  const base = resolve(root);
  const target = resolve(base, name);
  if (!target.startsWith(`${base}${sep}`)) throw new UsageError(`"${safeLine(name, 80)}" would leave the directory.`);
  await mkdir(base, { recursive: true });
  let existing: Awaited<ReturnType<typeof lstat>> | undefined;
  try {
    existing = await lstat(target);
  } catch { /* new file */ }
  if (existing && !existing.isFile()) throw new UsageError(`${safeLine(name, 80)} exists and is not a plain file (a link or a directory), so it is not replaced.`);
  if (existing && (await readFile(target)).equals(bytes)) return "unchanged";
  // A new name next to the target, created exclusively; the rename then replaces a plain file or makes a new one.
  const temporary = join(base, `.${name}.${process.pid}.${Date.now()}.tmp`);
  const handle = await open(temporary, "wx", 0o644);
  try {
    await handle.writeFile(bytes);
  } finally {
    await handle.close();
  }
  try {
    await rename(temporary, target);
  } catch (error) {
    await rm(temporary, { force: true });
    throw error;
  }
  return existing ? "updated" : "written";
}
