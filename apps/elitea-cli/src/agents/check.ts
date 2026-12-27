/** `elitea agents validate <dir>` and `elitea agents diff <dir>`: ask the server, write nothing. */
import { safeLine } from "../core/safe-text.ts";
import { connect, sourceNote } from "../connection.ts";
import { EXIT, Refused } from "../failure.ts";
import type { Runtime } from "../io.ts";
import { agentsProject } from "./project.ts";
import { directoryOf } from "./files.ts";
import { checkDirectory, type Checked } from "./plan.ts";
import { checkJson, printCheck } from "./report.ts";

export interface CheckOptions {
  url?: string;
  project?: string;
  json: boolean;
  /** The three options of a plan, each on only when the person passed it. */
  adopt: boolean;
  force: boolean;
  allowLive: boolean;
  words: string[];
}

/** The deployment, the project and the plan of the directory: the start of all three commands that read files. */
export async function prepare(rt: Runtime, options: CheckOptions, extra: { withServerList: boolean; command: "validate" | "diff" | "apply" }) {
  const dir = await directoryOf(rt.cwd, options.words[0], "validate");
  const connection = await connect(rt, options.url);
  const resolution = await agentsProject(rt, connection, options.project, extra.command);
  const project = resolution.project;
  rt.io.err(`Checking ${safeLine(options.words[0] ?? "", 80)} against ${safeLine(project.name, 80)} (#${project.id}, ${sourceNote(resolution)})...\n`);
  const checked: Checked = await checkDirectory(rt, connection, project.id, dir, { flags: { adopt: options.adopt, force: options.force, allowLive: options.allowLive }, withServerList: extra.withServerList });
  return { connection, project, dir, checked };
}

export async function check(rt: Runtime, options: CheckOptions, mode: "validate" | "diff"): Promise<number> {
  const { project, checked } = await prepare(rt, options, { withServerList: mode === "diff", command: mode });
  if (options.json) rt.io.out(`${checkJson(project.id, checked)}\n`);
  else printCheck(rt.io, checked, { diff: mode === "diff" });
  if (checked.problemCount > 0) {
    const message = `${checked.problemCount} problem${checked.problemCount === 1 ? "" : "s"} in the files. Nothing was written.`;
    if (!options.json) throw new Refused(message);
    rt.io.err(`elitea: ${message}\n`);
    return EXIT.refused;
  }
  return EXIT.ok;
}
