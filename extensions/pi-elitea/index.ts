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
import { registerAsk } from "./src/ask-tools.ts";
import { registerChats } from "./src/chats.ts";
import { registerGreeting } from "./src/greeting.ts";
import { registerAccount } from "./src/account.ts";

export default function (pi: ExtensionAPI): void {
  registerElitea(pi, getAgentDir);
  const session = registerTools(pi, getAgentDir);
  registerAsk(pi, session);
  registerChats(pi, session);
  registerAccount(pi, getAgentDir);
  registerGreeting(pi, getAgentDir);
}
