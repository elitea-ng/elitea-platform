import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

interface PreviewUnavailableProps {
  /** Why the file is not shown, and what the user can do instead. */
  readonly message: string;
  readonly onDownload: () => void;
}

/** The download-only state of the Artifacts preview: a reason and a Download file button. */
export function PreviewUnavailable({ message, onDownload }: PreviewUnavailableProps): ReactNode {
  return (
    <Box sx={{ display: 'grid', placeItems: 'center', minHeight: '16rem', textAlign: 'center' }}>
      <Box>
        <Typography variant="headingSmall">
          {t('artifacts.preview.unavailableTitle', 'Preview unavailable')}
        </Typography>
        <Typography
          variant="bodySmall"
          sx={{ mt: 1, mb: 2 }}
        >
          {message}
        </Typography>
        <Button
          variant="contained"
          onClick={onDownload}
        >
          {t('artifacts.preview.downloadFile', 'Download file')}
        </Button>
      </Box>
    </Box>
  );
}
