import type { components } from '@/api/generated/elitea.gen';
import { budgetRefusalText, budgetScopeOf } from '@/features/usage/budgetRefusal';
import { parseServerTime } from '@/lib/time';
import { classifyMessage, participantKindOf, type MessageClass } from '@elitea/client-core/conversation';
import type { BlockedNotice, CloudSubAgentLane, DelegationNotice } from '@elitea/client-core/stream';

import { CAP_REACHED_CODE, capReachedNotice, kindOfFailureCode } from '@/features/chat/blockedNotice';

import { storedDelegationNotices } from '@/features/chat/delegationNotices';
import { storedSubAgents } from '@/features/chat/subAgentLanes';
import { projectInstructionsOf, ranInFullAuto, ranOutsideSandbox, type ProjectInstructionsRecord } from '@/features/localWork/model';
import type { ObjectId } from '@/api/ids';

/**
 * Persisted conversation history → what the thread renders.
 *
 * `message_groups` / `message_items` are not typed by the server contract yet
 * (they arrive as loose JSON), so everything here is read defensively: a
 * field of the wrong type is treated as absent, and item types we cannot show
 * on mobile are skipped and flagged.
 */

type ConversationDetail = components['schemas']['ConversationDetail'];
type Participant = components['schemas']['ConversationParticipant'];

export type ChatRole = 'user' | 'assistant';

export interface ChatMessage {
  /** Stable key: the group uuid, else `g<id>`. */
  key: string;
  groupId: number | null;
  uuid: string | null;
  role: ChatRole;
  /** The author's participant row id (who answered), when known. */
  authorParticipantId: number | null;
  /**
   * The signed-in user wrote it (drawn as "me"). False for another person in
   * a shared conversation, and for every assistant message.
   */
  mine: boolean;
  /** Display name of the author: the agent, or another person; null for "me". */
  author: string | null;
  text: string;
  /** Epoch ms, or null if the server sent nothing parsable. */
  createdAt: number | null;
  /** The server still writes this message (a turn in progress). */
  isStreaming: boolean;
  /** The group had items mobile does not render (canvases, …). */
  hasUnsupportedItems: boolean;
  /** Files sent with the message (`attachment_message` items). */
  attachments: ChatAttachment[];
  /** Why the answer failed (`meta.is_error`), else null. A failed turn is stored with no text. */
  error: string | null;
  /** The group this one answers (`reply_to_id`): an answer's question. */
  replyToGroupId: number | null;
  /**
   * The run that wrote this answer (`meta.execution_generation`): the
   * question's id for the first answer, the `regeneration_id` after a
   * regeneration. How the app proves a regeneration replaced the answer.
   */
  generation: string | null;
  /** Where the answer ran (`meta.executed_by`: `desktop` for a Local work turn on a laptop), when recorded. */
  executedBy?: string | null;
  /** The rendering class (ADR-0050 decision 7e, `classifyMessage`), from the contract 1.38 fields. */
  messageClass?: MessageClass;
  /** The author's persona `role`, when its soul sets one. */
  authorRole?: string | null;
  /** Participant ids the message is addressed to (`addressed_to`, contract 1.38); empty for everyone. */
  addressedTo?: number[];
  /** Client contract 1.48: the temporary sub-agents a cloud answer started (`meta.subagents_v1`). */
  subAgents?: CloudSubAgentLane[];
  /** Client contract 1.60: the refused or narrowed delegations of a cloud answer (`meta.delegation_notices_v1`). */
  delegationNotices?: DelegationNotice[];
  /** ADR-0061 decision 5i: a Local work answer that ran commands outside the sandbox (`meta.local_work.ran_outside_sandbox`, #3060); absent otherwise. */
  ranOutsideSandbox?: true;
  /** The ADR-0061 amendment of 2026-11-26: a Local work answer that ran in Full auto (`meta.local_work.full_auto`, #3079); absent otherwise. */
  fullAuto?: true;
  /** Whether a Local work answer applied its folder's AGENTS.md (`meta.local_work.project_instructions`, #3130); absent otherwise. */
  projectInstructions?: ProjectInstructionsRecord;
  /** The run that wrote a failed answer with `failure` (`task_id`): how it reads its blocked notices again. */
  runId?: string;
  /** ADR-0058 E6.6: a failed answer whose code maps to a blocked notice kind; absent for any other answer. */
  failure?: StoredFailure;
  /**
   * What the answer's turn could not serve (`meta.skipped_capabilities`, #3592, #4044), raw;
   * `skippedForAnswer` reads it. Absent when the turn left nothing out.
   */
  skippedCapabilities?: unknown;
}

