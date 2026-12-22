/**
 * What the dangerous-action dialog says for a platform web search provider key
 * (ADR-0059 decision 6; #4199). The key decides which vendor account every
 * project's search traffic goes to, so setting, replacing or withdrawing it
 * reaches all of them and carries a reason.
 */
import { t } from '@/shared/i18n';

import { WEB_PROVIDER_DELETE_ACTION, WEB_PROVIDER_SET_ACTION } from './api/adminWebProvidersApi';
import type { AdminDangerousRequest } from './useAdminDangerousConfirm';

type WebProviderRequest = Omit<AdminDangerousRequest, 'run'>;

/** The copy and action key of setting or replacing the key of `label`. */
export function webProviderSetRequest(label: string, replacing: boolean): WebProviderRequest {
  return {
    action: WEB_PROVIDER_SET_ACTION,
    title: replacing
      ? t('pages.admin.webProviders.confirm.replaceTitle', 'Replace the platform key')
      : t('pages.admin.webProviders.confirm.setTitle', 'Set the platform key'),
    change: t(
      'pages.admin.webProviders.confirm.setBody',
      'Every project without its own {{name}} key uses this one: its searches go to this account on the next request.',
      { name: label },
    ),
    reach: { count: undefined, unit: 'projects' },
    target: label,
    confirmLabel: t('pages.admin.webProviders.key.save', 'Save key'),
  };
}

/** The copy and action key of withdrawing the key of `label`. */
export function webProviderDeleteRequest(label: string): WebProviderRequest {
  return {
    action: WEB_PROVIDER_DELETE_ACTION,
    title: t('pages.admin.webProviders.confirm.deleteTitle', 'Remove the platform key'),
    change: t(
      'pages.admin.webProviders.confirm.deleteBody',
      'Projects without their own {{name}} key stop being able to use it. A project’s own key is not touched.',
      { name: label },
    ),
    reach: { count: undefined, unit: 'projects' },
    target: label,
    confirmLabel: t('pages.admin.webProviders.key.remove', 'Remove key'),
  };
}
