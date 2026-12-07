import { useEffect, useState } from 'react';
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Snackbar from '@mui/material/Snackbar';
import Typography from '@mui/material/Typography';

import { onSupportRef, recentSupportRef } from '@/shared/api/supportRef';
import { t } from '@/shared/i18n';
import { handleCopy } from '@/shared/lib/clipboard';

interface ErrorToastProps {
  /** The message to show; `undefined` hides the toast. */
  readonly message: string | undefined;
  readonly onClose: () => void;
  readonly autoHideDuration?: number;
  readonly testId?: string;
  /** The Alert style; `filled` by default, `standard` where a page already used it. */
  readonly variant?: 'filled' | 'standard';
  /** Bottom edge position; `left` by default, `center` where a page already used it. */
  readonly horizontal?: 'left' | 'center';
}

interface Shown {
  readonly message: string | undefined;
  readonly supportRef: string | undefined;
}

/**
 * The error toast of a page (this app has no global toast host): the message,
 * and the support reference of the request that failed with it, with a Copy
 * action (ADR-0058 E8.13a, issue 2449).
 *
 * The callers hand over a message string, not the failure, so the reference
 * is the last failed request's, taken when the message appears and only when
 * that request failed moments ago (`recentSupportRef`). While the toast is
 * open, a newer failure replaces it: a page that shows the same message for a
 * second failure gets the second failure's reference. On close the last
 * message and reference stay on screen for the exit transition.
 */
export function ErrorToast({ message, onClose, autoHideDuration = 6000, testId, variant = 'filled', horizontal = 'left' }: ErrorToastProps): ReactNode {
  const [shown, setShown] = useState<Shown>({ message: undefined, supportRef: undefined });
  if (message !== undefined && message !== shown.message) {
    setShown({ message, supportRef: recentSupportRef() });
  }
  const open = message !== undefined;
  useEffect(() => {
    if (!open) return undefined;
    return onSupportRef((supportRef) => {
      setShown((current) => ({ ...current, supportRef }));
    });
  }, [open]);
  const { supportRef } = shown;
  return (
    <Snackbar
      open={open}
      autoHideDuration={autoHideDuration}
      onClose={onClose}
      anchorOrigin={{ vertical: 'bottom', horizontal }}
    >
      <Alert
        severity="error"
        variant={variant}
        onClose={onClose}
        data-testid={testId}
      >
        {message ?? shown.message ?? ''}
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
