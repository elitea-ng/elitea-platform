import type { NormalizedNotification } from '../api/normalize';

/** Equal events on one row: the rows that say the same thing, newest first. */
export interface NotificationGroup {
  readonly key: string;
  /** The newest row; the row's text and target come from it. */
  readonly latest: NormalizedNotification;
  readonly rows: readonly NormalizedNotification[];
  readonly ids: readonly string[];
  readonly count: number;
  readonly isSeen: boolean;
}

type MetaKey = keyof NonNullable<NormalizedNotification['meta']>;

const DEFAULT_KEYS: readonly MetaKey[] = [
  'message',
  'toolkitId',
  'indexName',
  'bucketName',
  'conversationId',
  'conversationUuid',
  'sourceApplicationId',
  'tokenName',
  'promptId',
];

/** What makes two rows "the same event", by type: the same subject, never the same row id. */
const KEYS_BY_TYPE: Readonly<Record<string, readonly MetaKey[]>> = {
  security_signal: ['kind', 'signalType', 'severity', 'linkScope', 'subject'],
  run_finished: ['outcome', 'conversationUuid', 'threadId'],
  chat_user_mentioned: ['conversationId', 'senderName', 'initiatorName'],
  chat_user_added: ['conversationId', 'senderName', 'initiatorName'],
};

function parts(n: NormalizedNotification): readonly string[] {
  const type = String(n.eventType);
  const keys = KEYS_BY_TYPE[type] ?? DEFAULT_KEYS;
  const values = keys.map((key) => n.meta?.[key]);
  return [type, n.projectId, n.meta?.projectId, ...values].map((part) => (typeof part === 'string' ? part : ''));
}

function parsedTime(value: string): number {
  const time = Date.parse(value.includes('T') ? value : value.replace(' ', 'T'));
  return Number.isNaN(time) ? 0 : time;
}

/**
 * Collapses equal events into one group each: same type, same subject and
 * the same read state (a read group never hides a new unread one). Groups
 * are ordered by their newest row; `rows` inside a group are newest first.
 */
export function groupNotifications(rows: readonly NormalizedNotification[]): NotificationGroup[] {
  const byKey = new Map<string, NormalizedNotification[]>();
  for (const row of rows) {
    const key = [...parts(row), row.isSeen ? 'read' : 'unread'].join('\u0001');
    const list = byKey.get(key);
    if (list === undefined) byKey.set(key, [row]);
    else list.push(row);
  }
  const groups: NotificationGroup[] = [];
  for (const [key, list] of byKey) {
    const sorted = [...list].sort((a, b) => parsedTime(b.createdAt) - parsedTime(a.createdAt));
    const latest = sorted[0];
    if (latest === undefined) continue;
    groups.push({ key, latest, rows: sorted, ids: sorted.map((row) => row.id), count: sorted.length, isSeen: latest.isSeen });
  }
  return groups.sort((a, b) => parsedTime(b.latest.createdAt) - parsedTime(a.latest.createdAt));
}
