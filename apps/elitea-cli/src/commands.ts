/** `elitea token`, `elitea whoami`: the commands that read the stored session. */
import { ApiError } from "./core/api.ts";
import { safeLine } from "./core/safe-text.ts";
import type { ObjectId } from "./core/ids.ts";
import { NOT_SIGNED_IN, EXIT } from "./failure.ts";
import { OVERRIDE_CODE, connect, resolveProject, sourceNote } from "./connection.ts";
import type { Runtime } from "./io.ts";
import { UsageError } from "./paths.ts";
import { json } from "./output.ts";
import { apiKeyOf } from "./secrets.ts";

/** The longest a caller may ask the token to stay good for: an access token lives 15 minutes. */
const MAX_MIN_VALID_S = 600;

/**
 * Prints a fresh access token and nothing else on standard output, for tools
 * that take a static key and call a helper (Claude Code `apiKeyHelper`, Codex
 * `auth.command`). Everything else goes to standard error. Exits non-zero, with
 * nothing on standard output, when signed out.
 */
export async function token(rt: Runtime, options: { url?: string; minValid?: string }): Promise<number> {
  let minValidMs = 0;
  if (options.minValid !== undefined) {
    const seconds = Number(options.minValid);
    if (!/^\d+$/.test(options.minValid.trim()) || seconds > MAX_MIN_VALID_S) throw new UsageError(`--min-valid is a number of seconds from 0 to ${MAX_MIN_VALID_S}`);
    minValidMs = seconds * 1000;
  }
  if (apiKeyOf(rt.env) !== undefined) throw new UsageError("elitea token never prints ELITEA_API_KEY. A tool that needs the key reads the variable itself.");
  const connection = await connect(rt, options.url, { minValidMs });
  const access = await connection.session.accessToken(rt.signal);
  if (access === null) {
    rt.io.err(`${NOT_SIGNED_IN}\n`);
    return EXIT.signedOut;
  }
  rt.io.out(`${access}\n`);
  return EXIT.ok;
}

export async function whoami(rt: Runtime, options: { url?: string; project?: string; json: boolean }): Promise<number> {
  const connection = await connect(rt, options.url);
  if ((await connection.session.accessToken(rt.signal)) === null) {
    rt.io.err(`${NOT_SIGNED_IN}\n`);
    return EXIT.signedOut;
  }
  const me = await connection.api.get<Record<string, unknown>>("/social/author", { signal: rt.signal });
  const text = (value: unknown) => (typeof value === "string" && value !== "" ? safeLine(value, 120) : null);
  const user = { id: text(me?.id), name: text(me?.name), email: text(me?.email) };
  let project: { id: ObjectId; name: string; source: string } | null = null;
  let projectNote = "";
  try {
    const resolution = await resolveProject(rt, connection, options.project);
    project = { id: resolution.project.id, name: resolution.project.name, source: resolution.source };
    projectNote = sourceNote(resolution);
  } catch (error) {
    // A broken --project or binding file is the person's to fix; say so, and still show who they are.
    if (!(error instanceof ApiError) || (error.code !== OVERRIDE_CODE && error.kind !== "not-found")) throw error;
    projectNote = `no project: ${safeLine(error.message, 300)}`;
  }
  if (options.json) {
    rt.io.out(`${json({ origin: connection.origin, user, project, signed_in: true })}\n`);
  } else {
    rt.io.out([
      `Deployment  ${connection.origin}`,
      `User        ${user.name ?? "(no name)"}${user.email ? ` <${user.email}>` : ""}${user.id ? ` (id ${user.id})` : ""}`,
      `Project     ${project ? `${project.name} (#${project.id}), ${projectNote}` : projectNote}`,
      "",
    ].join("\n"));
  }
  return EXIT.ok;
}
