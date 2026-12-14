/**
 * Start refusals whose machine code has a sentence of its own in the
 * catalogue: the run never started, so the chat shows this text in place of
 * the server's English `message`.
 */
import { t } from "@/shared/i18n";

// A Map, not an object literal: a code such as `toString` must not reach the prototype.
const CODED_START_REFUSALS: ReadonlyMap<string, () => string> = new Map([
  // ADR-0050 7c: an addressed agent left the conversation (or never was in it).
  [
    "addressee_not_in_conversation",
    () => t("chatMessages.floor.addresseeNotInConversation", "One of the agents you addressed is no longer in this conversation. Remove the mention or add the agent again, then send."),
  ],
  // More than five skills in one message, ~skill mentions and picks together (#3711).
  [
    "project_skills_limit",
    () => t("chatMessages.skills.invocationLimit", "A message can use at most five skills. Remove a ~skill mention or a picked skill, then send."),
  ],
]);

/** The catalogue sentence for a start refusal's `error` code, or undefined when the code has none. */
export function codedStartRefusalText(error: unknown): string | undefined {
  return typeof error === "string" ? CODED_START_REFUSALS.get(error)?.() : undefined;
}
