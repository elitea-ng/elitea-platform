/**
 * The project binding of a repository: `.elitea/project.json`.
 *
 * One file format, shared with the other coding clients:
 *
 *     { "version": 1, "project_id": "254d24d7-d582-43db-8eba-218657890e39" }
 *
 * The file is untrusted input. A repository that someone else wrote can hold
 * any text in it, so it is read only after Pi trusts the project, it names a
 * project and nothing else (a deployment address or a sign-in address in it is
 * never read), it must be a plain small file and not a link, and the project it
 * names must be one the signed-in person can use. Nothing in here imports Pi.
 */
import { lstat, open, realpath } from "node:fs/promises";
import { dirname, join } from "node:path";
import { ApiError } from "./api.ts";
import { prepareDestination, writeStreamTo } from "./safe-fs.ts";
import { Readable } from "node:stream";
import { isOldNumberId, parseObjectId, type ObjectId } from "./ids.ts";

/** The code of an error that is about the flag or the binding file, so the footer can tell it from a failing server. */
export const OVERRIDE_CODE = "project_override";
const unusable = (message: string) => new ApiError("bad-input", message, undefined, OVERRIDE_CODE);

export const BINDING_DIRECTORY = ".elitea";
export const BINDING_FILE = "project.json";
const MAX_BINDING_BYTES = 4_096;
const MAX_DEPTH = 40;

export interface Binding {
  projectId: ObjectId;
  /** The file, for messages. */
  file: string;
}

/** The repository root: the closest directory (from `cwd` up) that holds `.git`, or `cwd` itself. */
export async function repositoryRoot(cwd: string): Promise<string> {
  let dir = cwd;
  for (let depth = 0; depth < MAX_DEPTH; depth++) {
    if (await lstat(join(dir, ".git")).then(() => true, () => false)) return dir;
    const parent = dirname(dir);
    if (parent === dir) break;
    dir = parent;
  }
  return cwd;
}

/** The text of a binding file, as a project id; throws a message that names what is wrong. */
export function parseBinding(text: string): ObjectId {
  let value: unknown;
  try {
    value = JSON.parse(text);
  } catch {
    throw unusable("is not valid JSON");
  }
  if (typeof value !== "object" || value === null || Array.isArray(value)) throw unusable("must be a JSON object");
  const record = value as Record<string, unknown>;
  if (record.version !== 1) throw unusable('must have "version": 1');
  const id = record.project_id;
  const parsed = parseObjectId(id);
  if (parsed === null) {
    throw unusable(
      isOldNumberId(id)
        ? '"project_id" is an old project number, which the platform no longer accepts. Choose the project again and write its GUID (the project id) there'
        : '"project_id" must be a project id (a GUID)',
    );
  }
  return parsed;
}

/**
 * The binding of the repository that holds `cwd`, or null when there is none.
 * A file that exists and is wrong is an error, not a reason to use another
 * project: the repository is meant to use one project.
 */
export async function readBinding(cwd: string): Promise<Binding | null> {
  const root = await repositoryRoot(cwd);
  const directory = join(root, BINDING_DIRECTORY);
  const file = join(directory, BINDING_FILE);
  const label = `${BINDING_DIRECTORY}/${BINDING_FILE}`;
  const missing = (error: NodeJS.ErrnoException) => (error.code === "ENOENT" || error.code === "ENOTDIR" ? null : Promise.reject(error));
  const parent = await lstat(directory).catch(missing);
  if (parent === null) return null;
  if (parent.isSymbolicLink() || !parent.isDirectory()) throw unusable(`${BINDING_DIRECTORY} is a link or not a directory; the binding is not read`);
  const info = await lstat(file).catch(missing);
  if (info === null) return null;
  if (info.isSymbolicLink() || !info.isFile()) throw unusable(`${label} is a link or not a regular file; the binding is not read`);
  if (info.size > MAX_BINDING_BYTES) throw unusable(`${label} is larger than ${MAX_BINDING_BYTES} bytes`);
  const handle = await open(file, "r");
  try {
    const text = await handle.readFile({ encoding: "utf8" });
    try {
      return { projectId: parseBinding(text), file };
    } catch (error) {
      throw unusable(`${label} ${error instanceof Error ? error.message : "is not valid"}`);
    }
  } finally {
    await handle.close();
  }
}

/** Write the binding of the repository that holds `cwd`. The caller has asked the person. Returns the file. */
export async function writeBinding(cwd: string, projectId: ObjectId): Promise<string> {
  const root = await repositoryRoot(cwd);
  const destination = await prepareDestination(await realpath(root), `${BINDING_DIRECTORY}/${BINDING_FILE}`, true);
  const text = `${JSON.stringify({ version: 1, project_id: projectId }, null, 2)}\n`;
  await writeStreamTo(destination, Readable.from([Buffer.from(text)]), MAX_BINDING_BYTES, true);
  return destination.file;
}
