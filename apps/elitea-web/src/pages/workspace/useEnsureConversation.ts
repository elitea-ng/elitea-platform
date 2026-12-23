/**
 * Creates the server conversation on the first send, exactly the way the
 * agents page's "Chat with agent" does: the conversation, then the USER and
 * APPLICATION participants (nothing server-side adds the user on the REST
 * path, and the agent resolver refuses a conversation without that mapping).
 *
 * The conversation is marked as Local work (`source: local_work`), with the
 * folder's NAME (never its path) in `meta`: web Chats keeps it under its
 * "Local work" filter and opens it read-only, because only this computer can
 * continue it.
 *
 * The thread's other agents (ADR-0050 decision 7f, `companions`) are added
 * with it, and on a later send to an existing conversation too (the add is
 * get-or-create): a cloud agent's mapping says `executor: cloud`. The answer
 * names each agent's participant id, which a message's `addressed_to` uses.
 * The add keeps an existing mapping as it was, so a companion the person moved
 * between local and cloud has its mapping's `executor` rewritten afterwards
 * (`executorFixes`): Main reads where an agent runs from the mapping.
 *
 * A thread run by a saved team (#3053) is created the same way: the lead as the
 * composer's agent, the other members as companions, on the team's versions,
 * then the lead as `meta.floor` (`writeThreadLead`), as Teams → Start writes it.
 */
import { useCallback } from 'react';

import { metaWithLead } from '@elitea/client-core/conversation';

import { conversationApi } from '@/entities/conversation';
import { useAddParticipantMutation, useUpdateParticipantSettingsMutation } from '@/entities/participant';
import type { SocialAuthorProfile } from '@/shared/api/generated/model';
import { useGetCurrentAuthor } from '@/shared/api/generated/social/social';
import { unwrapBody } from '@/shared/api/unwrap';
import { LOCAL_WORK_SOURCE, localWorkMeta } from '@/shared/lib/localWork';
import { parseObjectId, wireId, type AgentId, type ProjectId, type VersionId } from '@elitea/client-core/ids';

const MAX_NAME = 80;

/** The agent (or pipeline) a conversation is created for. */
export interface ConversationAgent {
  projectId: ProjectId;
  applicationId: AgentId;
  applicationName: string;
  versionId: VersionId;
  agentType: string;
}

/** Another agent of the thread (ADR-0050 decision 7f). */
export interface CompanionAgent {
  applicationId: AgentId;
  applicationName: string;
  versionId: VersionId;
  agentType: string;
  cloud: boolean;
}

/** An agent participant of the thread, as the add answered it. */
export interface ThreadAgent {
  participantId: number;
  applicationId: AgentId;
  name: string;
  /** The version the participant is pinned to; 0 for an unpinned one (it runs its agent's default version, #1926). */
  versionId: VersionId;
  cloud: boolean;
}

/** A conversation participant as its detail lists it. */
interface DetailParticipant {
  readonly id?: string | number;
  readonly entity_name?: string;
  readonly entity_meta?: { readonly id?: string | number; readonly name?: unknown; readonly [key: string]: unknown };
  readonly entity_settings?: { readonly [key: string]: unknown };
  readonly meta?: { readonly [key: string]: unknown };
}

/** A participant's pinned version: 0 when unpinned (no `version_id`, or null, #1926); `undefined` when unreadable. */
function pinnedVersionOf(participant: DetailParticipant): VersionId | undefined {
  const pin = participant.entity_settings?.['version_id'];
  if (pin === undefined || pin === null || pin === 0 || pin === '0') return 0;
  return parseObjectId(pin) ?? undefined;
}

const positiveId = (n: number): boolean => Number.isSafeInteger(n) && n > 0;

/** The name a participant shows: its own, else its agent's; `''` for none. */
function participantNameOf(participant: DetailParticipant): string {
  const named = [participant.meta?.['name'], participant.entity_meta?.name].find((name): name is string => typeof name === 'string' && name.trim() !== '');
  return named?.trim() ?? '';
}

/** The agent participants of a conversation's detail (a thread reopened later: its agents are not in the composer's state). */
export function threadAgentsOf(participants: readonly DetailParticipant[] | undefined): ThreadAgent[] {
  return (participants ?? []).flatMap((participant): ThreadAgent[] => {
    const participantId = Number(participant.id);
    const applicationId = parseObjectId(participant.entity_meta?.id);
    // An unpinned participant is an agent of the thread too: version 0.
    const versionId = pinnedVersionOf(participant);
    if (participant.entity_name !== 'application' || !positiveId(participantId) || applicationId === null || versionId === undefined) return [];
    return [{ participantId, applicationId, name: participantNameOf(participant), versionId, cloud: participant.entity_settings?.['executor'] === 'cloud' }];
  });
}

