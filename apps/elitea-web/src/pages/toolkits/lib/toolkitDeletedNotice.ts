/**
 * The "deleted" confirmation of a toolkit or MCP (issue 3958). The detail page
 * is gone once its subject is deleted, so the page goes back to the list and
 * leaves the message here; the next list to mount takes it, once. It lives in
 * memory, not in the history entry: a reload, or Back to the list later,
 * shows nothing again.
 */
import { useCallback, useEffect, useState } from 'react';

import { t } from '@/shared/i18n';

let pending: string | undefined;

/** Leaves the "deleted" message for the list the page is about to open. */
export function announceToolkitDeleted(name: string | undefined, isMCP: boolean): void {
  const label = name ?? '';
  pending = isMCP
    ? t('pages.toolkits.deletedNoticeMcp', 'The MCP "{{name}}" has been deleted.', { name: label })
    : t('pages.toolkits.deletedNoticeToolkit', 'The toolkit "{{name}}" has been deleted.', { name: label });
}

/** The message left for this list, taken once on mount, until the person closes it or it times out. */
export function useDeletedNotice(): { readonly message: string | undefined; readonly onClose: () => void } {
  const [message, setMessage] = useState<string | undefined>(() => pending);
  useEffect(() => {
    pending = undefined;
  }, []);
  const onClose = useCallback(() => setMessage(undefined), []);
  return { message, onClose };
}
