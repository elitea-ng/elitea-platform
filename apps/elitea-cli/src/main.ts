/** Argument parsing and the command table. */
import { parseArgs } from "node:util";
import { agents } from "./agents/index.ts";
import { ask, resume } from "./ask.ts";
import { token, whoami } from "./commands.ts";
import { EXIT, failureOf } from "./failure.ts";
import type { Runtime } from "./io.ts";
import { login, logout } from "./login.ts";
import { json } from "./output.ts";
import { UsageError } from "./paths.ts";
import { CLIENT_VERSION } from "./profile.ts";
import { scrub } from "./secrets.ts";

const HELP = `elitea ${CLIENT_VERSION}: the Elitea command line

Usage: elitea <command> [options]

Commands:
  login              Sign in with the browser. --no-browser: open the address on any
                     machine and paste the address the browser ends on.
  logout             Revoke this sign-in on the server, then remove it from this machine.
                     --local: remove it from this machine only.
  whoami             Show the deployment, who you are and the project that is used.
  token              Print a fresh access token (and nothing else) on standard output, for
                     tools that take a key from a helper command. Exits 3 when signed out.
                     --min-valid <seconds>: refresh unless the token stays good that long.
  agents <export|validate|diff|apply> <dir>
                     Agents and pipelines as files in a directory (for Git). export writes
                     them, validate and diff check them against the deployment and write
                     nothing, apply writes drafts. See: elitea agents --help.
  ask <agent> <question...>
                     Ask an agent or pipeline (its numeric id) and print the answer.
                     The question can come from standard input. --timeout <seconds> (default 60).
  resume <conversation> <answer>
                     Read the answer of an earlier ask that is still running or was cut off.

Options:
  --url <address>    The deployment (also ELITEA_URL). Default: the one you signed in to.
  --project <id>     The project to use (also .elitea/project.json in the repository).
  --json             One JSON document on standard output (login, logout, whoami, ask, resume).
  --version, --help

Exit codes: 0 done; 1 failed; 2 wrong usage; 3 not signed in (run elitea login);
4 this deployment or this version cannot do it; 5 a temporary problem, try again;
6 the run is not finished (parked or still working); 7 refused (a file has a problem, or the
deployment does not allow the change); 130 interrupted.
`;

const COMMON = {
  url: { type: "string" },
  help: { type: "boolean", short: "h" },
} as const;

const OPTIONS = {
  login: { ...COMMON, "no-browser": { type: "boolean" }, json: { type: "boolean" } },
  logout: { ...COMMON, local: { type: "boolean" }, json: { type: "boolean" } },
  whoami: { ...COMMON, project: { type: "string" }, json: { type: "boolean" } },
  token: { ...COMMON, "min-valid": { type: "string" } },
  ask: { ...COMMON, project: { type: "string" }, timeout: { type: "string" }, json: { type: "boolean" } },
  resume: { ...COMMON, project: { type: "string" }, timeout: { type: "string" }, json: { type: "boolean" } },
  agents: {
    ...COMMON, project: { type: "string" }, json: { type: "boolean" }, "dry-run": { type: "boolean" }, adopt: { type: "boolean" },
    force: { type: "boolean" }, "allow-live": { type: "boolean" }, yes: { type: "boolean", short: "y" },
  },
} as const;

type Command = keyof typeof OPTIONS;
const isCommand = (word: string): word is Command => Object.hasOwn(OPTIONS, word);

/** Runs one command line and returns its exit code. Never throws. */
export async function main(argv: string[], runtime: Runtime): Promise<number> {
  // Every line that leaves the process passes the scrub, so a key in a server's answer or an error is never shown.
  const key = runtime.env.ELITEA_API_KEY?.trim() || undefined;
  const rt: Runtime = { ...runtime, io: { ...runtime.io, out: (text) => runtime.io.out(scrub(text, key)), err: (text) => runtime.io.err(scrub(text, key)) } };
  const [first, ...rest] = argv;
  if (first === undefined || first === "help" || first === "--help" || first === "-h") {
    rt.io.out(HELP);
    return first === undefined ? EXIT.usage : EXIT.ok;
  }
  if (first === "--version" || first === "-v" || first === "version") {
    rt.io.out(`elitea ${CLIENT_VERSION}\n`);
    return EXIT.ok;
  }
  let asJson = rest.includes("--json");
  try {
    if (!isCommand(first)) throw new UsageError(`Unknown command "${first.slice(0, 40)}". Run elitea --help.`);
    const parsed = parseArgs({ args: rest, options: OPTIONS[first], allowPositionals: true, strict: true });
    const v = parsed.values as Record<string, string | boolean | undefined>;
    asJson = v.json === true;
    if (v.help) {
      rt.io.out(HELP);
      return EXIT.ok;
    }
    const url = v.url as string | undefined;
    const words = parsed.positionals;
    if (first !== "ask" && first !== "resume" && first !== "agents" && words.length > 0) throw new UsageError(`elitea ${first} takes no arguments (got "${words[0].slice(0, 40)}").`);
    switch (first) {
      case "login": return await login(rt, { url, noBrowser: v["no-browser"] === true, json: asJson });
      case "logout": return await logout(rt, { url, local: v.local === true, json: asJson });
      case "whoami": return await whoami(rt, { url, project: v.project as string | undefined, json: asJson });
      case "token": return await token(rt, { url, minValid: v["min-valid"] as string | undefined });
      case "ask": return await ask(rt, { url, project: v.project as string | undefined, timeout: v.timeout as string | undefined, json: asJson, words });
      case "agents": return await agents(rt, {
        url, project: v.project as string | undefined, json: asJson, words, dryRun: v["dry-run"] === true, adopt: v.adopt === true,
        force: v.force === true, allowLive: v["allow-live"] === true, yes: v.yes === true,
      });
      case "resume": return await resume(rt, { url, project: v.project as string | undefined, timeout: v.timeout as string | undefined, json: asJson, words });
    }
  } catch (error) {
    let failure = rt.signal.aborted ? { code: EXIT.interrupted, kind: "interrupted", message: "Interrupted." } : errorOf(error);
    if (key !== undefined && failure.kind === "signed_out") {
      failure = { ...failure, message: "The deployment did not accept the key in ELITEA_API_KEY. Check that the token is current, has not expired or been revoked, and was made on this deployment." };
    }
    if (asJson) rt.io.out(`${json({ error: { kind: failure.kind, message: failure.message } })}\n`);
    else rt.io.err(`elitea: ${failure.message}\n`);
    return failure.code;
  }
}

function errorOf(error: unknown) {
  // parseArgs names the unknown option or the missing value; its text holds nothing secret.
  if (error instanceof TypeError && (error as { code?: string }).code?.startsWith("ERR_PARSE_ARGS")) {
    return failureOf(new UsageError(`${error.message.split(". ")[0]}. Run elitea --help.`));
  }
  return failureOf(error);
}
