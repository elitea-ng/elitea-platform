import type { ReactNode } from 'react';

import Box from '@mui/material/Box';

import { markInvisible } from '../model/invisibleText';

/**
 * A string the model wrote (an id, an edge, a name), drawn inline with its
 * invisible characters written out and its direction fixed to left-to-right
 * inside an isolate: it cannot reorder the text around it, and nothing around
 * it can reorder it.
 */
export function SafeText({ children }: { readonly children: string }): ReactNode {
  return (
    <Box component="span" dir="ltr" sx={{ unicodeBidi: 'isolate' }}>
      {markInvisible(children)}
    </Box>
  );
}
