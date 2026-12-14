/**
 * The bell row of a `chat_user_mentioned` notification (issue 3705). The
 * server writes ids and the sender only, no `meta.message` (client contract
 * 1.1, repos/chat_mention_notification.go), so the row used to fall back to
 * the event type's name: "Chat user mentioned", with no sender and no link.
 * The text is built here from `meta.sender` (or a pre-Go row's
 * `initiator_name`), and the link opens the conversation at the mentioning
 * message, as the mobile app does (`notificationModel.describeNotification`).
 * The chat's name is not in the row and is not fetched.
 */
import type { FullNotificationMeta } from '../api/normalize';

interface MentionTarget {
  readonly projectId: string;
  readonly conversationId: string;
  readonly messageId: string | undefined;
}

/** The sender's name for display: one line, at most 80 characters, or `undefined`. */
export function mentionSender(meta: FullNotificationMeta | undefined): string | undefined {
  for (const value of [meta?.senderName, meta?.initiatorName]) {
    if (typeof value !== 'string') continue;
    const name = value.replace(/\s+/g, ' ').trim();
    // By code point, so an emoji at the limit is not cut in half.
    if (name !== '') return Array.from(name).slice(0, 80).join('');
  }
  return undefined;
}

function present(value: unknown): string | undefined {
  if (typeof value === 'number' && Number.isSafeInteger(value) && value > 0) return String(value);
  return typeof value === 'string' && value.trim() !== '' ? value.trim() : undefined;
}

/** Where the row opens: the conversation (uuid or a pre-Go numeric id) in the mention's project, or `null`. */
export function mentionTarget(meta: FullNotificationMeta | undefined, rowProjectId: string | undefined): MentionTarget | null {
  const conversationId = present(meta?.conversationId);
  const projectId = present(meta?.projectId) ?? present(rowProjectId);
  if (conversationId === undefined || projectId === undefined) return null;
  return { projectId, conversationId, messageId: present(meta?.messageId) };
}
