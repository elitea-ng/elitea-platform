import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

/** A search with no match. The bucket has files, so this is not the empty-bucket state (#4075). */
export function ArtifactNoMatchRow(): ReactNode {
  return (
    <tr>
      <Box
        component="td"
        sx={{ padding: (theme) => theme.spacing(2) }}
      >
        <Typography
          variant="bodyMedium"
          sx={{ color: (theme) => theme.vars.palette.role.text }}
          component="output"
        >
          {t('artifacts.table.noMatch', 'No files match your search.')}
        </Typography>
      </Box>
    </tr>
  );
}
