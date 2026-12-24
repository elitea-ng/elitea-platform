/**
 * The "First steps" of Home (issue 4616): the five things a new installation
 * needs, each a page of the console. The web has no reliable "done" signal for
 * all five, so none is invented: the list shows until the person hides it, and
 * the choice is remembered in this browser, for the person who made it. A
 * step shows only to a caller who can change its page: the item at `write`.
 * Finished steps are not detected, so a long-set-up installation still shows
 * the list until it is hidden.
 */
import { t } from '@/shared/i18n';
import { createStorage } from '@/shared/lib/storage';

import type { ConsoleItemLevel } from './adminConsoleAreas';
import { ADMIN_ITEM } from './adminItemIds';
import { adminUiUserId } from './adminUiConfig';

/** Kept per person: a second administrator on the same browser still sees the list. */
function hiddenKey(): string {
  return `admin.home.firstSteps.hidden.${adminUiUserId() ?? 'anonymous'}`;
}

export interface FirstStep {
  readonly id: string;
  /** The item whose page the step opens: the step shows only when the document gives it at `write`. */
  readonly itemId: string;
  readonly path: string;
  readonly label: string;
}

function allFirstSteps(): readonly FirstStep[] {
  return [
    { id: 'email', itemId: ADMIN_ITEM.email, path: '/email', label: t('pages.admin.home.firstSteps.email', 'Set up e-mail') },
    {
      id: 'provider',
      itemId: ADMIN_ITEM.providersModels,
      path: '/models/providers',
      label: t('pages.admin.home.firstSteps.provider', 'Add a model provider'),
    },
    { id: 'budget', itemId: ADMIN_ITEM.budgetsAlerts, path: '/budgets', label: t('pages.admin.home.firstSteps.budget', 'Set a budget') },
    { id: 'user', itemId: ADMIN_ITEM.users, path: '/users', label: t('pages.admin.home.firstSteps.user', 'Invite a user') },
    { id: 'branding', itemId: ADMIN_ITEM.branding, path: '/branding', label: t('pages.admin.home.firstSteps.branding', 'Set branding') },
  ];
}

/** The steps whose page the caller can change, in order. */
export function firstStepsFor(itemLevel: ConsoleItemLevel): readonly FirstStep[] {
  return allFirstSteps().filter((step) => itemLevel(step.itemId) === 'write');
}

export function firstStepsHidden(): boolean {
  return createStorage('local').get(hiddenKey()) === '1';
}

export function hideFirstSteps(): void {
  createStorage('local').set(hiddenKey(), '1');
}
