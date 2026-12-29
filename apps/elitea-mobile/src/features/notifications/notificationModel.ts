import { isConversationRef } from '@/api/queries/conversation';
import { notificationTitle, type Notification } from '@/api/queries/notifications';
import { signalTypeName } from '@/features/notifications/signalNames';
import { parseSignalLink, type SignalLink } from '@/linking/securitySignalLink';
import type { IconName } from '@/ui/icons';

/**
 * What a notification row shows and where a tap takes it.
 *
 * `chat_user_mentioned` (client contract 1.1) carries `meta.conversation_id`
 * (the conversation UUID), `meta.message_id` (the mentioning question_id)
 * and `meta.sender {id, name}`. A row a pre-Go deployment wrote has a
 * NUMERIC conversation id and `initiator_name` instead of `sender`;
 * getConversation (the thread route) resolves either id form.
 */

export const MENTION_EVENT = 'chat_user_mentioned';

/**
 * `chat_user_added` (issue 3706): another user added the recipient to a conversation. meta:
 * `conversation_id` (UUID), `conversation_name`, `project_id`, `project_name`, `actor {id, name}`,
 * `initiator_name` and `message`. A tap opens the conversation, as for a mention.
 */
export const CHAT_ADDED_EVENT = 'chat_user_added';

/**
 * `user_was_added_to_some_project_as_teammate` (issue 3707): another user added the recipient to a
 * project. meta: `project_id`, `project_name`, `actor {id, name}`, `initiator_name` and `message`.
 * The row is text: the phone opens no other project from the inbox.
 */
export const PROJECT_ADDED_EVENT = 'user_was_added_to_some_project_as_teammate';

/**
 * `security_signal` (ADR-0058 E5.6b): one signal, or the hour's "more signals" notice. The meta
 * holds ids, enumerations, a server-written sentence that names nobody, and a relative link that
 * names the scope the recipient may read (`src/linking/securitySignalLink.ts`). A row whose link
 * names a signal and a scope opens the read-only signal screen (E5.16); any other is text.
 */
export const SECURITY_SIGNAL_EVENT = 'security_signal';

/**
 * `run_finished` (client contract 1.32): a run the person may have left has ended. meta holds ids
 * and the outcome only: `outcome`, `conversation_uuid`, `origin`. A tap opens the conversation.
 */
export const RUN_FINISHED_EVENT = 'run_finished';

/** `agent_heartbeat`: a proactive agent wrote to its owner. meta: `conversation_id`, `agent_name`, `text`. */
export const AGENT_NOTE_EVENT = 'agent_heartbeat';

/** `agent_approval_required`: an unattended run waits for its owner's answer in the conversation. */
export const APPROVAL_EVENT = 'agent_approval_required';

/** Where a tap on a row goes: a conversation, or a security signal. */
export type NotificationTarget = { kind: 'conversation'; ref: string } | { kind: 'signal'; link: SignalLink };

export interface NotificationView {
  title: string;
  /** A second line the server sent (`meta.message`), one line and bounded; null when none. */
  detail: string | null;
  /** The type's symbol (never the only signal: the title names the type too). */
  icon: IconName;
  /** The thread to open on tap (`/c/<id>`), when the row names one. */
  conversationRef: string | null;
  /** What a tap opens, or null when the row leads nowhere (a tap then only marks it as read). */
  target: NotificationTarget | null;
}

export const asRecord = (v: unknown): Record<string, unknown> | null =>
  v !== null && typeof v === 'object' && !Array.isArray(v) ? (v as Record<string, unknown>) : null;

function cleanName(value: unknown): string | null {
  if (typeof value !== 'string') return null;
  // One line, bounded: a display name, not a paragraph.
  const name = value.replace(/\s+/g, ' ').trim();
  return name === '' ? null : name.slice(0, 80);
}

/** The conversation a mention row points at, as a route reference (the conversation GUID). */
export function mentionConversationRef(meta: unknown): string | null {
  const raw = asRecord(meta)?.conversation_id;
  return isConversationRef(raw) ? raw.toLowerCase() : null;
}

/**
 * A server-sent line for display: one line, at most 160 characters, or null. A `[text]()` link
 * span (the web renders it as a link) reads as its text.
 */
function cleanDetail(value: unknown): string | null {
  if (typeof value !== 'string') return null;
  const text = value.replace(/\[([^\]]+)\]\([^)]*\)/g, '$1').replace(/\s+/g, ' ').trim();
  return text === '' ? null : text.length > 160 ? `${text.slice(0, 159)}…` : text;
}

