/**
 * Starts a new chat from a chat template (issue 4237).
 *
 * Each participant goes through the SAME steps a hand pick does (`applyParticipantSelection`): the version is
 * resolved, the conversation is created before the first one, and the participant is added with the add-participant
 * route, so the server's admission for the person who opens the chat decides whether it is allowed (their
 * permissions, an archived or unavailable agent, the limits). The template never carries a right of its own. A
 * participant that is refused is left out and named, and the chat still opens with the others. Skills are pinned to
 * the conversation, as the "+" menu's Skills submenu pins them.
 *
 * Exactly one participant in the template, an agent or a pipeline, becomes the active one (the chat already works that
 * way for a hand pick); several are all added and none is active. A skill is never active: it applies to every run.
 */
import type { ProjectId, SkillId } from '@elitea/client-core/ids';

import type { Participant } from '@/entities/participant';
import { ChatParticipantType } from '@/features/chat-participants';
import type { ChatTemplateParticipant } from '@/shared/api/generated/model/chatTemplateParticipant.zod';

import type { CreatedConversation, ParticipantSelectionRuntime } from './useAddEntityParticipant.helpers';
import {
  addedActiveParticipant,
  selectedParticipantInput,
  withActiveParticipant,
  withResolvedVersion,
} from './useAddEntityParticipant.helpers';

export interface ChatTemplateApplyRuntime {
  readonly projectId: ProjectId;
  readonly fetchDetails: ParticipantSelectionRuntime['fetchDetails'];
  readonly addParticipant: ParticipantSelectionRuntime['addParticipant'];
  readonly createConversation: () => Promise<CreatedConversation | undefined>;
  /** Pins a skill to the conversation just created. Rejects with the server's refusal. */
  readonly pinSkill: (conversationId: string, skillId: SkillId) => Promise<void>;
  /** False once the chat this apply was for is gone (another chat opened, the page left): nothing more is added. */
  readonly isCurrent: () => boolean;
}

export interface ChatTemplateOutcome {
  /** The conversation the template made; undefined when nothing could be added and the chat stays a new one. */
  readonly created: CreatedConversation | undefined;
  /** The names left out, in the template's order. */
  readonly skipped: readonly string[];
}

/** The row a "+"-menu pick of this kind carries, as `selectedParticipantInput` reads it. */
export function selectionOf(participant: ChatTemplateParticipant): Record<string, unknown> {
  // Text ids, as the "+" menu's rows carry them: the participant's wire form reads only string ids.
  const base = { id: String(participant.id), name: participant.name, project_id: String(participant.project_id) };
  if (participant.kind === 'agent') return { ...base, participantType: 'application' };
  if (participant.kind === 'pipeline') return { ...base, participantType: 'pipeline', agent_type: 'pipeline' };
  if (participant.kind === 'mcp') return { ...base, participantType: 'toolkit', meta: { mcp: true } };
  return { ...base, participantType: 'toolkit' };
}

/** One conversation for the whole template, created by the first participant that needs it. `made` is what it made, if it was asked. */
function lazyConversation(create: () => Promise<CreatedConversation | undefined>) {
  let pending: Promise<CreatedConversation | undefined> | undefined;
  return {
    get: (): Promise<CreatedConversation | undefined> => {
      pending ??= create();
      return pending;
    },
    made: (): Promise<CreatedConversation | undefined> => (pending ?? Promise.resolve(undefined)).catch(() => undefined),
  };
}

function conversationKey(created: CreatedConversation): string | undefined {
  const key = created.uuid ?? created.id;
  return key === undefined ? undefined : String(key);
}

type Conversation = ReturnType<typeof lazyConversation>;

async function pinTemplateSkill(participant: ChatTemplateParticipant, conversation: Conversation, runtime: ChatTemplateApplyRuntime): Promise<void> {
  const created = await conversation.get();
  const key = created === undefined ? undefined : conversationKey(created);
  if (key === undefined) throw new Error('The conversation was not created.');
  await runtime.pinSkill(key, participant.id);
}

/**
 * The row a hand pick would carry. An agent or a pipeline gets its version; a toolkit or an MCP is read as the person
 * who opens the chat (the project's toolkit list), so it brings its real type and settings, and one that person
 * cannot see is refused here, as it would be missing from their "+" menu.
 */
async function resolveSelection(participant: ChatTemplateParticipant, runtime: ChatTemplateApplyRuntime): Promise<unknown> {
  const selection = selectionOf(participant);
  if (participant.kind !== 'toolkit' && participant.kind !== 'mcp') return withResolvedVersion(selection, runtime.fetchDetails, runtime.projectId);
  const row = await runtime.fetchDetails(ChatParticipantType.Toolkits, String(participant.id), String(participant.project_id));
  if (Object.keys(row).length === 0) throw new Error('The toolkit is not available to this person.');
  const meta = { ...(row['meta'] as Record<string, unknown> | undefined), ...(selection['meta'] as Record<string, unknown> | undefined) };
  return { ...row, ...selection, meta };
}

/** Adds one agent, pipeline, toolkit or MCP as a hand pick does; the participant that may become active, when it does. */
async function addTemplateEntity(
  participant: ChatTemplateParticipant,
  conversation: Conversation,
  runtime: ChatTemplateApplyRuntime,
): Promise<Participant | undefined> {
  const resolved = await resolveSelection(participant, runtime);
  const input = selectedParticipantInput(resolved);
  if (input === undefined) throw new Error('The participant carries nothing to add.');
  const created = await conversation.get();
  if (created?.id === undefined) throw new Error('The conversation was not created.');
  const updated = await runtime.addParticipant({ projectId: runtime.projectId, conversationId: String(created.id), participants: [input] });
  return addedActiveParticipant(resolved, updated);
}

export async function applyChatTemplate(
  participants: readonly ChatTemplateParticipant[],
  runtime: ChatTemplateApplyRuntime,
): Promise<ChatTemplateOutcome> {
  const conversation = lazyConversation(runtime.createConversation);
  const skipped: string[] = [];
  const activatable: Participant[] = [];
  for (const participant of participants) {
    if (!runtime.isCurrent()) break;
    try {
      if (participant.kind === 'skill') await pinTemplateSkill(participant, conversation, runtime);
      else {
        const active = await addTemplateEntity(participant, conversation, runtime);
        if (active !== undefined) activatable.push(active);
      }
    } catch (error: unknown) {
      console.error('[chat template] could not add', participant.kind, participant.id, error);
      skipped.push(participant.name);
    }
  }
  const made = await conversation.made();
  const only = participants.length === 1 ? activatable[0] : undefined;
  return { created: made === undefined ? undefined : withActiveParticipant(made, only), skipped };
}
