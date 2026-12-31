import { Box } from '@mui/material';

import { BORDER_WIDTH, sizeRem } from '@/shared/brand/sizes';

export const oldSx = { height: '1.75rem', border: '1px solid' };
export const columns = [{ field: 'name', width: '7rem' }];

export const Sizes = () => (
  <Box
    sx={{
      height: sizeRem(28),
      width: 1,
      maxWidth: 'calc(100% - 16px)',
      borderTop: `${BORDER_WIDTH.thin} solid`,
      '& .label': { clip: 'rect(0 0 0 0)', overflow: 'hidden', width: '1px', height: '1px' },
    }}
  />
);
