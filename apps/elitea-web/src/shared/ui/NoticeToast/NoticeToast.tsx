import { useState } from 'react';
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Snackbar from '@mui/material/Snackbar';

interface NoticeToastProps {
  /** The confirmation to show; `undefined` hides the toast. */
  readonly message: string | undefined;
  readonly onClose: () => void;
  readonly testId?: string;
}

/**
 * The success toast of a page (this app has no global toast host): an action
 * said it worked, as the old app's toasts did (issue 3958). A click elsewhere
 * on the page does not dismiss it; it closes on its own or from its close
 * button. On close the last text stays on screen for the exit transition.
 */
export function NoticeToast({ message, onClose, testId = 'notice-toast' }: NoticeToastProps): ReactNode {
  const [shown, setShown] = useState(message);
  if (message !== undefined && message !== shown) setShown(message);
  return (
    <Snackbar
      open={message !== undefined}
      autoHideDuration={4000}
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
