import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';
import type { Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';

import { markInvisible } from '../model/invisibleText';

/**
 * Text the model wrote, shown as plain text: it goes through React as a string,
 * never as markup, and nothing in it is turned into a link. It always carries
 * the label "Written by the model", with invisible and direction-changing characters written out and the direction fixed left-to-right, so a person reads it as the model's words
 * and not as the platform's.
 */
export interface ModelTextProps {
  readonly children: string;
  readonly 'data-testid'?: string;
}

export function ModelText({ children, 'data-testid': testId }: ModelTextProps): ReactNode {
  return (
    <Box
      data-testid={testId}
      sx={(theme: Theme) => ({
        border: `1px dashed ${theme.vars.palette.border.lines}`,
        borderRadius: theme.vars.shape.radiusMd,
        padding: 1,
        minWidth: 0,
      })}
    >
      <Typography variant="labelSmall" color="text.secondary" component="p" sx={{ margin: 0, marginBottom: 0.5 }}>
        {t('widgets.pipelineAiDraft.modelWords', 'Written by the model')}
      </Typography>
      <Typography
        component="pre"
        dir="ltr"
        variant="bodySmall"
        sx={{ margin: 0, maxHeight: '16rem', overflow: 'auto', unicodeBidi: 'isolate', whiteSpace: 'pre-wrap', wordBreak: 'break-word', fontFamily: (theme: Theme) => theme.typography.fontFamilyMono }}
      >
        {markInvisible(children)}
      </Typography>
    </Box>
  );
}
