/**
 * pi-elitea-ng — Elitea support for Pi (pi.dev, the agent harness).
 *
 * Scaffold (M1): the extension registers itself with Pi and does nothing yet.
 * The full design is ADR-0065 (elitea-docs):
 *
 *  - M2: native RFC 8252 login flow + PAT fallback + automatic model discovery.
 *  - M4: gateway native-token acceptance + discovery verification.
 *  - M5: full read tool surface (toolkits, agents, pipelines, usage, budgets, discovery).
 *  - M6: elitea_ask + SSE stream + commands (status, project).
 *  - M7: greeting + whats-new on session start.
 */
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";

export default function (pi: ExtensionAPI): void {
  void pi;
}
