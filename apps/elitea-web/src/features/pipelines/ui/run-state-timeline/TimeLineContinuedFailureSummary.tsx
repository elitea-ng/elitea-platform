/**
 * Structured React-only summary of settled `node_errors` (`Failed · continued`)
 * for the selected timeline step or collapsed group (5b-1 D12).
 *
 * Every field (`node`, `handled`, `supportRef`, `code`, `message`) is rendered
 * as plain React text — never raw HTML.
 */
import type { ReactNode } from 'react';
import { memo } from 'react';

import ContentCopyIcon from '@mui/icons-material/ContentCopy';
import ErrorOutlineOutlinedIcon from '@mui/icons-material/ErrorOutlineOutlined';
import Box from '@mui/material/Box';
import IconButton from '@mui/material/IconButton';
import Tooltip from '@mui/material/Tooltip';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { handleCopy } from '@/shared/lib/clipboard';

import type { TimelineContinuedFailure } from '../../lib/run-state-timeline/timeline.types';

import {
  continuedFailureBannerSx,
  continuedFailureRowSx,
  runStatusErrorIconSx,
  runStatusErrorTextSx,
} from './runStateTimeline.styles';

export interface TimeLineContinuedFailureSummaryProps {
  readonly failures: readonly TimelineContinuedFailure[];
}

export const TimeLineContinuedFailureSummary = memo(function TimeLineContinuedFailureSummary({
  failures,
}: TimeLineContinuedFailureSummaryProps): ReactNode {
  if (failures.length === 0) return null;

  return (
    <Box
      component="output"
      sx={continuedFailureBannerSx}
      data-testid="pipeline-run-details-continued-failures"
    >
      {failures.map((failure, index) => (
        <Box
          key={`${failure.node}-${failure.supportRef ?? index}`}
          sx={continuedFailureRowSx}
        >
          <ErrorOutlineOutlinedIcon sx={runStatusErrorIconSx} />
          <Typography
            variant="bodySmall"
            sx={runStatusErrorTextSx}
          >
            {`${failure.node} · ${t('pipelines.flowEditor.state.failedContinued', 'Failed · continued')}`}
          </Typography>
          {failure.code && (
            <Typography
              variant="bodySmall"
              sx={(theme) => ({ color: theme.vars.palette.role.textMuted })}
              data-testid={`pipeline-run-details-continued-failure-code-${index}`}
            >
              {failure.code}
            </Typography>
          )}
          {failure.supportRef && (
            <>
              <Typography
                variant="bodySmall"
                sx={(theme) => ({ color: theme.vars.palette.role.textMuted })}
                data-testid={`pipeline-run-details-continued-failure-ref-${index}`}
              >
                {t('pipelines.flowEditor.state.supportRefLabel', 'Support ref: {{ref}}', {
                  ref: failure.supportRef,
                })}
              </Typography>
              <Tooltip title={t('pipelines.flowEditor.state.copySupportRef', 'Copy ref')}>
                <IconButton
                  size="small"
                  aria-label={t('pipelines.flowEditor.state.copySupportRef', 'Copy ref')}
                  data-testid={`pipeline-run-details-continued-failure-copy-${index}`}
                  onClick={() => {
                    void handleCopy(failure.supportRef ?? '');
                  }}
                >
                  <ContentCopyIcon fontSize="inherit" />
                </IconButton>
              </Tooltip>
            </>
          )}
          {failure.message && (
            <Typography
              variant="bodySmall"
              sx={(theme) => ({ color: theme.vars.palette.role.textMuted })}
            >
              {failure.message}
            </Typography>
          )}
        </Box>
      ))}
    </Box>
  );
});
