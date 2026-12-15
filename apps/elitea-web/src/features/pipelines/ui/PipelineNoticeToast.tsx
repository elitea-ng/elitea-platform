import { useCallback, useState } from 'react';
import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Snackbar from '@mui/material/Snackbar';

import { t } from '@/shared/i18n';

function ignoreClickaway(onClose: () => void) {
  return (_event: unknown, reason?: string): void => {
    if (reason !== 'clickaway') onClose();
  };
}

interface PipelineNoticeToastProps {
  /** The confirmation to show; `undefined` hides the toast. */
  readonly message: string | undefined;
  readonly onClose: () => void;
  readonly testId: string;
}

/** A local success toast of the pipeline editor (this app has no global toast host): a save or a duplicate said it worked (#3790). */
export function PipelineNoticeToast({ message, onClose, testId }: PipelineNoticeToastProps): ReactNode {
  // Keep the last text on screen through the exit transition.
  const [shown, setShown] = useState(message);
  if (message !== undefined && message !== shown) setShown(message);
  return (
    <Snackbar
      open={message !== undefined}
      autoHideDuration={3000}
      onClose={ignoreClickaway(onClose)}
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

/** The save confirmation: wraps the editor's save-success handler and says it worked (#3790). */
export function useSavedNotice(onVersionSaved: (saved: unknown) => void): {
  readonly savedNotice: string | undefined;
  readonly clearSavedNotice: () => void;
  readonly handleSaveSuccess: (saved: unknown) => void;
} {
  const [savedNotice, setSavedNotice] = useState<string>();
  const clearSavedNotice = useCallback(() => setSavedNotice(undefined), []);
  const handleSaveSuccess = useCallback(
    (saved: unknown) => {
      onVersionSaved(saved);
      setSavedNotice(t('pipelines.editor.savedNotice', 'The pipeline has been updated'));
    },
    [onVersionSaved],
  );
  return { savedNotice, clearSavedNotice, handleSaveSuccess };
}
