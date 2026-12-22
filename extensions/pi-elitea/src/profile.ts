/**
 * What the shared client core needs to know about this client: its registered
 * id, its version (from package.json) and the words its messages use. Importing
 * this module sets it, so every module that talks to the deployment imports it
 * before it uses the core.
 */
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { configureClient } from "./core/client-profile.ts";

/** Client id registered in the deployment (admin native_clients). */
export const CLIENT_ID = "pi-extension";

function packageVersion(): string {
  try {
    const here = dirname(fileURLToPath(import.meta.url));
    const pkg = JSON.parse(readFileSync(join(here, "..", "package.json"), "utf8")) as { version?: unknown };
    return typeof pkg.version === "string" ? pkg.version : "0.0.0";
  } catch {
    return "0.0.0";
  }
}

export const CLIENT_VERSION = packageVersion();

configureClient({
  clientId: CLIENT_ID,
  version: CLIENT_VERSION,
  productName: "pi-elitea-ng",
  signInCommand: "/login elitea",
  updateHint: "pi update",
  conversationLabel: "Pi ask",
});

/** The registration an admin must make for the browser sign-in to work. */
export const REGISTRATION_HINT =
  `an admin must register the native client \`${CLIENT_ID}\` (redirect URI \`http://127.0.0.1/oauth/callback\`, enabled) on this deployment`;