/** The conversation any row names: `conversation_id`, or `conversation_uuid` (runs). */
function namedConversation(meta: Record<string, unknown> | null): string | null {
  return mentionConversationRef(meta) ?? (isConversationRef(meta?.conversation_uuid) ? meta.conversation_uuid.toLowerCase() : null);
}

const RUN_OUTCOMES: Readonly<Record<string, { title: string; detail: string; icon: IconName }>> = {
  completed: { title: 'Run finished', detail: 'The answer is in the chat.', icon: 'checkCircle' },
  failed: { title: 'Run failed', detail: 'Open the chat to see why.', icon: 'error' },
  waiting: { title: 'A run needs you', detail: 'It waits for your answer in the chat.', icon: 'warning' },
  limit_reached: { title: 'Run stopped at a limit', detail: 'Open the chat to continue it.', icon: 'warning' },
};

/** A row about an agent or a run: its words, and the conversation it names. */
function describeOther(eventType: string, meta: Record<string, unknown> | null, icon: IconName): NotificationView {
  const conversationRef = namedConversation(meta);
  const target: NotificationTarget | null = conversationRef === null ? null : { kind: 'conversation', ref: conversationRef };
  const message = cleanDetail(meta?.message);
  if (eventType === RUN_FINISHED_EVENT) {
    const outcome = typeof meta?.outcome === 'string' && Object.hasOwn(RUN_OUTCOMES, meta.outcome) ? RUN_OUTCOMES[meta.outcome] : undefined;
    return { title: outcome?.title ?? 'Run finished', detail: message ?? (target === null ? null : (outcome?.detail ?? null)), icon: outcome?.icon ?? icon, conversationRef, target };
  }
  if (eventType === AGENT_NOTE_EVENT) {
    const agent = cleanName(meta?.agent_name);
    return { title: agent ? `${agent} left you a note` : 'An agent left you a note', detail: cleanDetail(meta?.text) ?? message, icon: 'newChat', conversationRef, target };
  }
  if (eventType === APPROVAL_EVENT) {
    return { title: 'An agent waits for your approval', detail: message, icon: 'warning', conversationRef, target };
  }
  return { title: notificationTitle(eventType), detail: message, icon, conversationRef, target };
}

/** The symbol of an event type: a mention, an approval or a rejection, someone added, else the bell. */
export function notificationIcon(eventType: string): IconName {
  if (eventType === MENTION_EVENT) return 'mention';
  if (eventType === SECURITY_SIGNAL_EVENT) return 'warning';
  if (/approved|finished|completed|succeeded/.test(eventType)) return 'checkCircle';
  if (/rejected|failed|error/.test(eventType)) return 'error';
  if (/added|invite|teammate/.test(eventType)) return 'personAdd';
  return 'bell';
}

/** The title of a security signal row: its severity, or the hour's "more signals" notice. */
export function securitySignalTitle(meta: Record<string, unknown> | null): string {
  if (meta?.kind === 'more_signals') return 'More security signals';
  switch (meta?.severity) {
    case 'critical':
      return 'Critical security signal';
    case 'high':
      return 'High security signal';
    case 'medium':
      return 'Medium security signal';
    case 'low':
      return 'Low security signal';
    default:
      return 'Security signal';
  }
}

/** The severity, and the server's sentence when it says more than the raw type name. */
function signalDetail(meta: Record<string, unknown> | null): string {
  const message = cleanDetail(meta?.message);
  const type = meta?.signal_type;
  const repeats = message === null || (typeof type === 'string' && message.includes(type));
  return repeats ? securitySignalTitle(meta) : `${securitySignalTitle(meta)}. ${message}`;
}

function describeSecuritySignal(meta: Record<string, unknown> | null, icon: IconName): NotificationView {
  // The list link ("more signals") has no screen on the phone: that row is text.
  const link = meta?.kind === 'more_signals' ? null : parseSignalLink(meta?.link);
  return {
    // What happened, in words; the server's sentence repeats the raw type name.
    title: meta?.kind === 'more_signals' ? securitySignalTitle(meta) : signalTypeName(meta?.signal_type),
    detail: meta?.kind === 'more_signals' ? cleanDetail(meta?.message) : signalDetail(meta),
    icon,
    conversationRef: null,
    target: link === null ? null : { kind: 'signal', link },
  };
}