/** The failure of a stored answer that a control may have refused (`meta.error_code` in E6.1b's table). */
export interface StoredFailure {
  readonly code: string;
  /** The run cap a `CAP_REACHED` answer stopped at (`meta.cap`), when the server named it. */
  readonly cap?: string;
  /** The notice known without the route: the cap stop. The route's notice of its kind adds the reference. */
  readonly notice?: BlockedNotice;
}

/** One file of a message. */
export interface ChatAttachment {
  key: string;
  /** The file name shown (the stored name, `{conversation_uuid}/` dropped). */
  name: string;
  /** `/{bucket}/{conversation_uuid}/{name}`, as stored. */
  filepath: string;
  /** The last path segment: what downloadConversationAttachment takes. */
  storedName: string;
  /** The conversation uuid the file is stored under. */
  conversationUuid: string | null;
  kind: 'image' | 'document';
  /**
   * The image the model was given, as a `data:` URL (a thumbnail without a
   * download). Only small PNG/JPEG/GIF/WebP data URLs are kept.
   */
  inlineDataUrl: string | null;
}

/** The longest data URL kept for a thumbnail (it already lives in the encrypted store). */
export const MAX_INLINE_DATA_URL = 256 * 1024;
const DATA_URL_RE = /^data:image\/(png|jpeg|gif|webp);base64,[A-Za-z0-9+/=]+$/;
const UUID_RE = /^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$/;

/** An `attachment_message` item → what the thread shows, or null when it names no file. */
export function attachmentOf(item: Record<string, unknown>): ChatAttachment | null {
  const details = asRecord(item.item_details);
  const filepath = asString(details?.filepath);
  if (!details || !filepath) return null;
  const segments = filepath.split('/');
  const storedName = segments[segments.length - 1] ?? '';
  if (storedName === '' || storedName === '.' || storedName === '..') return null;
  const conversationUuid = segments.length >= 4 && UUID_RE.test(segments[segments.length - 2]) ? segments[segments.length - 2] : null;
  const named = asString(details.name);
  const name = (named ? named.slice(named.lastIndexOf('/') + 1) : storedName) || storedName;
  let inlineDataUrl: string | null = null;
  for (const chunk of Array.isArray(details.content) ? details.content : []) {
    const url = asString(asRecord(asRecord(chunk)?.image_url)?.url);
    if (url && url.length <= MAX_INLINE_DATA_URL && DATA_URL_RE.test(url)) {
      inlineDataUrl = url;
      break;
    }
  }
  const declared = asString(details.attachment_type);
  const kind = declared === 'image' || inlineDataUrl !== null || /\.(png|jpe?g|gif|webp|heic|heif)$/i.test(storedName) ? 'image' : 'document';
  return {
    key: String(asInt(item.id) ?? asInt(details.id) ?? filepath),
    name,
    filepath,
    storedName,
    conversationUuid,
    kind,
    inlineDataUrl,
  };
}

const asRecord = (v: unknown): Record<string, unknown> | null =>
  v !== null && typeof v === 'object' && !Array.isArray(v) ? (v as Record<string, unknown>) : null;
const asString = (v: unknown): string | null => (typeof v === 'string' ? v : null);
const asInt = (v: unknown): number | null => (typeof v === 'number' && Number.isSafeInteger(v) ? v : null);
/**
 * An id inside a participant's free-form `entity_meta` / `entity_settings`:
 * the server keeps what the create sent, and an agent's id from the agents
 * list arrives as a digit string ("2"), so both forms are read.
 */
