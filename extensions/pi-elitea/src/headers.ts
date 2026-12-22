/**
 * The extension's `X-Client-Version` header — every request the extension
 * makes carries it, so the deployment's 426 gate can judge this client.
 */
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

let cached: string | undefined;

export function clientVersion(): string {
  if (cached) return cached;
  try {
    const here = dirname(fileURLToPath(import.meta.url));
    const pkg = JSON.parse(readFileSync(join(here, "..", "package.json"), "utf8")) as { version?: unknown };
    cached = typeof pkg.version === "string" ? pkg.version : "0.0.0";
  } catch {
    cached = "0.0.0";
  }
  return cached;
}

export function requestHeaders(extra: Record<string, string> = {}): Record<string, string> {
  return { "x-client-version": clientVersion(), ...extra };
}