/** Who added the recipient: `actor.name`, else the older `initiator_name`. */
function actorName(meta: Record<string, unknown> | null): string | null {
  return cleanName(asRecord(meta?.actor)?.name) ?? cleanName(meta?.initiator_name);
}

function describeChatAdded(meta: Record<string, unknown> | null, icon: IconName): NotificationView {
  const actor = actorName(meta);
  const conversationRef = mentionConversationRef(meta);
  return {
    title: actor ? `${actor} added you to a conversation` : 'You were added to a conversation',
    detail: cleanDetail(meta?.message) ?? cleanDetail(meta?.conversation_name),
    icon,
    conversationRef,
    target: conversationRef === null ? null : { kind: 'conversation', ref: conversationRef },
  };
}

function describeProjectAdded(meta: Record<string, unknown> | null, icon: IconName): NotificationView {
  const project = cleanName(meta?.project_name);
  return {
    title: 'You were added to a project',
    detail: cleanDetail(meta?.message) ?? (project ? `You have been added to ${project} project.` : null),
    icon,
    conversationRef: null,
    target: null,
  };
}

export function describeNotification(notification: Pick<Notification, 'event_type' | 'meta'>): NotificationView {
  const meta = asRecord(notification.meta);
  const icon = notificationIcon(notification.event_type);
  if (notification.event_type === SECURITY_SIGNAL_EVENT) return describeSecuritySignal(meta, icon);
  if (notification.event_type === CHAT_ADDED_EVENT) return describeChatAdded(meta, icon);
  if (notification.event_type === PROJECT_ADDED_EVENT) return describeProjectAdded(meta, icon);
  if (notification.event_type !== MENTION_EVENT) return describeOther(notification.event_type, meta, icon);
  const sender = cleanName(asRecord(meta?.sender)?.name) ?? cleanName(meta?.initiator_name);
  const conversationRef = mentionConversationRef(meta);
  return {
    title: sender ? `${sender} mentioned you` : 'You were mentioned',
    detail: cleanDetail(meta?.message),
    icon,
    conversationRef,
    target: conversationRef === null ? null : { kind: 'conversation', ref: conversationRef },
  };
}

/** A row's spoken label (docs/screens.md §7): "{title}, {detail}, {time}, unread". */
export function notificationLabel(view: Pick<NotificationView, 'title' | 'detail'>, age: string, unread: boolean, count = 1): string {
  return [view.title, count > 1 ? `${count} times` : null, view.detail, age, unread ? 'unread' : null].filter(Boolean).join(', ');
}

/** The inbox's type filter: everything, or one `event_type`. */
export type NotificationFilter = 'all' | string;

export interface FilterOption {
  value: NotificationFilter;
  label: string;
  count: number;
}

/** At most this many type chips; rarer types are still shown under "All". */
export const MAX_FILTER_TYPES = 6;

/** A chip label for an `event_type` (plural for mentions: "Mentions"). */
export function filterLabel(eventType: string): string {
  if (eventType === SECURITY_SIGNAL_EVENT) return 'Security signals';
  if (eventType === CHAT_ADDED_EVENT) return 'Added to chats';
  if (eventType === PROJECT_ADDED_EVENT) return 'Added to projects';
  if (eventType === RUN_FINISHED_EVENT) return 'Runs';
  if (eventType === AGENT_NOTE_EVENT) return 'Agent notes';
  if (eventType === APPROVAL_EVENT) return 'Approvals';
  return eventType === MENTION_EVENT ? 'Mentions' : notificationTitle(eventType);
}

/**
 * The chips for the rows on screen: "All" first, then each event type that
 * occurs, most frequent first (ties by first appearance). No chips when
 * there is only one type (a filter would change nothing).
 */
export function filterOptions(rows: readonly Pick<Notification, 'event_type'>[]): FilterOption[] {
  const counts = new Map<string, number>();
  for (const row of rows) {
    if (typeof row.event_type === 'string' && row.event_type !== '') counts.set(row.event_type, (counts.get(row.event_type) ?? 0) + 1);
  }
  if (counts.size < 2) return [];
  const types = [...counts.entries()].sort((a, b) => b[1] - a[1]).slice(0, MAX_FILTER_TYPES);
  return [{ value: 'all', label: 'All', count: rows.length }, ...types.map(([type, count]) => ({ value: type, label: filterLabel(type), count }))];
}

export function applyFilter<T extends Pick<Notification, 'event_type'>>(rows: readonly T[], filter: NotificationFilter): T[] {
  return filter === 'all' ? [...rows] : rows.filter((row) => row.event_type === filter);
}
