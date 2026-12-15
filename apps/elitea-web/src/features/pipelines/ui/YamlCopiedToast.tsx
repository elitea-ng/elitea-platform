import type { ReactNode } from 'react';

import Alert from '@mui/material/Alert';
import Snackbar from '@mui/material/Snackbar';

import { t } from '@/shared/i18n';

interface YamlCopiedToastProps {
  readonly open: boolean;
  readonly onClose: () => void;
}

/** A local confirmation that the YAML reached the clipboard (#3785): this app has no global toast host. */
export function YamlCopiedToast({ open, onClose }: YamlCopiedToastProps): ReactNode {
  return (
    <Snackbar
      open={open}
      autoHideDuration={2500}
      onClose={(_event, reason) => {
        if (reason !== 'clickaway') onClose();
      }}
      anchorOrigin={{ vertical: 'bottom', horizontal: 'center' }}
    >
      <Alert
        severity="success"
        variant="filled"
        onClose={onClose}
        data-testid="pipeline-yaml-copied-toast"
      >
        {t('features.pipelines.yamlEditor.copied', 'The code has been copied to the clipboard.')}
      </Alert>
    </Snackbar>
  );
}
