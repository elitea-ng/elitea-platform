/**
 * Leaving a form with edits that were not saved asks first (issue 4788): a
 * link to another page, the browser's back button and closing the tab. The
 * answer "stay" keeps the draft where it is. Drawn once per form; it renders
 * nothing.
 */
import type { ReactNode } from 'react';

import { useBlocker, useRouter } from '@tanstack/react-router';

import { t } from '@/shared/i18n';

function Blocker({ dirty }: { readonly dirty: boolean }): null {
  useBlocker({
    shouldBlockFn: () =>
      !window.confirm(
        t('pages.admin.configuration.unsaved', 'You have changes that are not saved. Leave this page and lose them?'),
      ),
    disabled: !dirty,
    enableBeforeUnload: dirty,
  });
  return null;
}

export function UnsavedChangesGuard({ dirty }: { readonly dirty: boolean }): ReactNode {
  // A form drawn outside a router (a unit test, a story) has nothing to block.
  const router = useRouter({ warn: false }) as unknown;
  return router === null || router === undefined ? null : <Blocker dirty={dirty} />;
}
