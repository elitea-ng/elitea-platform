/**
 * The `X-Client-Version` header: every request a client makes carries it, so
 * the deployment's 426 gate can judge this client. The version comes from the
 * client profile.
 */
import { clientProfile } from "./client-profile.ts";

export function clientVersion(): string {
  return clientProfile().version;
}

export function requestHeaders(extra: Record<string, string> = {}): Record<string, string> {
  return { "x-client-version": clientVersion(), ...extra };
}
