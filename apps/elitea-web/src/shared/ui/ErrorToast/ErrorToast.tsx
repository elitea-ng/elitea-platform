import { useEffect, useState } from 'react';
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Snackbar from '@mui/material/Snackbar';
import Typography from '@mui/material/Typography';

import { onSupportRef, recentFailureIds } from '@/shared/api/supportRef';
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
}

/**
 * Top centre, as the old app showed its errors (issue 3911): at the bottom
 * left the toast covered the composer's controls.
 */
const ANCHOR = { vertical: 'top', horizontal: 'center' } as const;

interface Shown {
  readonly message: string | undefined;
  readonly supportRef: string | undefined;
  /** The trace id under the reference, when the failed request was traced (ADR-0058 E8.20). */
  readonly traceId: string | undefined;
}

/** The trace id line under the reference. */
function TraceIdLine({ traceId }: { readonly traceId: string | undefined }): ReactNode {
  if (traceId === undefined) return null;
  return (
    <Typography variant="bodySmall" component="div" data-testid="error-toast-trace-id">
      {t('shared.errorToast.traceId', 'Trace ID: {{id}}', { id: traceId })}
    </Typography>
  );
}

/**
 * The error toast of a page (this app has no global toast host): the message,
 * and the support reference of the request that failed with it, with a Copy
 * action (ADR-0058 E8.13a, issue 2449), and under it the request's trace id
 * when the error body carried one (E8.20, issue 2692). Copy takes both.
 *
 * The callers hand over a message string, not the failure, so the reference
 * is the last failed request's, taken when the message appears and only when
 * that request failed moments ago (`recentSupportRef`). While the toast is
 * open, a newer failure replaces it: a page that shows the same message for a
 * second failure gets the second failure's reference. On close the last
 * message and reference stay on screen for the exit transition.
 */
export function ErrorToast({ message, onClose, autoHideDuration = 6000, testId, variant = 'filled' }: ErrorToastProps): ReactNode {
  const [shown, setShown] = useState<Shown>({ message: undefined, supportRef: undefined, traceId: undefined });
  if (message !== undefined && message !== shown.message) {
    const recent = recentFailureIds();
    setShown({ message, supportRef: recent?.ref, traceId: recent?.traceId });
  }
  const open = message !== undefined;
  useEffect(() => {
    if (!open) return undefined;
    return onSupportRef(({ ref, traceId }) => {
      setShown((current) => ({ ...current, supportRef: ref, traceId }));
    });
  }, [open]);
  const { supportRef, traceId } = shown;
  return (
    <Snackbar
      open={open}
      autoHideDuration={autoHideDuration}
      onClose={onClose}
      anchorOrigin={ANCHOR}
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
            {/* One id per line: side by side, the long trace id squeezed the reference into three lines.
                `break-word` breaks an id only when the toast cannot grow: `anywhere` makes the toast itself narrower. */}
            <Box sx={{ minWidth: 0, overflowWrap: 'break-word' }}>
              <Typography variant="bodySmall" component="div">
                {t('shared.errorToast.supportRef', 'Support ref: {{ref}}', { ref: supportRef })}
              </Typography>
              <TraceIdLine traceId={traceId} />
            </Box>
            <Button
              size="small"
              color="inherit"
              sx={{ flexShrink: 0 }}
              onClick={() => {
                void handleCopy(traceId === undefined ? supportRef : `${supportRef}\nTrace ID: ${traceId}`);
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
