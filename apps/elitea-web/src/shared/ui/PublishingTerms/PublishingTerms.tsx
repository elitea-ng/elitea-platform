import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import FormControlLabel from '@mui/material/FormControlLabel';
import FormHelperText from '@mui/material/FormHelperText';
import Typography from '@mui/material/Typography';
import type { SxProps, Theme } from '@mui/material/styles';

import { t } from '@/shared/i18n';
import { BaseCheckbox } from '@/shared/ui/BaseCheckbox';

import { getPublishingTermsBlocks, type PublishingTermsKind } from './publishingTermsText';

/**
 * The Publishing Terms and the "I agree" box, ONE component for the agent
 * publish dialog, the request-publish dialog and the skill publish dialog.
 *
 * The text sits in a labelled, keyboard-focusable scroll region made of
 * headings and lists, so a screen reader announces the three parts and
 * their items; the checkbox is outside the region and carries its own label.
 * `showError` marks the box when the person has not agreed yet; the dialog
 * decides when (on Continue for the agent dialog, at once for the skill one).
 */
export interface PublishingTermsProps {
  readonly kind: PublishingTermsKind;
  readonly agreed: boolean;
  readonly onAgreedChange: (next: boolean) => void;
  readonly showError?: boolean;
}

export function PublishingTerms({ kind, agreed, onAgreedChange, showError = false }: PublishingTermsProps): ReactNode {
  const title = t('shared.ui.publishingTerms.title', 'Publishing Terms');
  const errorId = 'publish-terms-error';
  return (
    <>
      <Typography variant="labelMedium" component="h3" id="publish-terms-title">
        {title}
      </Typography>
      <Box component="section" aria-labelledby="publish-terms-title" tabIndex={0} sx={termsSx}>
        {getPublishingTermsBlocks(kind).map((block) => (
          <Box key={block.id}>
            <Typography component="h4" variant="labelSmall">
              {block.heading}
            </Typography>
            <Box component="ul" sx={listSx}>
              {block.lines.map((line) => (
                <Typography key={line} component="li" variant="bodySmall">
                  {line}
                </Typography>
              ))}
            </Box>
          </Box>
        ))}
      </Box>
      <FormControlLabel
        control={
          <BaseCheckbox
            checked={agreed}
            onChange={(_event, checked) => onAgreedChange(checked)}
            data-testid="publish-terms-agree"
            slotProps={{ input: { 'aria-describedby': showError ? errorId : undefined } }}
          />
        }
        label={t('shared.ui.publishingTerms.agree', 'I agree with the Publishing Terms.')}
      />
      {showError && (
        <FormHelperText error id={errorId} data-testid={errorId}>
          {t('shared.ui.publishingTerms.agreeMissing', 'Tick the box to agree with the Publishing Terms.')}
        </FormHelperText>
      )}
    </>
  );
}

const termsSx: SxProps<Theme> = {
  maxHeight: '12rem',
  overflowY: 'auto',
  display: 'flex',
  flexDirection: 'column',
  gap: 1.5,
  minWidth: 0,
};

const listSx: SxProps<Theme> = { m: 0, pl: 3, display: 'flex', flexDirection: 'column', gap: 0.5 };
