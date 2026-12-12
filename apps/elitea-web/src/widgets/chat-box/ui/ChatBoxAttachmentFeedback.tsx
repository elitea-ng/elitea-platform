import type { ReactNode, SyntheticEvent } from 'react';
import { useCallback, useState } from 'react';

import Alert from '@mui/material/Alert';
import Snackbar, { type SnackbarCloseReason } from '@mui/material/Snackbar';

/**
 * The composer's alert for refused attachments (issue 3561).
 *
 * `AttachmentButton` builds one message line per refused file (wrong type,
 * over a size limit, over a count) and hands it to `onError`. No surface
 * passed one, so a refused file vanished without a word.
 *
 * Its own alert rather than the voice one: starting dictation clears that one,
 * and a voice error would overwrite a list of refused files. The alert stays
 * longer when it lists more files, and a click elsewhere does not close it,
 * so the reader has time to read every line.
 */
const BASE_AUTO_HIDE_MS = 6000;
const PER_LINE_AUTO_HIDE_MS = 3000;

interface ChatBoxAttachmentFeedback {
  readonly onError: (message: string) => void;
  /** Rendered by `ChatBoxComposer` beside the input. */
  readonly alert: ReactNode;
}

function autoHideMs(message: string): number {
  return BASE_AUTO_HIDE_MS + PER_LINE_AUTO_HIDE_MS * (message.split('\n').length - 1);
}

export function useChatBoxAttachmentFeedback(): ChatBoxAttachmentFeedback {
  const [error, setError] = useState<string | null>(null);

  const onError = useCallback((message: string) => {
    setError(message);
  }, []);

  const onDismiss = useCallback(() => {
    setError(null);
  }, []);

  const onSnackbarClose = useCallback((_event: Event | SyntheticEvent | null, reason: SnackbarCloseReason) => {
    if (reason === 'clickaway') return;
    setError(null);
  }, []);

  const alert = (
    <Snackbar open={error !== null} autoHideDuration={autoHideMs(error ?? '')} onClose={onSnackbarClose}>
      <Alert severity="error" onClose={onDismiss} data-testid="chat-attachment-error" sx={{ whiteSpace: 'pre-line' }}>
        {error}
      </Alert>
    </Snackbar>
  );

  return { onError, alert };
}
