/** `elitea agents <export|validate|diff|apply>`: agents and pipelines as files in a directory. */
import type { Runtime } from "../io.ts";
import { UsageError } from "../paths.ts";
import { apply } from "./apply.ts";
import { check } from "./check.ts";
import { exportAgents } from "./export.ts";

export interface AgentsOptions {
  url?: string;
  project?: string;
  json: boolean;
  dryRun: boolean;
  adopt: boolean;
  force: boolean;
  allowLive: boolean;
  yes: boolean;
  words: string[];
}

/** Which flags each subcommand takes; the others are a usage error, so that no flag is ever ignored. */
const FLAGS: Record<string, Array<keyof AgentsOptions>> = {
  export: [],
  validate: ["adopt", "force", "allowLive"],
  diff: ["adopt", "force", "allowLive"],
  apply: ["dryRun", "adopt", "force", "allowLive", "yes"],
};
const FLAG_NAME: Partial<Record<keyof AgentsOptions, string>> = { dryRun: "--dry-run", adopt: "--adopt", force: "--force", allowLive: "--allow-live", yes: "--yes" };

export async function agents(rt: Runtime, options: AgentsOptions): Promise<number> {
  const [sub, ...words] = options.words;
  if (sub === undefined || !Object.hasOwn(FLAGS, sub)) {
    throw new UsageError("elitea agents needs one of: export <dir>, validate <dir>, diff <dir>, apply <dir>. Run elitea --help.");
  }
  for (const flag of Object.keys(FLAG_NAME) as Array<keyof AgentsOptions>) {
    if (options[flag] === true && !FLAGS[sub].includes(flag)) throw new UsageError(`${FLAG_NAME[flag]} is not an option of elitea agents ${sub}.`);
  }
  if (words.length !== 1) throw new UsageError(`elitea agents ${sub} takes one directory: elitea agents ${sub} <dir>`);
  switch (sub) {
    case "export": return exportAgents(rt, { ...options, words });
    case "validate": return check(rt, { ...options, words }, "validate");
    case "diff": return check(rt, { ...options, words }, "diff");
    default: return apply(rt, { ...options, words });
  }
}
