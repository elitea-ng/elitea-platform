import { useEffect, useState } from 'react';
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Snackbar from '@mui/material/Snackbar';

interface NoticeToastProps {
  /** The confirmation to show; `undefined` hides the toast. */
  readonly message: string | undefined;
  readonly onClose: () => void;
  readonly testId?: string;
  /** Milliseconds before it closes on its own; 4000 by default. */
  readonly autoHideDuration?: number;
}

/** The open notices of the page: a new one closes the others, so two never draw over each other in the same place. */
const openNotices = new Set<(opener: symbol) => void>();

/**
 * The success toast of a page (this app has no global toast host): an action
 * said it worked, as the old app's toasts did (issue 3958). A click elsewhere
 * on the page does not dismiss it; it closes on its own or from its close
 * button, or when another notice opens. On close the last text stays on screen for the exit transition.
 */
export function NoticeToast({ message, onClose, testId = 'notice-toast', autoHideDuration = 4000 }: NoticeToastProps): ReactNode {
  const [shown, setShown] = useState(message);
  if (message !== undefined && message !== shown) setShown(message);
  const [self] = useState(() => Symbol('notice'));
  // A new message closes the notices already open (only when the message changes, not on every render).
  useEffect(() => {
    if (message === undefined) return;
    for (const other of openNotices) other(self);
  }, [message, self]);
  // While open, a notice that opens after this one replaces it.
  useEffect(() => {
    if (message === undefined) return undefined;
    const yieldTo = (opener: symbol): void => {
      if (opener !== self) onClose();
    };
    openNotices.add(yieldTo);
    return () => {
      openNotices.delete(yieldTo);
    };
  }, [message, onClose, self]);
  return (
    <Snackbar
      open={message !== undefined}
      autoHideDuration={autoHideDuration}
      onClose={(_event, reason) => {
        if (reason !== 'clickaway') onClose();
      }}
      anchorOrigin={{ vertical: 'bottom', horizontal: 'center' }}
    >
      <Alert
        severity="success"
        variant="filled"
        onClose={onClose}
        data-testid={testId}
      >
        {message ?? shown}
      </Alert>
    </Snackbar>
  );
}
