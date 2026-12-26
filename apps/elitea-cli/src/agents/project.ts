/**
 * The project an `elitea agents` command works on.
 *
 * A guess (a saved choice, the personal project, the first usable project) is
 * fine for reading in a terminal. It is never fine where nobody is looking: a
 * pipeline that forgot its project would write drafts into a project that
 * nobody chose. So:
 *  - with `ELITEA_API_KEY` set, every agents command needs the project named
 *    (`--project` or the repository's `.elitea/project.json`);
 *  - `apply` (also `--dry-run`) needs it named too, unless it runs in a terminal and the
 *    person confirms the project it names;
 *  - an empty `--project ""` is a usage error, never "no project".
 */
import { safeLine } from "../core/safe-text.ts";
import { resolveProject, sourceNote, type Connection } from "../connection.ts";
import type { Runtime } from "../io.ts";
import { UsageError } from "../paths.ts";

export type Chosen = Awaited<ReturnType<typeof resolveProject>>;

export async function agentsProject(rt: Runtime, connection: Connection, flag: string | undefined, command: "export" | "validate" | "diff" | "apply"): Promise<Chosen> {
  if (flag !== undefined && flag.trim() === "") {
    throw new UsageError("--project is empty. Name the project with its GUID, or leave the option out and use .elitea/project.json. (A pipeline variable that is not set gives an empty value.)");
  }
  const chosen = await resolveProject(rt, connection, flag);
  const named = chosen.source === "flag" || chosen.source === "binding";
  if (named) return chosen;
  const how = "Name it with --project <project id> or in the repository's .elitea/project.json.";
  if (connection.keyed) throw new UsageError(`elitea agents ${command} with ELITEA_API_KEY needs the project to be named, so that a pipeline never works in a project nobody chose. ${how}`);
  if (command !== "apply") return chosen;
  if (!rt.io.stdinIsTTY) throw new UsageError(`elitea agents apply needs the project to be named outside a terminal. ${how}`);
  rt.io.err(`No project is named, so this would be ${safeLine(chosen.project.name, 80)} (#${chosen.project.id}, ${sourceNote(chosen)}). Use it? [y/N] `);
  const answer = ((await rt.io.readLine(rt.signal)) ?? "").trim().toLowerCase();
  if (answer !== "y" && answer !== "yes") throw new UsageError(`The project was not confirmed. ${how}`);
  return chosen;
}