const asId = (v: unknown): number | null => (typeof v === 'string' && /^\d{1,15}$/.test(v) ? asInt(Number(v)) : asInt(v));

export function participantName(participant: Participant | undefined): string | null {
  if (!participant) return null;
  // Client contract 1.38: a persona's display name wins over the agent's name.
  const persona = participant.persona?.display_name?.trim();
  if (persona) return persona;
  const meta = asRecord(participant.meta);
  // A user participant's display name is `meta.user_name`; every other kind's is `meta.name`.
  const userName = participant.entity_name === 'user' ? asString(meta?.user_name)?.trim() : null;
  if (userName) return userName;
  for (const source of [participant.meta, participant.entity_meta]) {
    const name = asString(asRecord(source)?.name);
    if (name) return name;
  }
  return null;
}

/** A user participant's USER id (`entity_meta.id`), never the participant row id. */
export function participantUserId(participant: Participant | undefined): number | null {
  if (participant?.entity_name !== 'user') return null;
  const id = asInt(asRecord(participant.entity_meta)?.id);
  return id !== null && id > 0 ? id : null;
}

/**
 * An agent participant's APPLICATION id (`entity_meta.id`), the id its memory is kept under
 * (ADR-0050 1b); null for every other kind and for a pipeline.
 */
export function participantAgentId(participant: Participant | undefined): number | null {
  if (participant?.entity_name !== 'application') return null;
  const id = asId(asRecord(participant.entity_meta)?.id);
  return id !== null && id > 0 ? id : null;
}

/**
 * An agent participant's logo path (`icon_meta.url`, copied onto the participant when the agent was
 * added): `entity_settings` first, then `meta`, the rule web and desktop use (#3135). Only a path on
 * the workspace origin (Main serves every agent icon itself); null for none or anything else.
 */
export function participantIconPath(participant: Participant | undefined): string | null {
  for (const holder of [participant?.entity_settings, participant?.meta]) {
    const url = asRecord(asRecord(holder)?.icon_meta)?.url;
    const path = typeof url === 'string' ? url.trim() : '';
    if (path.startsWith('/') && !path.startsWith('//') && !path.startsWith('/\\')) return path;
  }
  return null;
}

/** Who "me" is, for deciding which user messages are mine. */
export interface SelfContext {
  /** The signed-in user's USER id ("who am I"), when known. */
  selfUserId: number | null;
}

export function roleOf(participant: Participant | undefined): ChatRole {
  return participant?.entity_name === 'user' ? 'user' : 'assistant';
}

/** The text of one group: its text items in `order_index` order. */
export function groupText(group: Record<string, unknown>): { text: string; unsupported: boolean; attachments: ChatAttachment[] } {
  const items = Array.isArray(group.message_items) ? group.message_items : [];
  const ordered = items
    .map(asRecord)
    .filter((item): item is Record<string, unknown> => item !== null)
    .sort((a, b) => (asInt(a.order_index) ?? 0) - (asInt(b.order_index) ?? 0));
  const parts: string[] = [];
  const attachments: ChatAttachment[] = [];
  let unsupported = false;
  for (const item of ordered) {
    if (item.item_type === 'text_message') {
      const content = asString(asRecord(item.item_details)?.content);
      if (content) parts.push(content);
    } else if (item.item_type === 'attachment_message') {
      const attachment = attachmentOf(item);
      if (attachment) attachments.push(attachment);
      else unsupported = true;
    } else {
      unsupported = true;
    }
  }
  if (parts.length === 0 && ordered.every((item) => item.item_type !== 'text_message')) {
    const content = asString(group.content);
    if (content) parts.push(content);
  }
  return { text: parts.join('\n\n'), unsupported, attachments };
}

