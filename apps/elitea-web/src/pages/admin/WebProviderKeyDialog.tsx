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
import Button from '@mui/material/Button';
import Dialog from '@mui/material/Dialog';
import DialogActions from '@mui/material/DialogActions';
import DialogContent from '@mui/material/DialogContent';
import DialogTitle from '@mui/material/DialogTitle';
import TextField from '@mui/material/TextField';

import { t } from '@/shared/i18n';

import type { WebProvider } from './api/adminWebProvidersApi';

export interface WebProviderKeyDialogProps {
  /** The provider whose key is entered, or undefined while the dialog is closed. */
  readonly provider: WebProvider | undefined;
  readonly serverError: string | undefined;
  readonly onClose: () => void;
  readonly onSubmit: (apiKey: string) => void;
}

function KeyForm({ provider, serverError, onClose, onSubmit }: WebProviderKeyDialogProps & { readonly provider: WebProvider }): ReactNode {
  const [key, setKey] = useState('');
  const trimmed = key.trim();
  return (
    <>
      <DialogTitle>
        {provider.key_set
          ? t('pages.admin.webProviders.key.replaceTitle', 'Replace the {{name}} key', { name: provider.label })
          : t('pages.admin.webProviders.key.setTitle', 'Set the {{name}} key', { name: provider.label })}
      </DialogTitle>
      <DialogContent sx={{ display: 'flex', flexDirection: 'column', gap: 2, paddingTop: 1 }}>
        {serverError === undefined ? null : (
          <Alert severity="error" data-testid="web-provider-key-error">
            {serverError}
          </Alert>
        )}
        <TextField
          label={t('pages.admin.webProviders.key.field', 'API key')}
          type="password"
          value={key}
          onChange={(event) => setKey(event.target.value)}
          size="small"
          autoComplete="off"
          slotProps={{ htmlInput: { 'data-testid': 'web-provider-key-input' } }}
          helperText={t(
            'pages.admin.webProviders.key.help',
            'It is sealed in the platform vault and cannot be read back. Leave the dialog to keep the current key.',
          )}
        />
      </DialogContent>
      <DialogActions>
        <Button onClick={onClose}>{t('pages.admin.webProviders.key.cancel', 'Cancel')}</Button>
        <Button
          variant="contained"
          disabled={trimmed === ''}
          data-testid="web-provider-key-save"
          onClick={() => onSubmit(trimmed)}
        >
          {t('pages.admin.webProviders.key.continue', 'Continue')}
        </Button>
      </DialogActions>
    </>
  );
}

export function WebProviderKeyDialog(props: WebProviderKeyDialogProps): ReactNode {
  const { provider, onClose } = props;
  return (
    <Dialog open={provider !== undefined} onClose={onClose} fullWidth maxWidth="xs">
      {/* Mounted per open, so a key typed for one provider is gone when the next opens. */}
      {provider === undefined ? null : <KeyForm {...props} provider={provider} />}
    </Dialog>
  );
}
