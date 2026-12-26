/**
 * Keeps a personal access token out of every text the command line prints.
 *
 * The key comes from `ELITEA_API_KEY` only. Nothing prints it on purpose, but a
 * server's answer, an error from the runtime or a file name can carry one, so
 * every line that leaves the process passes through here: a value that starts
 * with `elitea_pat_` is replaced, and so is the exact value of the key in use
 * (a token of the older form has no such prefix).
 */
import { UsageError, type Env } from "./paths.ts";

const TOKEN_FORM = /elitea_pat_[A-Za-z0-9_\-.~+/=]*/g;
export const REDACTED = "elitea_pat_[hidden]";

/** The key of this run, or undefined when there is none. A malformed key is a usage error that never repeats it. */
export function apiKeyOf(env: Env): string | undefined {
  const raw = env.ELITEA_API_KEY;
  if (raw === undefined) return undefined;
  const key = raw.trim();
  if (key === "") return undefined;
  if (!/^[\x21-\x7e]{8,2048}$/.test(key)) {
    throw new UsageError("ELITEA_API_KEY is not a usable key: it must be one token of printable characters without spaces. Create a personal token in the web app and copy it whole.");
  }
  return key;
}

/** Text with every token form, and the key in use, replaced. */
export function scrub(text: string, key?: string): string {
  const clean = key ? text.split(key).join(REDACTED) : text;
  return clean.replace(TOKEN_FORM, REDACTED);
}
