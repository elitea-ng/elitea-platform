/**
 * pi-elitea-ng — Elitea support for Pi (pi.dev, the agent harness).
 *
 * Registers the `elitea` provider with a native RFC 8252 browser sign-in
 * (PAT fallback for headless/CI) and automatic model discovery from the
 * gateway, and the read-only resource tools: discovery, toolkits, agents and
 * pipelines, usage and budgets, plus the /elitea-project command.
 *
 * Built on ADR-0065.
 */
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { getAgentDir } from "@earendil-works/pi-coding-agent";
import { registerElitea } from "./src/extension.ts";
import { registerTools } from "./src/tools.ts";

export default function (pi: ExtensionAPI): void {
  const agentDir = getAgentDir();
  registerElitea(pi, getAgentDir);
  registerTools(pi, getAgentDir);
}
