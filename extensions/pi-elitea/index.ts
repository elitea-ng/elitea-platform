/**
 * pi-elitea-ng — Elitea support for Pi (pi.dev, the agent harness).
 *
 * Registers the `elitea` provider with a native RFC 8252 browser sign-in
 * (PAT fallback for headless/CI) and automatic model discovery from the
 * gateway. Built on ADR-0065:
 * https://github.com/elitea-ng/elitea-docs/blob/main/docs/internal/03-architecture/adrs/adr-0065-native-pi-extension.mdx
 */
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { getAgentDir } from "@earendil-works/pi-coding-agent";
import { registerElitea } from "./src/extension.ts";

export default function (pi: ExtensionAPI): void {
  registerElitea(pi, getAgentDir);
}
