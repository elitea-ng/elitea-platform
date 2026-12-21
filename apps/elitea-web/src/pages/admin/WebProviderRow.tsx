/**
 * One provider of the "Search and web providers" table (#4199): its enable
 * switch, its key status and the actions on the key.
 *
 * Pure in its props: the panel owns what is pending and what failed.
 */
import type { ReactNode } from 'react';

import { Link } from '@tanstack/react-router';

import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Chip from '@mui/material/Chip';
import TableCell from '@mui/material/TableCell';
import TableRow from '@mui/material/TableRow';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseSwitch } from '@/shared/ui/BaseSwitch';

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
      <Chip
        size="small"
        color={enabled ? 'warning' : 'default'}
        label={t('pages.admin.webProviders.status.noKey', 'No key')}
        data-testid={`web-provider-status-${provider.type}`}
      />
    );
  }
  return (
    <Chip
      size="small"
      color={provider.sealed && provider.status_ok ? 'success' : 'warning'}
      label={
        provider.sealed
          ? t('pages.admin.webProviders.status.set', 'Key set')
          : t('pages.admin.webProviders.status.unsealed', 'Key set, not sealed')
      }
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

export function WebProviderRow({ provider, enabled, canToggle, canWriteKeys, testing, testResult, actions }: WebProviderRowProps): ReactNode {
  return (
    <TableRow data-testid={`web-provider-row-${provider.type}`}>
      <TableCell>
        <Typography variant="bodyMedium">{provider.label}</Typography>
        {provider.per_project_only ? (
          <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
            {t(
              'pages.admin.webProviders.perProjectHelp',
              'Its terms allow one account per project, so each project sets its own key in its credentials. The project must also be granted the host intelligence toolkit type.',
            )}
          </Typography>
        ) : null}
      </TableCell>
      <TableCell>
        <BaseSwitch
          checked={enabled}
          disabled={!canToggle}
          aria-label={t('pages.admin.webProviders.enabledLabel', 'Enable {{name}}', { name: provider.label })}
          onChange={(event) => actions.onToggle(provider, event.target.checked)}
        />
      </TableCell>
      <TableCell>
        <KeyStatus provider={provider} enabled={enabled} />
        {testResult === undefined ? null : (
          <Typography
            variant="bodySmall"
            aria-live="polite"
            sx={{ display: 'block', color: testResult.success ? 'role.textMuted' : 'error.main' }}
            data-testid={`web-provider-test-result-${provider.type}`}
          >
            {testResult.message}
          </Typography>
        )}
      </TableCell>
      <TableCell>
        <KeyActions provider={provider} canWriteKeys={canWriteKeys} testing={testing} actions={actions} />
      </TableCell>
      <TableCell>
        {provider.per_project_only ? null : (
          <Button size="small" component={Link} to="/models/tool-prices" data-testid={`web-provider-prices-${provider.type}`}>
            {t('pages.admin.webProviders.prices', 'Tool prices')}
          </Button>
        )}
      </TableCell>
    </TableRow>
  );
}
