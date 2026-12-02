/**
 * Previous and Next under a paged break-glass list (the elevation list, the
 * revert list, the changes of a review): the routes page by limit and offset
 * and answer the total. Nothing shows when everything fits on one page.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

export interface BreakGlassPagerProps {
  readonly offset: number;
  readonly pageSize: number;
  /** The rows on this page. */
  readonly shown: number;
  readonly total: number;
  readonly onOffset: (offset: number) => void;
  readonly testId: string;
}

export function BreakGlassPager({ offset, pageSize, shown, total, onOffset, testId }: BreakGlassPagerProps): ReactNode {
  if (offset === 0 && total <= pageSize) return null;
  return (
    <Box sx={{ display: 'flex', flexWrap: 'wrap', gap: 1, alignItems: 'center' }} data-testid={testId}>
      <Button size="small" disabled={offset === 0} onClick={() => onOffset(Math.max(0, offset - pageSize))}>
        {t('pages.admin.breakGlass.pager.previous', 'Previous')}
      </Button>
      <Typography variant="bodySmall" color="role.text">
        {t('pages.admin.breakGlass.pager.range', '{{from}}–{{to}} of {{total}}', {
          from: shown === 0 ? 0 : offset + 1,
          to: offset + shown,
          total,
        })}
      </Typography>
      <Button size="small" disabled={offset + shown >= total} onClick={() => onOffset(offset + pageSize)}>
        {t('pages.admin.breakGlass.pager.next', 'Next')}
      </Button>
    </Box>
  );
}
