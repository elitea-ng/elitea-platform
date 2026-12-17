/**
 * The "deleted" confirmation of a toolkit or MCP (issue 3958). The detail page
 * is gone once its subject is deleted, so the page goes back to the list and
 * hands the message over in the history entry's state; the list shows it. A
 * reload or another way into the list carries no message.
 */
import { useState } from 'react';

import { useRouterState } from '@tanstack/react-router';

import { t } from '@/shared/i18n';

const NOTICE_KEY = 'toolkitDeletedNotice';

/** The history state the list reads the message from. */
export function deletedNoticeState(name: string | undefined, isMCP: boolean): Record<string, unknown> {
  const label = name ?? '';
  const message = isMCP
    ? t('pages.toolkits.deletedNoticeMcp', 'The MCP "{{name}}" has been deleted.', { name: label })
    : t('pages.toolkits.deletedNoticeToolkit', 'The toolkit "{{name}}" has been deleted.', { name: label });
  return { [NOTICE_KEY]: message };
}

function noticeOf(state: unknown): string | undefined {
  if (typeof state !== 'object' || state === null) return undefined;
  const value: unknown = (state as Record<string, unknown>)[NOTICE_KEY];
  return typeof value === 'string' ? value : undefined;
}

/** The message the list was opened with, until the person closes it or it times out. */
export function useDeletedNotice(): { readonly message: string | undefined; readonly onClose: () => void } {
  const state = useRouterState({ select: (router) => router.location.state });
  const message = noticeOf(state);
  // The entry the person closed the message on: the same entry does not show it again.
  const [closedOn, setClosedOn] = useState<unknown>(undefined);
  return {
    message: closedOn === state ? undefined : message,
    onClose: () => setClosedOn(state),
  };
}
