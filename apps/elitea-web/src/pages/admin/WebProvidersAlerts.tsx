/**
 * The alerts of the "Search and web providers" panel (#4199): what failed to
 * load, what failed to change, and why the Enabled switches may be read only.
 * Their own file so the panel stays its state.
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';

import { t } from '@/shared/i18n';

import { configFailureReason } from './api/adminConfigurationApi';
import type { WebSearchPolicy } from './useWebSearchPolicy';

export interface WebProvidersAlertsProps {
  readonly loadError: unknown;
  readonly removeError: unknown;
  readonly policy: Pick<WebSearchPolicy, 'saveError' | 'loading' | 'writable' | 'visible'>;
}

function PolicyAccessNote({ policy }: Pick<WebProvidersAlertsProps, 'policy'>): ReactNode {
  if (policy.loading || policy.writable) return null;
  return (
    <Alert severity="info" data-testid="web-providers-policy-read-only">
      {policy.visible
        ? t(
            'pages.admin.webProviders.policyReadOnly',
            'Your roles can see the Web Search policy but not change it, so the switches are read only.',
          )
        : t(
            'pages.admin.webProviders.policyHidden',
            'Your roles do not open the Web Search policy, so which providers are enabled is not shown.',
          )}
    </Alert>
  );
}

export function WebProvidersAlerts({ loadError, removeError, policy }: WebProvidersAlertsProps): ReactNode {
  return (
    <>
      {loadError == null ? null : (
        <Alert severity="warning" data-testid="web-providers-load-error">
          {configFailureReason(loadError) ?? t('pages.admin.webProviders.loadError', 'Failed to load the web providers.')}
        </Alert>
      )}
      {removeError == null ? null : (
        <Alert severity="error" data-testid="web-providers-remove-error">
          {configFailureReason(removeError) ?? t('pages.admin.webProviders.removeError', 'Failed to remove the key.')}
        </Alert>
      )}
      {policy.saveError === undefined ? null : (
        <Alert severity="error" data-testid="web-providers-policy-error">
          {policy.saveError}
        </Alert>
      )}
      <PolicyAccessNote policy={policy} />
    </>
  );
}
