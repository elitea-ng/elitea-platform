import type { ReactNode } from 'react';

import Box from '@mui/material/Box';

/**
 * The room under an agent settings section (issue 3137): one 3-step space to the panel or the next part of the tab.
 * `FormSection` sets no outer margin, so the tab that places a section spaces it here.
 */
export function MetaSectionSlot({ children }: { readonly children: ReactNode }): ReactNode {
  return <Box sx={{ marginBottom: 3 }}>{children}</Box>;
}
