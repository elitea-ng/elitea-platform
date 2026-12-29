/** A refused call, said in a sentence with the reference the support desk looks up. */
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Typography from '@mui/material/Typography';

import { supportRefOf } from '@/shared/api/supportRef';
import { t } from '@/shared/i18n';

import { faultText } from '../model/faults';

export interface FaultNoticeProps {
  readonly error: unknown;
  /** What is said when the server gave no sentence of its own. */
  readonly fallback: string;
  readonly 'data-testid'?: string | undefined;
}

export function FaultNotice({ error, fallback, 'data-testid': testId = 'backup-fault' }: FaultNoticeProps): ReactNode {
  const reference = supportRefOf(error);
  return (
    <Alert severity="error" role="alert" data-testid={testId}>
      {faultText(error, fallback)}
      {reference === undefined ? null : (
        <Typography variant="bodySmall" component="div" data-testid={`${testId}-ref`}>
          {t('projectBackup.fault.reference', 'Reference for support: {{ref}}', { ref: reference })}
        </Typography>
      )}
    </Alert>
  );
}
