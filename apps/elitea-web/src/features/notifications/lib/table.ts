import { parseObjectId, type NotificationId } from '@elitea/client-core/ids';

/**
 * The `?notification=<id>` a push opens the page with, as an id, or
 * undefined for anything that is not one.
 */
export function parseHighlightedNotificationId(raw: unknown): NotificationId | undefined {
  return parseObjectId(raw) ?? undefined;
}
