/**
 * Leaving a form with edits that were not saved asks first (issue 4788): a
 * link to another page, the browser's back button and closing the tab. The
 * answer "stay" keeps the draft where it is. Drawn once per form; it renders
 * nothing.
 */
import type { ReactNode } from 'react';

import { useEffect, useRef } from 'react';

import { useBlocker, useRouter } from '@tanstack/react-router';

import { t } from '@/shared/i18n';

/** The question every place that would drop edits asks. */
export const UNSAVED_QUESTION = (): string =>
  t('pages.admin.configuration.unsaved', 'You have changes that are not saved. Leave this page and lose them?');

/**
 * The forms with edits, oldest first. Two changed sections on one page ask once:
 * only the oldest asks, the others let the answer stand.
 */
const changedForms = new Set<symbol>();

let confirmedAt = 0;

/** True just after a person agreed to lose edits, so a jump that follows does not ask the same question again. */
export function justAgreedToLeave(): boolean {
  return Date.now() - confirmedAt < 1500;
}

function Blocker({ dirty }: { readonly dirty: boolean }): null {
  const me = useRef(Symbol('form')).current;
  useEffect(() => {
    if (!dirty) return undefined;
    changedForms.add(me);
    return () => {
      changedForms.delete(me);
    };
  }, [dirty, me]);
  useBlocker({
    shouldBlockFn: () => {
      if (changedForms.values().next().value !== me) return false;
      const stay = !window.confirm(UNSAVED_QUESTION());
      if (!stay) confirmedAt = Date.now();
      return stay;
    },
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
