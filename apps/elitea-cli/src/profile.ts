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

/** Client id an admin registers on the deployment (the `native_clients` surface). */
export const CLIENT_ID = "elitea-cli";

function packageVersion(): string {
  try {
    // src/ and dist/ both sit one level below the package root.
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
  productName: "elitea",
  signInCommand: "elitea login",
  updateHint: `npm install -g @elitea-ng/cli@${CLIENT_VERSION.includes("-") ? "beta" : "latest"}`,
  conversationLabel: "CLI ask",
});
