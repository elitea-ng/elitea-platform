/**
 * The columns of the "Search and web providers" table (#4199): a provider's
 * enable switch, its key status and the actions on the key.
 *
 * Pure in its inputs: the panel owns what is pending and what failed.
 */
import type { ReactNode } from 'react';

import { Link } from '@tanstack/react-router';

import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Chip from '@mui/material/Chip';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseSwitch } from '@/shared/ui/BaseSwitch';
import type { GridTableColumn } from '@/shared/ui/grid-table';
import { StatusChip } from '@/shared/ui/status-chip';

import type { WebProvider, WebProviderTestResult } from './api/adminWebProvidersApi';

export interface WebProviderRowActions {
  readonly onToggle: (provider: WebProvider, on: boolean) => void;
  readonly onSetKey: (provider: WebProvider) => void;
  readonly onRemoveKey: (provider: WebProvider) => void;
  readonly onTest: (provider: WebProvider) => void;
}

export interface WebProviderRowProps {
  readonly provider: WebProvider;
  readonly enabled: boolean;
  /** Whether the Enabled switch can be used (the Web Search section is writable). */
  readonly canToggle: boolean;
  /** Whether the key actions can be used (the console item is writable). */
  readonly canWriteKeys: boolean;
  readonly testing: boolean;
  readonly testResult: WebProviderTestResult | undefined;
  readonly actions: WebProviderRowActions;
}

function keySetLabel(provider: WebProvider): string {
  if (!provider.sealed) return t('pages.admin.webProviders.status.unsealed', 'Key set, not sealed');
  if (!provider.status_ok) return t('pages.admin.webProviders.status.notAdmitted', 'Key set, not admitted');
  return t('pages.admin.webProviders.status.set', 'Key set');
}

function KeyStatus({ provider, enabled }: { readonly provider: WebProvider; readonly enabled: boolean }): ReactNode {
  if (provider.keyless) {
    return <Chip size="small" label={t('pages.admin.webProviders.status.keyless', 'No key needed')} />;
  }
  if (provider.per_project_only) {
    return (
      <Chip
        size="small"
        label={t('pages.admin.webProviders.status.perProject', 'Per-project key only')}
        data-testid="web-provider-per-project"
      />
    );
  }
  if (!provider.key_set) {
    return (
      <StatusChip
        variant="chip"
        tone={enabled ? 'warning' : 'neutral'}
        label={t('pages.admin.webProviders.status.noKey', 'No key')}
        data-testid={`web-provider-status-${provider.type}`}
      />
    );
  }
  return (
    <StatusChip
      variant="chip"
      tone={provider.sealed && provider.status_ok ? 'success' : 'warning'}
      label={keySetLabel(provider)}
      data-testid={`web-provider-status-${provider.type}`}
    />
  );
}

function KeyActions({ provider, canWriteKeys, testing, actions }: Pick<WebProviderRowProps, 'provider' | 'canWriteKeys' | 'testing' | 'actions'>): ReactNode {
  if (provider.keyless || provider.per_project_only) return null;
  return (
    <Box sx={{ display: 'flex', gap: 1, flexWrap: 'wrap' }}>
      <Button
        size="small"
        variant="elitea"
        color="primary"
        disabled={!canWriteKeys}
        data-testid={`web-provider-set-${provider.type}`}
        onClick={() => actions.onSetKey(provider)}
      >
        {provider.key_set
          ? t('pages.admin.webProviders.action.replace', 'Replace key')
          : t('pages.admin.webProviders.action.set', 'Set key')}
      </Button>
      {provider.key_set ? (
        <>
          <Button
            size="small"
            disabled={!canWriteKeys || testing}
            data-testid={`web-provider-test-${provider.type}`}
            onClick={() => actions.onTest(provider)}
          >
            {t('pages.admin.webProviders.action.test', 'Test connection')}
          </Button>
          <Button
            size="small"
            color="error"
            disabled={!canWriteKeys}
            data-testid={`web-provider-remove-${provider.type}`}
            onClick={() => actions.onRemoveKey(provider)}
          >
            {t('pages.admin.webProviders.action.remove', 'Remove key')}
          </Button>
        </>
      ) : null}
    </Box>
  );
}

