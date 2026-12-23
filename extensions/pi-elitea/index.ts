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
import { DialogQueue } from "./src/decide.ts";
import { registerRunTool } from "./src/run-tool.ts";
import { registerRuns } from "./src/runs.ts";
import { registerClientSession } from "./src/client-session.ts";
import { registerGreeting } from "./src/greeting.ts";
import { registerAccount } from "./src/account.ts";
import { registerArtifacts } from "./src/artifact-tools.ts";
import { registerSkills } from "./src/skill-tools.ts";

export default function (pi: ExtensionAPI): void {
  registerElitea(pi, getAgentDir);
  registerClientSession(pi);
  const session = registerTools(pi, getAgentDir);
  const dialogs = new DialogQueue();
  registerAsk(pi, session, dialogs);
  registerRunTool(pi, registerRuns(pi, session, dialogs));
  registerChats(pi, session);
  registerArtifacts(pi, session);
  registerSkills(pi, session, getAgentDir);
  registerAccount(pi, getAgentDir);
  registerGreeting(pi, getAgentDir);
}
