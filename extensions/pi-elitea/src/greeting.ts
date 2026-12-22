/**
 * The session-start greeting and the /elitea-whats-new command.
 *
 * The greeting is shown once per extension version, and only when an Elitea
 * deployment is configured (the extension is global; a Pi user who never set
 * Elitea up must not see it). A first run shows the three setup steps. It
 * never blocks startup and never hits the network.
 */
import { chmod, mkdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import type { ExtensionAPI, ExtensionContext } from "@earendil-works/pi-coding-agent";
import { CLIENT_VERSION, readEliteaConfig } from "./extension.ts";
import { loadWhatsNew, latestEntries, formatGreeting, formatWhatsNew } from "./whatsnew.ts";

export const ONBOARDING =
  "Elitea in Pi — three steps: (1) set your deployment (ELITEA_ORIGIN or the elitea provider in ~/.pi/agent/models.json), " +
  "(2) run /login elitea, (3) pick a project with /elitea-project. /elitea-status shows where you are.";

function stateFile(getAgentDir: () => string): string {
  return join(getAgentDir(), "extensions", "pi-elitea", "greeting.json");
}

async function lastSeenVersion(getAgentDir: () => string): Promise<string | null | undefined> {
  try {
    const parsed = JSON.parse(await readFile(stateFile(getAgentDir), "utf8")) as { lastSeenVersion?: unknown };
    return typeof parsed.lastSeenVersion === "string" ? parsed.lastSeenVersion : null;
  } catch {
    return undefined; // never greeted
  }
}

async function markSeen(getAgentDir: () => string): Promise<void> {
  try {
    await mkdir(join(getAgentDir(), "extensions", "pi-elitea"), { recursive: true, mode: 0o700 });
    await writeFile(stateFile(getAgentDir), JSON.stringify({ lastSeenVersion: CLIENT_VERSION }), { encoding: "utf8", mode: 0o600 });
    await chmod(stateFile(getAgentDir), 0o600);
  } catch {
    // Best effort: worst case the greeting shows again.
  }
}

export function registerGreeting(pi: ExtensionAPI, getAgentDir: () => string): void {
  pi.on("session_start", async (_event, ctx: ExtensionContext) => {
    try {
      const config = await readEliteaConfig(getAgentDir());
      if (!config.origin) return;
      const seen = await lastSeenVersion(getAgentDir);
      if (seen === CLIENT_VERSION) return;
      const entries = await loadWhatsNew();
      const greeting = formatGreeting(latestEntries(entries, 3));
      ctx.ui.notify(seen === undefined ? `${ONBOARDING}\n\n${greeting}` : greeting, "info");
      await markSeen(getAgentDir);
    } catch {
      // The greeting is best-effort; a broken list never blocks the session.
    }
  });

  pi.registerCommand("elitea-whats-new", {
    description: "Show the bundled Elitea whats-new entries",
    handler: async (_args, ctx) => {
      try {
        const entries = await loadWhatsNew();
        ctx.ui.notify(formatWhatsNew(entries), "info");
      } catch (error) {
        ctx.ui.notify(`Unable to read whats-new: ${error instanceof Error ? error.message : String(error)}`, "warning");
      }
    },
  });
}
