import { safeJson } from "./core/safe-text.ts";

/** One JSON document for a script. Control and bidirectional characters stay escaped, so printing it cannot move a terminal. */
export function json(value: unknown): string {
  return safeJson(JSON.stringify(value));
}
