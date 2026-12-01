/**
 * Finish a critical action after the fresh sign-in it asked for (ADR-0059
 * R4.1, issue 2547). See `./criticalActionSignIn.ts` for the round trip.
 *
 * The person confirmed the action (and gave its reason) before the sign-in;
 * this dialog names the action and sends the same write once more on one
 * click. Cancel drops it: nothing was changed.
 *
 * The write is sent as a plain request, not a react-query mutation: the page
 * that first sent it already ran it through its read-only guard
 * (`useAdminWritable(...).guard`), and a mutation here would also be seen by
 * the mutation-cache watcher, whose refusal handling must never start a
 * second sign-in from the replay. The server decides the write either way.
 */
import { useQueryClient } from '@tanstack/react-query';
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';

import { eliteaFetch } from '@/shared/api/generated/mutator';
import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal';

import type { CriticalActionReplay } from './criticalActionSignIn';

export interface CriticalActionReplayDialogProps {
  readonly replay: CriticalActionReplay;
  readonly onDone: () => void;
}

export function CriticalActionReplayDialog({ replay, onDone }: CriticalActionReplayDialogProps): ReactNode {
  const queryClient = useQueryClient();
  const [state, setState] = useState<'idle' | 'pending' | 'failed'>('idle');
  const finish = async (): Promise<void> => {
    setState('pending');
    try {
      await eliteaFetch<unknown>(replay.request.url, {
        method: replay.request.method,
        ...(replay.request.headers === undefined ? {} : { headers: replay.request.headers }),
        ...(replay.request.body === undefined ? {} : { body: replay.request.body }),
      });
    } catch {
      // Handled (§3.6): the dialog says the action was not finished.
      setState('failed');
      return;
    }
    onDone();
    await queryClient.invalidateQueries();
  };
  return (
    <BaseModal
      open
      data-testid="admin-critical-replay-dialog"
      title={t('pages.admin.criticalReplay.title', 'Finish the action')}
      onClose={onDone}
      onConfirm={() => void finish()}
      actions={{
        confirmText: t('pages.admin.criticalReplay.confirm', 'Finish'),
        cancelText: t('pages.admin.criticalReplay.cancel', 'Discard'),
        alarm: true,
        confirming: state === 'pending',
      }}
      content={
        <Stack spacing={2}>
          <Typography variant="bodyMedium">
            {t(
              'pages.admin.criticalReplay.body',
              'You signed in again. Finish the critical action you confirmed before the sign-in, with the reason you gave:',
            )}
          </Typography>
          <Typography
            variant="bodyMedium"
            component="code"
            data-testid="admin-critical-replay-action"
            sx={{ wordBreak: 'break-word' }}
          >
            {replay.action}
          </Typography>
          {state === 'failed' ? (
            <Alert
              severity="error"
              data-testid="admin-critical-replay-error"
            >
              {t('pages.admin.criticalReplay.failed', 'The action was not finished. Discard it and try again from the page.')}
            </Alert>
          ) : null}
        </Stack>
      }
    />
  );
}
