import { useMemo } from 'react';
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Snackbar from '@mui/material/Snackbar';
import Typography from '@mui/material/Typography';

import { recentSupportRef } from '@/shared/api/supportRef';
import { t } from '@/shared/i18n';
import { handleCopy } from '@/shared/lib/clipboard';

interface ErrorToastProps {
  /** The message to show; `undefined` hides the toast. */
  readonly message: string | undefined;
  readonly onClose: () => void;
  readonly autoHideDuration?: number;
  readonly testId?: string;
}

/**
 * The error toast of a page (this app has no global toast host): the message,
 * and the support reference of the request that failed with it, with a Copy
 * action (ADR-0058 E8.13a, issue 2449).
 *
 * The callers hand over a message string, not the failure, so the reference
 * is the last failed request's, taken when the message appears and only when
 * that request failed moments ago (`recentSupportRef`). A message with no
 * recent failed request behind it shows no reference.
 */
export function ErrorToast({ message, onClose, autoHideDuration = 6000, testId }: ErrorToastProps): ReactNode {
  const supportRef = useMemo(() => (message === undefined ? undefined : recentSupportRef()), [message]);
  return (
    <Snackbar
      open={message !== undefined}
      autoHideDuration={autoHideDuration}
      onClose={onClose}
      anchorOrigin={{ vertical: 'bottom', horizontal: 'left' }}
    >
      <Alert
        severity="error"
        variant="filled"
        onClose={onClose}
        data-testid={testId}
      >
        {message ?? ''}
        {supportRef !== undefined && (
          <Box
            data-testid="error-toast-support-ref"
            sx={{ display: 'flex', alignItems: 'center', gap: 1, mt: 0.5 }}
          >
            <Typography variant="bodySmall">
              {t('shared.errorToast.supportRef', 'Support ref: {{ref}}', { ref: supportRef })}
            </Typography>
            <Button
              size="small"
              color="inherit"
              onClick={() => {
                void handleCopy(supportRef);
              }}
            >
              {t('shared.errorToast.copySupportRef', 'Copy')}
            </Button>
          </Box>
        )}
      </Alert>
    </Snackbar>
  );
}