function ProviderCell({ provider }: { readonly provider: WebProvider }): ReactNode {
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', minWidth: 0 }}>
      <Typography variant="bodyMedium">{provider.label}</Typography>
      {provider.per_project_only ? (
        <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
          {t(
            'pages.admin.webProviders.perProjectHelp',
            'Its terms allow one account per project, so each project sets its own key in its credentials. The project must also be granted the host intelligence toolkit type.',
          )}
        </Typography>
      ) : null}
    </Box>
  );
}

function StatusCell({ provider, enabled, testResult }: Pick<WebProviderRowProps, 'provider' | 'enabled' | 'testResult'>): ReactNode {
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', minWidth: 0, gap: 0.5 }}>
      <KeyStatus provider={provider} enabled={enabled} />
      {testResult === undefined ? null : (
        <Typography
          variant="bodySmall"
          aria-live="polite"
          sx={{ display: 'block', color: testResult.success ? 'role.textMuted' : 'role.danger' }}
          data-testid={`web-provider-test-result-${provider.type}`}
        >
          {testResult.message}
        </Typography>
      )}
    </Box>
  );
}

/** What the columns need besides the row itself; the panel builds it per render. */
export interface WebProviderColumnsContext {
  readonly isEnabled: (provider: WebProvider) => boolean;
  /** Whether the Enabled switch can be used (the Web Search section is writable). */
  readonly canToggle: boolean;
  /** Whether the key actions can be used (the console item is writable). */
  readonly canWriteKeys: boolean;
  readonly isTesting: (provider: WebProvider) => boolean;
  readonly testResultOf: (provider: WebProvider) => WebProviderTestResult | undefined;
  readonly actions: WebProviderRowActions;
}

export function webProviderColumns(context: WebProviderColumnsContext): readonly GridTableColumn<WebProvider>[] {
  const { isEnabled, canToggle, canWriteKeys, isTesting, testResultOf, actions } = context;
  return [
    {
      field: 'provider',
      label: t('pages.admin.webProviders.col.provider', 'Provider'),
      width: '2fr',
      render: (provider) => <ProviderCell provider={provider} />,
    },
    {
      field: 'enabled',
      label: t('pages.admin.webProviders.col.enabled', 'Enabled'),
      width: '6rem',
      render: (provider) => (
        <BaseSwitch
          checked={isEnabled(provider)}
          disabled={!canToggle}
          aria-label={t('pages.admin.webProviders.enabledLabel', 'Enable {{name}}', { name: provider.label })}
          onChange={(event) => actions.onToggle(provider, event.target.checked)}
        />
      ),
    },
    {
      field: 'key',
      label: t('pages.admin.webProviders.col.key', 'Platform key'),
      width: '1.5fr',
      render: (provider) => <StatusCell provider={provider} enabled={isEnabled(provider)} testResult={testResultOf(provider)} />,
    },
    {
      field: 'actions',
      label: t('pages.admin.webProviders.col.actions', 'Key actions'),
      width: '2.5fr',
      render: (provider) => (
        <KeyActions provider={provider} canWriteKeys={canWriteKeys} testing={isTesting(provider)} actions={actions} />
      ),
    },
    {
      field: 'price',
      label: t('pages.admin.webProviders.col.price', 'Price'),
      width: '8rem',
      render: (provider) =>
        provider.per_project_only ? null : (
          <Button size="small" component={Link} to="/models/tool-prices" data-testid={`web-provider-prices-${provider.type}`}>
            {t('pages.admin.webProviders.prices', 'Tool prices')}
          </Button>
        ),
    },
  ];
}