/**
 * The mappings whose `executor` differs from where the person now wants the agent to run (`agents`, as the add
 * answered them), each with the whole `entity_settings` to write: the participant's own, `executor: cloud` set or
 * removed. Only for agents the server already had: a new mapping is written as asked.
 */
export function executorFixes(
  participants: readonly DetailParticipant[] | undefined,
  agents: readonly ThreadAgent[],
): { participantId: number; settings: Record<string, unknown> }[] {
  return agents.flatMap((agent) => {
    const participant = (participants ?? []).find((p) => Number(p.id) === agent.participantId);
    if (participant === undefined) return [];
    const { executor, ...rest } = participant.entity_settings ?? {};
    if ((executor === 'cloud') === agent.cloud) return [];
    return [{ participantId: agent.participantId, settings: agent.cloud ? { ...rest, executor: 'cloud' } : rest }];
  });
}

export interface EnsuredConversation {
  id: string;
  /** The thread's agents, the composer's first; empty when nothing was added (an existing thread of one agent). */
  agents: ThreadAgent[];
  /** The thread's `meta` as this call wrote it (the lead, `meta.floor`); absent when it wrote none. */
  meta?: Record<string, unknown>;
}

export interface EnsureConversationInput extends ConversationAgent {
  /** An existing conversation to reuse; '' creates one. */
  conversationId: string;
  /**
   * `conversationId` was created by an earlier attempt that may have failed
   * before its participants were added: add them now. Safe to repeat — the
   * server's add is get-or-create per entity, all-or-nothing per batch.
   */
  completeSetup?: boolean;
  /**
   * Called with the new conversation's id as soon as it exists, BEFORE the
   * participants are added, so a caller can retry in it (with
   * `completeSetup`) instead of creating another one when the add fails.
   */
  onCreated?: (conversationId: string) => void;
  prompt: string;
  /**
   * The message's client id (#3077): a conversation this call creates is created once per id (Main answers the one an
   * earlier create with it made), so a duplicate send makes no second thread.
   */
  clientRequestId?: string;
  /** The workspace folder's display name, recorded on the conversation. */
  folderName: string;
  /** The thread's other agents: added on every send (get-or-create), so a companion added later joins too. */
  companions?: readonly CompanionAgent[];
  /**
   * The composer's agent is the lead of the team the thread is run by (#3053): a thread this call creates (or
   * completes) gets `meta.floor {policy: lead}` naming its participant, as Teams → Start writes it for a chat.
   */
  lead?: boolean;
}

/** A companion's APPLICATION participant: a cloud agent's mapping says `executor: cloud` (Main reads it when it routes). */
export function companionParticipant(projectId: ProjectId, companion: CompanionAgent) {
  return {
    entity_name: 'application',
    entity_meta: { id: wireId(companion.applicationId), name: companion.applicationName, project_id: wireId(projectId) },
    entity_settings: {
      version_id: wireId(companion.versionId),
      // A team's member is added as Teams → Start adds it: its type is the version's own, not written here.
      ...(companion.agentType === '' ? {} : { agent_type: companion.agentType }),
      variables: [],
      icon_meta: {},
      ...(companion.cloud ? { executor: 'cloud' } : {}),
    },
  };
}

/** The USER and APPLICATION participants a new conversation needs (the "Chat with agent" shape; a pipeline is an application with `agent_type: pipeline`). */
export function agentParticipants(userId: string | number, agent: ConversationAgent) {
  return [
    { entity_name: 'user', entity_meta: { id: Number(userId) } },
    {
      entity_name: 'application',
      entity_meta: { id: wireId(agent.applicationId), name: agent.applicationName, project_id: wireId(agent.projectId) },
      entity_settings: { version_id: wireId(agent.versionId), agent_type: agent.agentType, variables: [], icon_meta: {} },
    },
  ];
}

/** The signed-in user's author id (`undefined` until it is read). */
export function useSignedInUserId(): string | number | undefined {
  const author = useGetCurrentAuthor();
  return (unwrapBody(author.data) as SocialAuthorProfile | undefined)?.id;
}

/** The create's `client_request_id`, only when the send has one. */
function requestIdField(id: string | undefined): { client_request_id?: string } {
  return id === undefined ? {} : { client_request_id: id };
}