/**
 * Is a user message mine? By user id when "me" is known; else when the
 * conversation has only one person (it can only be me). In a shared
 * conversation with "me" still unknown (the "who am I" read has not answered
 * yet) the message is drawn on my side but named, so nobody else's words
 * read as mine.
 */
function authorship(author: Participant | undefined, people: number, self: SelfContext): { mine: boolean; named: boolean } {
  if (self.selfUserId !== null) {
    const mine = participantUserId(author) === self.selfUserId;
    return { mine, named: !mine };
  }
  if (people <= 1) return { mine: true, named: false };
  return { mine: true, named: true };
}

/** Message groups → chat messages, oldest first. */
/** The failure a group records: `meta` on the conversation read, `metadata` on the messages route. */
function groupError(group: Record<string, unknown>): string | null {
  const meta = asRecord(group.meta) ?? asRecord(group.metadata);
  if (meta?.is_error !== true) return null;
  const budget = budgetScopeOf(meta.error_code);
  if (budget !== null) return budgetRefusalText(budget);
  const reason = typeof meta.error === 'string' ? meta.error.trim() : '';
  return reason !== '' ? reason.slice(0, 500) : 'This answer failed.';
}

/** The failure fields of a stored answer that a control may have refused, and its run. */
function failureFields(role: ChatRole, group: Record<string, unknown>): Pick<ChatMessage, 'runId' | 'failure'> {
  if (role !== 'assistant') return {};
  const meta = asRecord(group.meta) ?? asRecord(group.metadata);
  const code = meta?.is_error === true ? asString(meta.error_code) : null;
  if (!code || kindOfFailureCode(code) === undefined) return {};
  const runId = asString(group.task_id);
  const run = runId ? { runId } : {};
  if (code !== CAP_REACHED_CODE) return { ...run, failure: { code } };
  const cap = asString(meta?.cap)?.trim();
  return { ...run, failure: { code, notice: capReachedNotice(), ...(cap ? { cap } : {}) } };
}

function subAgentsOf(role: ChatRole, group: Record<string, unknown>): Pick<ChatMessage, 'subAgents'> {
  if (role !== 'assistant') return {};
  const lanes = storedSubAgents(asRecord(group.meta) ?? asRecord(group.metadata), group.is_streaming === true);
  return lanes.length === 0 ? {} : { subAgents: lanes };
}

/** An answer's project instructions record (#3130), as a spreadable field; nothing for a question or without one. */
function projectInstructionsField(role: string, meta: unknown): { projectInstructions?: ProjectInstructionsRecord } {
  const record = role === 'assistant' ? projectInstructionsOf(meta) : null;
  return record === null ? {} : { projectInstructions: record };
}

function skippedOf(role: ChatRole, group: Record<string, unknown>): Pick<ChatMessage, 'skippedCapabilities'> {
  if (role !== 'assistant') return {};
  const raw = (asRecord(group.meta) ?? asRecord(group.metadata))?.skipped_capabilities;
  return raw === undefined || raw === null ? {} : { skippedCapabilities: raw };
}

function delegationNoticesOf(role: ChatRole, group: Record<string, unknown>): Pick<ChatMessage, 'delegationNotices'> {
  if (role !== 'assistant') return {};
  const notices = storedDelegationNotices(asRecord(group.meta) ?? asRecord(group.metadata));
  return notices.length === 0 ? {} : { delegationNotices: notices };
}

