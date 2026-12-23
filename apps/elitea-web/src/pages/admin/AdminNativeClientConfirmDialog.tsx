/**
 * The confirmation of disabling or removing a native client. Both sign out every
 * device of the client, so the text names how many there are.
 */
import Button from '@mui/material/Button';
import Dialog from '@mui/material/Dialog';
import DialogActions from '@mui/material/DialogActions';
import DialogContent from '@mui/material/DialogContent';
import DialogTitle from '@mui/material/DialogTitle';
import Typography from '@mui/material/Typography';

import type { NativeClient } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';

import { clientName } from './adminNativeClientForm';

/** A pending destructive action, waiting on its confirmation. */
export type PendingClientAction = { readonly kind: 'disable' | 'remove'; readonly client: NativeClient };

function confirmBody(action: PendingClientAction): string {
  const name = clientName(action.client);
  const count = action.client.active_devices;
  if (action.kind === 'disable') {
    return t(
      'pages.admin.nativeClients.disable.body',
      'Disabling “{{name}}” signs out all {{count}} of its signed-in devices now; each is wiped the next time it contacts the server. Enabling it again does not restore them.',
      { name, count },
    );
  }
  return action.client.overridden_file
    ? t(
        'pages.admin.nativeClients.remove.bodyOverride',
        'Removing “{{name}}” signs out all {{count}} of its signed-in devices. The entry for this ID in the NATIVE_CLIENTS_PATH file applies again afterwards.',
        { name, count },
      )
    : t(
        'pages.admin.nativeClients.remove.body',
        'Removing “{{name}}” signs out all {{count}} of its signed-in devices, and the app can no longer sign anyone in.',
        { name, count },
      );
}

export function AdminNativeClientConfirmDialog({
  action,
  busy,
  onCancel,
  onConfirm,
}: {
  readonly action: PendingClientAction | undefined;
  readonly busy: boolean;
  readonly onCancel: () => void;
  readonly onConfirm: () => void;
}) {
  const isDisable = action?.kind === 'disable';
  return (
    <Dialog open={action !== undefined} onClose={onCancel} maxWidth="xs" fullWidth data-testid="native-client-confirm-dialog">
      <DialogTitle>
        {isDisable
          ? t('pages.admin.nativeClients.disable.title', 'Disable native client')
          : t('pages.admin.nativeClients.remove.title', 'Remove native client')}
      </DialogTitle>
      <DialogContent>
        <Typography variant="bodyMedium">{action === undefined ? '' : confirmBody(action)}</Typography>
      </DialogContent>
      <DialogActions>
        <Button onClick={onCancel} disabled={busy} sx={{ textTransform: 'none' }}>
          {t('pages.admin.nativeClients.confirm.cancel', 'Cancel')}
        </Button>
        <Button
          variant="elitea"
          color="alarm"
          onClick={onConfirm}
          disabled={busy}
          sx={{ textTransform: 'none' }}
          data-testid="native-client-confirm"
        >
          {isDisable
            ? t('pages.admin.nativeClients.disable.confirm', 'Disable')
            : t('pages.admin.nativeClients.remove.confirm', 'Remove')}
        </Button>
      </DialogActions>
    </Dialog>
  );
}
