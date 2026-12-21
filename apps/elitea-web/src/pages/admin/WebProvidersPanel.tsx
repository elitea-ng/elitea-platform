/**
 * Admin › Models and spend › Providers and models › Search and web providers
 * (#4199).
 *
 * One row per web search provider: whether agents may use it (the Web Search
 * policy's `enabled_providers`), whether the platform holds a key for it, and
 * the actions on that key. A key set here is the shared one in the public
 * project, which every project without its own key for the provider uses; a
 * project's own key still wins, and is set in the project's credentials.
 *
 * "Enabled" and "has a key" are two facts on purpose. A provider enabled with
 * no key resolves for nobody, and nothing else on the console says so, so the
 * row says it. The default search provider offers only providers that are both.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import LinearProgress from '@mui/material/LinearProgress';
import MenuItem from '@mui/material/MenuItem';
import Paper from '@mui/material/Paper';
import Table from '@mui/material/Table';
import TableBody from '@mui/material/TableBody';
import TableCell from '@mui/material/TableCell';
import TableContainer from '@mui/material/TableContainer';
import TableHead from '@mui/material/TableHead';
import TableRow from '@mui/material/TableRow';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { WebProviderKeyDialog } from './WebProviderKeyDialog';
import { WebProviderRow, type WebProviderRowActions } from './WebProviderRow';
import { configFailureReason } from './api/adminConfigurationApi';
import { useAdminWebProviders, type WebProvider } from './api/adminWebProvidersApi';
import { useWebProviderKeyActions } from './useWebProviderKeyActions';
import { useWebSearchPolicy } from './useWebSearchPolicy';
import { WebProvidersAlerts } from './WebProvidersAlerts';

const NO_ITEMS: readonly WebProvider[] = [];

/** The providers the default search provider can be: enabled, with a platform key, and able to be a default. */
function defaultCandidates(items: readonly WebProvider[], enabled: readonly string[]): readonly WebProvider[] {
  return items.filter(
    (provider) => provider.key_set && !provider.keyless && !provider.per_project_only && enabled.includes(provider.provider_id),
  );
}

function DefaultProviderSelect({
  candidates,
  value,
  disabled,
  onChange,
}: {
  readonly candidates: readonly WebProvider[];
  readonly value: string;
  readonly disabled: boolean;
  readonly onChange: (providerId: string) => void;
}): ReactNode {
  // A stored default that is no longer a candidate is shown as "none": the
  // freeze ignores it, so the control must not claim it is in force.
  const shown = candidates.some((provider) => provider.provider_id === value) ? value : '';
  return (
    <TextField
      select
      size="small"
      label={t('pages.admin.webProviders.default.label', 'Default search provider')}
      value={shown}
      disabled={disabled}
      onChange={(event) => onChange(event.target.value)}
      sx={{ maxWidth: '20rem' }}
      slotProps={{ htmlInput: { 'data-testid': 'web-provider-default' } }}
      helperText={t(
        'pages.admin.webProviders.default.help',
        'Used when neither the call nor the toolkit names a provider. Only enabled providers with a platform key are offered.',
      )}
    >
      <MenuItem value="">{t('pages.admin.webProviders.default.none', 'None')}</MenuItem>
      {candidates.map((provider) => (
        <MenuItem key={provider.provider_id} value={provider.provider_id}>
          {provider.label}
        </MenuItem>
      ))}
    </TextField>
  );
}

export function WebProvidersPanel(): ReactNode {
  const { data, isPending, error } = useAdminWebProviders();
  const policy = useWebSearchPolicy();
  const keys = useWebProviderKeyActions();

  const items = data?.items ?? NO_ITEMS;
  const actions: WebProviderRowActions = {
    onToggle: (provider, on) => policy.setEnabled(provider.provider_id, on),
    onSetKey: keys.openKeyDialog,
    onRemoveKey: keys.askRemove,
    onTest: keys.runTest,
  };

  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2 }} data-testid="web-providers-panel">
      <Typography variant="bodySmall" sx={{ color: 'role.textMuted' }}>
        {t(
          'pages.admin.webProviders.intro',
          'A key set here is shared by every project that has no key of its own for the provider. A project’s own key is set in its credentials and wins over this one. Switching a provider on lets agents use it; a provider with no key serves only the projects that have their own.',
        )}
      </Typography>

      <WebProvidersAlerts loadError={error} removeError={keys.removeKeyError} policy={policy} />

      {isPending ? <LinearProgress /> : null}

      <TableContainer component={Paper} variant="outlined">
        <Table size="small">
          <TableHead>
            <TableRow>
              <TableCell>{t('pages.admin.webProviders.col.provider', 'Provider')}</TableCell>
              <TableCell>{t('pages.admin.webProviders.col.enabled', 'Enabled')}</TableCell>
              <TableCell>{t('pages.admin.webProviders.col.key', 'Platform key')}</TableCell>
              <TableCell>{t('pages.admin.webProviders.col.actions', 'Key actions')}</TableCell>
              <TableCell>{t('pages.admin.webProviders.col.price', 'Price')}</TableCell>
            </TableRow>
          </TableHead>
          <TableBody>
            {items.map((provider) => (
              <WebProviderRow
                key={provider.type}
                provider={provider}
                enabled={policy.enabled.includes(provider.provider_id)}
                canToggle={policy.writable && !policy.saving}
                canWriteKeys={keys.canWriteKeys}
                testing={keys.testingType === provider.type}
                testResult={keys.results[provider.type]}
                actions={actions}
              />
            ))}
          </TableBody>
        </Table>
      </TableContainer>

      <DefaultProviderSelect
        candidates={defaultCandidates(items, policy.enabled)}
        value={policy.defaultProvider}
        disabled={!policy.writable || policy.saving}
        onChange={policy.setDefault}
      />

      <WebProviderKeyDialog
        provider={keys.editing}
        serverError={keys.setKeyError == null ? undefined : (configFailureReason(keys.setKeyError) ?? t('pages.admin.webProviders.writeError', 'Failed to change the key.'))}
        onClose={keys.closeKeyDialog}
        onSubmit={keys.submitKey}
      />
      {keys.dialog}
    </Box>
  );
}