export function toChatMessages(
  detail: Pick<ConversationDetail, 'participants' | 'message_groups'> | undefined,
  self: SelfContext = { selfUserId: null },
): ChatMessage[] {
  if (!detail) return [];
  const participants = new Map<number, Participant>();
  for (const p of Array.isArray(detail.participants) ? detail.participants : []) {
    if (asInt(p?.id) !== null) participants.set(p.id, p);
  }
  const people = [...participants.values()].filter((p) => p.entity_name === 'user').length;
  const groups = Array.isArray(detail.message_groups) ? detail.message_groups : [];
  const messages: ChatMessage[] = [];
  for (const raw of groups) {
    const group = asRecord(raw);
    if (!group) continue;
    const groupId = asInt(group.id);
    const uuid = asString(group.uuid);
    if (groupId === null && !uuid) continue;
    const author = participants.get(asInt(group.author_participant_id) ?? -1);
    const { text, unsupported, attachments } = groupText(group);
    const role = roleOf(author);
    const who = role === 'user' ? authorship(author, people, self) : { mine: false, named: true };
    messages.push({
      key: uuid ?? `g${groupId}`,
      groupId,
      uuid,
      role,
      authorParticipantId: asInt(group.author_participant_id),
      mine: who.mine,
      author: who.named ? participantName(author) : null,
      text,
      createdAt: parseServerTime(group.created_at),
      isStreaming: group.is_streaming === true,
      hasUnsupportedItems: unsupported,
      attachments,
      error: groupError(group),
      replyToGroupId: asInt(group.reply_to_id),
      generation: asString((asRecord(group.meta) ?? asRecord(group.metadata))?.execution_generation),
      executedBy: asString((asRecord(group.meta) ?? asRecord(group.metadata))?.executed_by),
      messageClass: classifyMessage({
        authorKind: group.author_kind,
        fallbackRole: role,
        addressedTo: Array.isArray(group.addressed_to) ? group.addressed_to : null,
        visibility: group.visibility,
        cause: group.cause,
        kindOfParticipant: (id) => participantKindOf(participants.get(id)?.kind),
      }),
      authorRole: role === 'assistant' ? (author?.persona?.role?.trim() || null) : null,
      addressedTo: (Array.isArray(group.addressed_to) ? group.addressed_to : []).filter(
        (id): id is number => typeof id === 'number' && Number.isSafeInteger(id) && id > 0,
      ),
      ...subAgentsOf(role, group),
      ...delegationNoticesOf(role, group),
      ...skippedOf(role, group),
      ...failureFields(role, group),
      ...(role === 'assistant' && ranOutsideSandbox(asRecord(group.meta) ?? asRecord(group.metadata)) ? { ranOutsideSandbox: true } : {}),
      ...(role === 'assistant' && ranInFullAuto(asRecord(group.meta) ?? asRecord(group.metadata)) ? { fullAuto: true } : {}),
      ...projectInstructionsField(role, asRecord(group.meta) ?? asRecord(group.metadata)),
    });
  }
  // Oldest first; equal or missing times keep the server's id order.
  return messages
    .map((m, index) => ({ m, index }))
    .sort((a, b) => {
      const ta = a.m.createdAt ?? 0;
      const tb = b.m.createdAt ?? 0;
      if (ta !== tb) return ta - tb;
      return (a.m.groupId ?? a.index) - (b.m.groupId ?? b.index);
    })
    .map(({ m }) => m);
}

/**
 * The conversation's only `application` participant, or why there is none.
 * A multi-agent send is addressed by `chatTarget` (picked, then the agent
 * that last answered, then the first), not by this.
 */
export function agentParticipant(detail: Pick<ConversationDetail, 'participants'> | undefined):
  | { ok: true; participantId: number; name: string | null }
  | { ok: false; reason: 'none' | 'several' } {
  const agents = (Array.isArray(detail?.participants) ? detail.participants : []).filter(
    (p) => p?.entity_name === 'application' && asInt(p.id) !== null && p.id > 0,
  );
  if (agents.length === 0) return { ok: false, reason: 'none' };
  if (agents.length > 1) return { ok: false, reason: 'several' };
  return { ok: true, participantId: agents[0].id, name: participantName(agents[0]) };
}

/** An agent (or pipeline) participant a send can address. */
export interface AgentOption {
  participantId: number;
  name: string | null;
  /** The application id (`entity_meta.id`). */
  agentId: ObjectId | null;
  /** The application's project (`entity_meta.project_id`). */
  agentProjectId: ObjectId | null;
  /** The pinned version (`entity_settings.version_id`). */
  versionId: ObjectId | null;
}

