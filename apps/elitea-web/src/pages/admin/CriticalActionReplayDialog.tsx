/**
 * Finish a critical action after the fresh sign-in it asked for (ADR-0059
 * R4.1, issue 2547). See `./criticalActionSignIn.ts` for the round trip.
 *
 * The person confirmed the action (and gave its reason) before the sign-in;
 * this dialog names the action and sends the same write once more on one
 * click. Cancel drops it: nothing was changed.
 *
 * The write is sent as a plain request marked `replay`, not a react-query
 * mutation: the page that first sent it already ran it through its read-only
 * guard (`useAdminWritable(...).guard`), and the replay's own refusal must
 * never start a second sign-in (`onRefusedWrite` skips a replay). The server
 * decides the write either way.
 *
 * A route that is never replayed (`REPEAT_ONLY_ACTIONS` of
 * `./criticalActionSignIn`) gets a notice instead: repeat the action on the
 * page, which shows its own answer (a one-time secret).
 */
import { useQueryClient } from '@tanstack/react-query';
import { useState, type ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Stack from '@mui/material/Stack';
import Typography from '@mui/material/Typography';

import { eliteaFetch, type ReplayableRequest } from '@/shared/api/generated/mutator';
import { t } from '@/shared/i18n';
import { BaseModal } from '@/shared/ui/BaseModal';

import type { CriticalActionReplay } from './criticalActionSignIn';

export interface CriticalActionReplayDialogProps {
  readonly replay: CriticalActionReplay;
  readonly onDone: () => void;
}

/** The kept write sent again, as a replay: its own refusal starts no second sign-in. */
function sendAgain(request: ReplayableRequest): Promise<unknown> {
  return eliteaFetch<unknown>(
    request.url,
    {
      method: request.method,
      ...(request.headers === undefined ? {} : { headers: request.headers }),
      ...(request.body === undefined ? {} : { body: request.body }),
    },
    { replay: true },
  );
}

function ActionName({ action }: { readonly action: string }): ReactNode {
  return (
    <Typography
      variant="bodyMedium"
      component="code"
      data-testid="admin-critical-replay-action"
      sx={{ wordBreak: 'break-word' }}
    >
      {action}
    </Typography>
  );
}

/**
 * A route that is never replayed (its body holds a credential, or its answer
 * shows a secret once): the person repeats the action on the page.
 */
function RepeatOnPage({ action, onDone }: { readonly action: string; readonly onDone: () => void }): ReactNode {
  return (
    <BaseModal
      open
      data-testid="admin-critical-replay-dialog"
      title={t('pages.admin.criticalReplay.repeatTitle', 'Repeat the action')}
      onClose={onDone}
      onConfirm={onDone}
      actions={{ confirmText: t('pages.admin.criticalReplay.repeatConfirm', 'OK') }}
      content={
        <Stack spacing={2}>
          <Typography variant="bodyMedium">
            {t(
              'pages.admin.criticalReplay.repeatBody',
              'You signed in again. This action was not sent, and it is not kept while you sign in, because it carries a secret. Do it again on this page:',
            )}
          </Typography>
          <ActionName action={action} />
        </Stack>
      }
    />
  );
}

function FinishAction({
  action,
  request,
  onDone,
}: {
  readonly action: string;
  readonly request: ReplayableRequest;
  readonly onDone: () => void;
}): ReactNode {
  const queryClient = useQueryClient();
  const [state, setState] = useState<'idle' | 'pending' | 'failed'>('idle');
  const finish = async (): Promise<void> => {
    setState('pending');
    try {
      await sendAgain(request);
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
          <ActionName action={action} />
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

export function CriticalActionReplayDialog({ replay, onDone }: CriticalActionReplayDialogProps): ReactNode {
  if (replay.request === undefined) {
    return (
      <RepeatOnPage
        action={replay.action}
        onDone={onDone}
      />
    );
  }
  return (
    <FinishAction
      action={replay.action}
      request={replay.request}
      onDone={onDone}
    />
  );
}
