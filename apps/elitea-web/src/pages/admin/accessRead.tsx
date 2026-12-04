/**
 * The failure states the Access tabs share (R3.9b, R3.9c; issues 2615 and
 * 2616): a 403 is the server saying the caller's roles do not include the
 * read, which is not a failure; anything else is a failed read, shown as
 * one, never as an empty list.
 */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import LinearProgress from '@mui/material/LinearProgress';

import { EliteaApiError } from '@/shared/api/generated/mutator';
import { t } from '@/shared/i18n';

export function isRefusal(error: unknown): boolean {
  return error instanceof EliteaApiError && error.failure.kind === 'http' && error.failure.status === 403;
}

export interface AccessReadStateProps {
  /** The test id stem of the tab: `admin-access-<tab>-refused`, `-error`. */
  readonly tab: string;
  readonly pending: boolean;
  readonly error: unknown;
}

/** The pending, refused or failed state of a read; `null` once it has data. */
export function AccessReadState({ tab, pending, error }: AccessReadStateProps): ReactNode {
  if (pending) return <LinearProgress />;
  if (isRefusal(error)) {
    return (
      <Alert severity="info" data-testid={`admin-access-${tab}-refused`}>
        {t('pages.admin.access.tabRefused', 'Your roles do not include reading this.')}
      </Alert>
    );
  }
  return (
    <Alert severity="warning" data-testid={`admin-access-${tab}-error`}>
      {t('pages.admin.access.tabError', 'This could not be read. Try again later.')}
    </Alert>
  );
}