const AGENT_KINDS = new Set(['application', 'pipeline']);

/** The conversation's agents and pipelines, in participant order. */
export function agentOptions(detail: Pick<ConversationDetail, 'participants'> | undefined): AgentOption[] {
  return (Array.isArray(detail?.participants) ? detail.participants : [])
    .filter((p) => p && AGENT_KINDS.has(p.entity_name) && asInt(p.id) !== null && p.id > 0)
    .map((p) => {
      const meta = asRecord(p.entity_meta);
      const agentId = asId(meta?.id);
      const agentProjectId = asId(meta?.project_id);
      const versionId = asId(asRecord(p.entity_settings)?.version_id);
      return {
        participantId: p.id,
        name: participantName(p),
        agentId: agentId !== null && agentId > 0 ? agentId : null,
        agentProjectId: agentProjectId !== null && agentProjectId > 0 ? agentProjectId : null,
        versionId: versionId !== null && versionId > 0 ? versionId : null,
      };
    });
}

/** What a mobile send addresses in a conversation. */
export type ChatTarget =
  | {
      ok: true;
      kind: 'agent';
      participantId: number;
      name: string | null;
      agent: AgentOption;
      /** Every agent the user may address instead (the "To:" chip, when more than one). */
      choices: AgentOption[];
      /**
       * Issue #1624: several agents and nothing decides who answers (no pick, no lead, no
       * answer yet). `agent` is then only a placeholder: the chip asks instead of sending to it.
       */
      needsChoice: boolean;
      /** The conversation's lead answers (floor `lead`, ADR-0050 7d) and nothing was picked. */
      viaLead: boolean;
    }
  | {
      ok: true;
      kind: 'model';
      /** The conversation's `dummy` (model) participant, or 0 when it has none. */
      participantId: number;
      name: string | null;
      /** The model saved on that participant; null means "the project's default". */
      model: { name: string; projectId: ObjectId | null } | null;
    }
  /**
   * none: nothing mobile can address; several: several models;
   * toolkit_agent: toolkits next to agents (the server refuses that turn).
   */
  | { ok: false; reason: 'none' | 'several' | 'toolkit_agent' };

function savedModel(participant: Participant | undefined): { name: string; projectId: ObjectId | null } | null {
  const llm = asRecord(asRecord(participant?.entity_settings)?.llm_settings);
  const name = asString(llm?.model_name)?.trim();
  if (!name) return null;
  const projectId = asInt(llm?.model_project_id);
  return { name, projectId: projectId !== null && projectId > 0 ? projectId : null };
}

/**
 * A toolkit that was deleted from the project after it joined (#4081). The
 * server marks it and answers without it, so it does not count here.
 */
function isDeletedToolkit(participant: Participant): boolean {
  return participant.entity_name === 'toolkit' && asRecord(participant.meta)?.toolkit_deleted === true;
}

/** The line that names the conversation's deleted toolkits; null when there is none. */
export function deletedToolkitsNotice(detail: Pick<ConversationDetail, 'participants'> | undefined): string | null {
  const names = (Array.isArray(detail?.participants) ? detail.participants : [])
    .filter((p) => p && isDeletedToolkit(p))
    .map((p) => participantName(p) ?? 'a toolkit without a name');
  return names.length === 0 ? null : `Deleted from the project: ${names.join(', ')}. Agents answer without the deleted toolkits.`;
}

/**
 * The conversation in the web app: `/app/{project}/chat/{conversation}`, by the
 * conversation's GUID, so it opens the right chat whatever project the web app
 * has selected (issue 4458).
 */
export function conversationWebUrl(origin: string, projectId: ObjectId | null, detail: Pick<ConversationDetail, 'id' | 'uuid'> | undefined): string | null {
  const conversation = detail?.uuid || detail?.id;
  if (!conversation) return null;
  const project = projectId === null ? '' : `/${projectId}`;
  return `${origin}/app${project}/chat/${encodeURIComponent(String(conversation))}`;
}

