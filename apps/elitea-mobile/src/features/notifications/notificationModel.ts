import { isConversationRef } from '@/api/queries/conversation';
import { notificationTitle, type Notification } from '@/api/queries/notifications';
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
 * `security_signal` (ADR-0058 E5.6b): one signal, or the hour's "more signals" notice. The meta
 * holds ids, enumerations, a server-written sentence that names nobody, and a relative link that
 * names the scope the recipient may read (`src/linking/securitySignalLink.ts`). A row whose link
 * names a signal and a scope opens the read-only signal screen (E5.16); any other is text.
 */
export const SECURITY_SIGNAL_EVENT = 'security_signal';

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
  /** What a tap opens, or null when the row is text. */
  target: NotificationTarget | null;
}

const asRecord = (v: unknown): Record<string, unknown> | null =>
  v !== null && typeof v === 'object' && !Array.isArray(v) ? (v as Record<string, unknown>) : null;

function cleanName(value: unknown): string | null {
  if (typeof value !== 'string') return null;
  // One line, bounded: a display name, not a paragraph.
  const name = value.replace(/\s+/g, ' ').trim();
  return name === '' ? null : name.slice(0, 80);
}

/** The conversation a mention row points at, as a route reference (uuid or numeric id). */
export function mentionConversationRef(meta: unknown): string | null {
  const raw = asRecord(meta)?.conversation_id;
  const ref = typeof raw === 'number' && Number.isSafeInteger(raw) && raw > 0 ? String(raw) : raw;
  return isConversationRef(ref) ? ref.toLowerCase() : null;
}

/** A server-sent line for display: one line, at most 160 characters, or null. */
function cleanDetail(value: unknown): string | null {
  if (typeof value !== 'string') return null;
  const text = value.replace(/\s+/g, ' ').trim();
  return text === '' ? null : text.length > 160 ? `${text.slice(0, 159)}…` : text;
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

function describeSecuritySignal(meta: Record<string, unknown> | null, icon: IconName): NotificationView {
  // The list link ("more signals") has no screen on the phone: that row is text.
  const link = meta?.kind === 'more_signals' ? null : parseSignalLink(meta?.link);
  return {
    title: securitySignalTitle(meta),
    detail: cleanDetail(meta?.message) ?? cleanDetail(meta?.signal_type),
    icon,
    conversationRef: null,
    target: link === null ? null : { kind: 'signal', link },
  };
}

export function describeNotification(notification: Pick<Notification, 'event_type' | 'meta'>): NotificationView {
  const meta = asRecord(notification.meta);
  const icon = notificationIcon(notification.event_type);
  if (notification.event_type === SECURITY_SIGNAL_EVENT) return describeSecuritySignal(meta, icon);
  if (notification.event_type !== MENTION_EVENT) {
    return { title: notificationTitle(notification.event_type), detail: cleanDetail(meta?.message), icon, conversationRef: null, target: null };
  }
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
export function notificationLabel(view: Pick<NotificationView, 'title' | 'detail'>, age: string, unread: boolean): string {
  return [view.title, view.detail, age, unread ? 'unread' : null].filter(Boolean).join(', ');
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
