/**
 * Start refusals whose machine code has a sentence of its own in the
 * catalogue: the run never started, so the chat shows this text in place of
 * the server's English `message`. A code in SERVER_WORDED_CODES keeps the
 * server's message when it sends one, because that message carries a number
 * the catalogue cannot (the skill count, #3711); its catalogue sentence is
 * the fallback.
 */
import { isGrantsOffRefusal } from "@/features/unattended";
import { t } from "@/shared/i18n";

// A Map, not an object literal: a code such as `toString` must not reach the prototype.
const CODED_START_REFUSALS: ReadonlyMap<string, () => string> = new Map([
  // ADR-0050 7c: an addressed agent left the conversation (or never was in it).
  [
    "addressee_not_in_conversation",
    () => t("chatMessages.floor.addresseeNotInConversation", "One of the agents you addressed is no longer in this conversation. Remove the mention or add the agent again, then send."),
  ],
  // More than five skills named in one message, ~skill mentions and picks together (#3711); pins do not count (#4090).
  [
    "project_skills_limit",
    () => t("chatMessages.skills.invocationLimit", "A message can name at most five skills, without the skills pinned to the conversation. Remove a ~skill mention or a picked skill, then send."),
  ],
]);

const SERVER_WORDED_CODES: ReadonlySet<string> = new Set(["project_skills_limit"]);

/** The skill refusals: the person changes the message (or its pins) and sends it again, so the composer gets it back (#4090). */
const MESSAGE_EDIT_CODES: ReadonlySet<unknown> = new Set(["project_skills_limit", "project_skills_too_large", "project_skill_name_conflict", "project_skill_unknown"]);

/** What the caller does after a refused start: send again without the grant (ADR-0045), or give the message back to edit. */
export function startRefusalRemedy(body: unknown): { readonly grantsOff?: true; readonly editMessage?: true } {
  const code = typeof body === "object" && body !== null ? (body as Readonly<Record<string, unknown>>)["error"] : undefined;
  return {
    ...(isGrantsOffRefusal(body) ? { grantsOff: true as const } : {}),
    ...(MESSAGE_EDIT_CODES.has(code) ? { editMessage: true as const } : {}),
  };
}

/** The sentence for a start refusal's `error` code, or undefined when the code has none. */
export function codedStartRefusalText(error: unknown, serverMessage?: unknown): string | undefined {
  if (typeof error !== "string") return undefined;
  if (SERVER_WORDED_CODES.has(error) && typeof serverMessage === "string" && serverMessage.trim() !== "") return serverMessage;
  return CODED_START_REFUSALS.get(error)?.();
}
