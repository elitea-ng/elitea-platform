/**
 * Account commands: /elitea-logout (revoke this device's sign-in on the
 * server) and /elitea-devices (list and revoke the account's native devices).
 *
 * Pi's own /logout only deletes the stored credential locally; the device
 * stays signed in on the server until its refresh token expires. These
 * commands use the deployment's existing RFC 7009 revoke and device routes.
 */
import { join } from "node:path";
import type { ExtensionAPI, ExtensionContext } from "@earendil-works/pi-coding-agent";
import { readStoredCredential } from "@earendil-works/pi-coding-agent";
import { ApiClient, ApiError, errorText } from "./api.ts";
import { revokeToken } from "./auth.ts";
import { fetchDiscovery } from "./discovery.ts";
import { readEliteaConfig } from "./extension.ts";
import { safeLine } from "./safe-text.ts";

interface DeviceRow {
  id: string;
  client_id?: string;
  client_name?: string;
  device_name?: string;
  platform?: string;
  client_version?: string;
  last_seen_at?: string;
  revoked_at?: string | null;
  current?: boolean;
}

export function formatDevices(devices: DeviceRow[]): string {
  // The server omits revoked devices unless asked; a row that says otherwise is not listed as signed in.
  devices = devices.filter((d) => !d.revoked_at);
  if (devices.length === 0) return "No signed-in devices.";
  const lines = devices.map((d) => {
    // A device names itself at sign-in: untrusted text.
    const bits = safeLine([d.device_name ?? d.client_name ?? d.client_id ?? "device", d.platform, d.client_version].filter(Boolean).join(" · "));
    const seen = d.last_seen_at ? ` · last seen ${d.last_seen_at.slice(0, 10)}` : "";
    return `${d.current ? "▶" : " "} ${d.id}  ${bits}${seen}${d.current ? "  (this device)" : ""}`;
  });
  return `Signed-in devices (${devices.length}):\n${lines.join("\n")}\n\nRevoke one with /elitea-devices revoke <id>`;
}

export function registerAccount(pi: ExtensionAPI, getAgentDir: () => string): void {
  const clientFor = async (ctx: ExtensionContext): Promise<ApiClient> => {
    const config = await readEliteaConfig(getAgentDir());
    if (!config.origin) throw new ApiError("unauthenticated", "No Elitea deployment is configured. Set ELITEA_ORIGIN or add the elitea provider to ~/.pi/agent/models.json.");
    return new ApiClient(config.origin, async () => (await ctx.modelRegistry.getApiKeyForProvider("elitea")) ?? null);
  };

  pi.registerCommand("elitea-logout", {
    description: "Sign this device out of Elitea on the server (revokes the stored sign-in)",
    handler: async (_args, ctx) => {
      const config = await readEliteaConfig(getAgentDir());
      if (!config.origin) {
        ctx.ui.notify("No Elitea deployment is configured.", "warning");
        return;
      }
      const stored = readStoredCredential("elitea", join(getAgentDir(), "auth.json"));
      const refresh = stored && stored.type === "oauth" && typeof stored.refresh === "string" ? stored.refresh : "";
      if (!refresh) {
        ctx.ui.notify("No Elitea browser sign-in is stored (a personal access token is revoked in the Elitea web app). Pi's /logout removes the stored credential.", "info");
        return;
      }
      try {
        const discovery = await fetchDiscovery(config.origin, ctx.signal);
        if (!discovery.nativeAuth) {
          ctx.ui.notify("This deployment no longer offers browser sign-in, so there is nothing to revoke. Run /logout to remove the stored credential.", "info");
          return;
        }
        const revoked = await revokeToken(discovery.nativeAuth.revocationEndpoint, refresh, ctx.signal);
        ctx.ui.notify(
          revoked
            ? "Signed out on the server: this device's Elitea sign-in is revoked. Run /logout to remove the stored credential from Pi."
            : "The server did not confirm the revoke. Try again, or revoke the device with /elitea-devices; then run /logout.",
          revoked ? "info" : "warning",
        );
      } catch (error) {
        ctx.ui.notify(`Could not revoke the sign-in (${error instanceof Error ? error.message : String(error)}). Try again, or use /elitea-devices.`, "warning");
      }
    },
  });

  pi.registerCommand("elitea-devices", {
    description: "List the account's signed-in devices, or revoke one: /elitea-devices [revoke <id>]",
    handler: async (args, ctx) => {
      const [verb, id] = args.trim().split(/\s+/);
      try {
        const client = await clientFor(ctx);
        if (verb === "revoke") {
          if (!id) {
            ctx.ui.notify("Usage: /elitea-devices revoke <device-id>", "warning");
            return;
          }
          if (typeof ctx.ui.confirm !== "function" || (ctx as { hasUI?: boolean }).hasUI === false) {
            ctx.ui.notify("Revoking a device needs an interactive confirmation; run this command in the Pi UI.", "warning");
            return;
          }
          const listing = await client.get<{ devices?: DeviceRow[] }>("/auth/native/devices", { signal: ctx.signal });
          const isCurrent = (listing?.devices ?? []).some((d) => d.id === id && d.current);
          const ok = await ctx.ui.confirm(
            isCurrent ? "Revoke THIS device" : "Revoke device",
            isCurrent
              ? `Device ${id} is the one this Pi is signed in with. Revoking it signs this Pi out; the next request will ask you to run /login elitea. Continue?`
              : `Sign out device ${id}? Its next request will ask to sign in again.`,
          );
          if (!ok) return;
          await client.delete(`/auth/native/devices/${encodeURIComponent(id)}`, { signal: ctx.signal });
          ctx.ui.notify(`Device ${id} revoked.`, "info");
          return;
        }
        const body = await client.get<{ devices?: DeviceRow[] }>("/auth/native/devices", { signal: ctx.signal });
        ctx.ui.notify(formatDevices(Array.isArray(body?.devices) ? body.devices : []), "info");
      } catch (error) {
        const hint = error instanceof ApiError && error.kind === "not-found"
          ? " (the deployment has no native client registered, or the device id is unknown)"
          : "";
        ctx.ui.notify(`${errorText(error)}${hint}`, "warning");
      }
    },
  });
}