/**
 * Whether an agent may be added to the conversation from mobile. Not next to
 * toolkits: the server refuses a turn that mixes them, so adding one would
 * turn a working model chat into one that cannot be messaged.
 */
export function agentsCanJoin(detail: Pick<ConversationDetail, 'participants'> | undefined): boolean {
  if (!detail) return false;
  const participants = Array.isArray(detail.participants) ? detail.participants : [];
  return !participants.some((p) => p?.entity_name === 'toolkit' && !isDeletedToolkit(p));
}

export interface TargetChoice {
  /** The agent the user picked ("To:" chip or "#"), when still attached. */
  targetParticipantId?: number | null;
  /** The participant that wrote the newest answer. */
  lastAnsweredBy?: number | null;
  /** The conversation's lead (`floorOf(meta)`, 0 or absent: no lead). */
  leadParticipantId?: number | null;
}

/**
 * What a send addresses:
 * - agents (applications, pipelines): the one picked, else the conversation's
 *   lead (floor `lead`), else the one that answered last, else the first (with
 *   several agents that first one is not sent to: `needsChoice`, issue #1624); several are fine (the "To:" chip
 *   switches). Toolkits next to agents stay read-only (the server refuses).
 * - no agent: the conversation's model (a plain model chat, adhoc). Toolkit
 *   participants are fine there (they become the model's tools); more than
 *   one model, or a kind mobile does not know, is read-only.
 */
export function chatTarget(detail: Pick<ConversationDetail, 'participants'> | undefined, choice: TargetChoice = {}): ChatTarget {
  if (!detail) return { ok: false, reason: 'none' };
  const participants = (Array.isArray(detail.participants) ? detail.participants : []).filter((p) => p);
  const agents = agentOptions(detail);
  const toolkits = participants.filter((p) => p.entity_name === 'toolkit' && !isDeletedToolkit(p));
  if (agents.length > 0) {
    if (toolkits.length > 0) return { ok: false, reason: 'toolkit_agent' };
    const picked = agents.find((a) => a.participantId === choice.targetParticipantId);
    const lead = picked ? undefined : agents.find((a) => a.participantId === choice.leadParticipantId);
    const answered = picked || lead ? undefined : agents.find((a) => a.participantId === choice.lastAnsweredBy);
    const pick = picked ?? lead ?? answered ?? agents[0];
    return {
      ok: true,
      kind: 'agent',
      participantId: pick.participantId,
      name: pick.name,
      agent: pick,
      choices: agents,
      needsChoice: agents.length > 1 && !picked && !lead && !answered,
      viaLead: lead !== undefined,
    };
  }
  const others = participants.filter((p) => p.entity_name !== 'user' && p.entity_name !== 'toolkit');
  if (others.some((p) => p.entity_name !== 'dummy' || asInt(p.id) === null || p.id <= 0)) {
    return { ok: false, reason: 'none' };
  }
  if (others.length > 1) return { ok: false, reason: 'several' };
  const dummy = others[0];
  return {
    ok: true,
    kind: 'model',
    participantId: dummy?.id ?? 0,
    name: participantName(dummy),
    model: savedModel(dummy),
  };
}

/**
 * Did a regeneration replace this answer? The persisted group (same uuid)
 * must carry the regeneration's id as `meta.execution_generation`; the first
 * answer carries its question's id, and a server that only acknowledged the
 * call (an older stub answered `{ok: true}` and ran nothing) leaves it so.
 */
export function answerRegenerated(
  detail: Pick<ConversationDetail, 'message_groups'> | undefined,
  answerUuid: string,
  regenerationId: string,
): boolean {
  for (const raw of Array.isArray(detail?.message_groups) ? detail.message_groups : []) {
    const group = asRecord(raw);
    if (group?.uuid !== answerUuid) continue;
    const meta = asRecord(group.meta) ?? asRecord(group.metadata);
    return asString(meta?.execution_generation)?.toLowerCase() === regenerationId.toLowerCase();
  }
  return false;
}
