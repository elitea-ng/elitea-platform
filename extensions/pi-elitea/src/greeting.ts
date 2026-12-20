/**
 * The session-start greeting and the /elitea-whats-new command.
 *
 * Shows a one-line greeting plus the bundled latest entries — never blocks
 * startup, never hits the network. The selection logic is the same one the
 * /elitea-status command shows (latest three), so the two never disagree.
 */
import type { ExtensionAPI, ExtensionContext } from "@earendil-works/pi-coding-agent";
import { loadWhatsNew, latestEntries, formatGreeting, formatWhatsNew } from "./whatsnew.ts";

export function registerGreeting(pi: ExtensionAPI): void {
  pi.on("session_start", async (_event, ctx: ExtensionContext) => {
    try {
      const entries = await loadWhatsNew();
      ctx.ui.notify(formatGreeting(latestEntries(entries, 3)), "info");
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
