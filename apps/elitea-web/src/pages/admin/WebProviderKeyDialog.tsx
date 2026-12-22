/**
 * Set or replace the platform key of one web search provider (#4199).
 *
 * The field is empty every time and the key is never read back: the server
 * answers whether a key is set, not what it is. The key is sent once, and the
 * dangerous-action dialog that follows collects the reason.
 */
import type { ReactNode } from 'react';
import { useState } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import TextField from '@mui/material/TextField';

import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal';

import type { WebProvider } from './api/adminWebProvidersApi';

export interface WebProviderKeyDialogProps {
  /** The provider whose key is entered, or undefined while the dialog is closed. */
  readonly provider: WebProvider | undefined;
  readonly serverError: string | undefined;
  readonly onClose: () => void;
  readonly onSubmit: (apiKey: string) => void;
}

function KeyField({ serverError, value, onChange }: { readonly serverError: string | undefined; readonly value: string; readonly onChange: (next: string) => void }): ReactNode {
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 2, width: '100%', paddingTop: 1 }}>
      {serverError === undefined ? null : (
        <Alert severity="error" data-testid="web-provider-key-error">
          {serverError}
        </Alert>
      )}
      <TextField
        label={t('pages.admin.webProviders.key.field', 'API key')}
        type="password"
        value={value}
        onChange={(event) => onChange(event.target.value)}
        size="small"
        autoComplete="off"
        slotProps={{ htmlInput: { 'data-testid': 'web-provider-key-input' } }}
        helperText={t(
          'pages.admin.webProviders.key.help',
          'It is sealed in the platform vault and cannot be read back. Leave the dialog to keep the current key.',
        )}
      />
    </Box>
  );
}

function KeyForm({ provider, serverError, onClose, onSubmit }: WebProviderKeyDialogProps & { readonly provider: WebProvider }): ReactNode {
  const [key, setKey] = useState('');
  const trimmed = key.trim();
  return (
    <BaseModal
      open
      variant="simple"
      data-testid="web-provider-key-dialog"
      title={
        provider.key_set
          ? t('pages.admin.webProviders.key.replaceTitle', 'Replace the {{name}} key', { name: provider.label })
          : t('pages.admin.webProviders.key.setTitle', 'Set the {{name}} key', { name: provider.label })
      }
      onClose={onClose}
      onConfirm={() => onSubmit(trimmed)}
      content={<KeyField serverError={serverError} value={key} onChange={setKey} />}
      actions={{
        confirmText: t('pages.admin.webProviders.key.continue', 'Continue'),
        cancelText: t('pages.admin.webProviders.key.cancel', 'Cancel'),
        confirmDisabled: trimmed === '',
      }}
    />
  );
}

export function WebProviderKeyDialog(props: WebProviderKeyDialogProps): ReactNode {
  const { provider } = props;
  // Mounted per open, so a key typed for one provider is gone when the next opens.
  return provider === undefined ? null : <KeyForm {...props} provider={provider} />;
}