export function useEnsureConversation(): (input: EnsureConversationInput) => Promise<EnsuredConversation> {
  const { mutateAsync: createConversation } = conversationApi.useCreate();
  const { mutateAsync: addParticipants } = useAddParticipantMutation();
  const { mutateAsync: updateSettings } = useUpdateParticipantSettingsMutation();
  const { mutateAsync: editConversation } = conversationApi.useEdit();
  const userId = useSignedInUserId();

  return useCallback(
    async (input) => {
      const companions = input.companions ?? [];
      if (input.conversationId !== '' && input.completeSetup !== true && companions.length === 0) return { id: input.conversationId, agents: [] };
      if (userId === undefined) throw new Error('The signed-in user is not loaded yet.');
      let id = input.conversationId;
      if (id === '') {
        const conversation = await createConversation({
          projectId: input.projectId,
          name: input.prompt.trim().slice(0, MAX_NAME) || input.applicationName,
          is_private: true,
          source: LOCAL_WORK_SOURCE,
          meta: localWorkMeta(input.folderName),
          ...requestIdField(input.clientRequestId),
        });
        id = String(conversation.id);
        input.onCreated?.(id);
      }
      const added = await addParticipants({
        projectId: input.projectId,
        conversationId: id,
        participants: [...agentParticipants(userId, input), ...companions.map((companion) => companionParticipant(input.projectId, companion))],
      });
      // The answer lists this request's participants in its order: the user, the composer's agent, the companions.
      const wanted = [{ applicationId: input.applicationId, applicationName: input.applicationName, versionId: input.versionId, cloud: false }, ...companions];
      const agents = wanted.flatMap((agent, index): ThreadAgent[] => {
        const participantId = Number(added[index + 1]?.id);
        return Number.isSafeInteger(participantId) && participantId > 0
          ? [{ participantId, applicationId: agent.applicationId, name: agent.applicationName, versionId: agent.versionId, cloud: agent.cloud }]
          : [];
      });
      if (input.conversationId !== '' && companions.length > 0) {
        const companionAgents = agents.slice(1);
        const fixes = executorFixes((await conversationApi.details({ projectId: input.projectId, id })).participants, companionAgents);
        for (const fix of fixes) {
          await updateSettings({ projectId: input.projectId, conversationId: id, participantId: String(fix.participantId), settings: fix.settings });
        }
      }
      return withTeamLead(input, { id, agents }, editConversation);
    },
    [addParticipants, createConversation, editConversation, updateSettings, userId],
  );
}

/**
 * The participant to write as the thread's lead: the composer's agent of a team thread under policy `lead`, only in a
 * thread this call creates or completes (a later send never moves the lead the person may have changed since), and
 * only with another agent beside it (one agent answers anyway). `undefined`: no lead to write.
 */
export function teamLeadOf(input: Pick<EnsureConversationInput, 'lead' | 'conversationId' | 'completeSetup' | 'applicationId'>, agents: readonly ThreadAgent[]): number | undefined {
  if (input.lead !== true || (input.conversationId !== '' && input.completeSetup !== true) || agents.length < 2) return undefined;
  const first = agents[0];
  return first !== undefined && first.applicationId === input.applicationId ? first.participantId : undefined;
}

type EditMeta = (params: { projectId: ProjectId; id: string; meta: Record<string, unknown> }) => Promise<unknown>;

/** The ensured thread, with the team's lead written when this call created it for a lead team (`teamLeadOf`). */
async function withTeamLead(input: EnsureConversationInput, ensured: EnsuredConversation, edit: EditMeta): Promise<EnsuredConversation> {
  const lead = teamLeadOf(input, ensured.agents);
  if (lead === undefined) return ensured;
  return { ...ensured, meta: await writeThreadLead(input.projectId, ensured.id, lead, edit) };
}

/**
 * Writes `leadParticipantId` as the thread's lead (`meta.floor {policy: lead}`, what Teams → Start writes for a chat).
 * A conversation update replaces its whole meta, so the meta is read first and every other key kept (`metaWithLead`,
 * as the chat's lead control writes it). Answers the meta written.
 */
export async function writeThreadLead(
  projectId: ProjectId,
  conversationId: string,
  leadParticipantId: number,
  edit: EditMeta,
): Promise<Record<string, unknown>> {
  const detail = await conversationApi.details({ projectId, id: conversationId });
  const meta = metaWithLead(detail.meta, leadParticipantId);
  await edit({ projectId, id: conversationId, meta });
  return meta;
}
