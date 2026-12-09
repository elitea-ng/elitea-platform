import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { BaseBtn } from '@/shared/ui/BaseBtn';

import type { ExecutionRunNode } from '../../lib/transcriptRuns';

export interface PipelineControlStripProps {
  readonly activeRun: ExecutionRunNode;
  readonly isStopping?: boolean | undefined;
  readonly onStopRun?: ((messageId: string) => void) | undefined;
}

/**
 * Replaces `TranscriptSteerFooter` whenever `activeRun.isPipeline || activeRun.inPipelineSubtree`:
 * enforces zero steering controls in the DOM and surfaces live Stop/Stopping feedback.
 */
export function PipelineControlStrip({ activeRun, isStopping = false, onStopRun }: PipelineControlStripProps): ReactNode {
  const canStop =
    Boolean(onStopRun) &&
    (activeRun.status === 'running' || activeRun.status === 'stopping' || activeRun.status === 'needs_you');
  const stopping = activeRun.status === 'stopping' || isStopping;

  return (
    <Box
      data-testid="chat-pipeline-control-strip"
      sx={(theme: Theme) => ({
        px: 2,
        py: 1,
        borderTop: `1px solid ${theme.vars.palette.role.border}`,
        backgroundColor: theme.vars.palette.role.bg,
        display: 'flex',
        alignItems: 'center',
        justifyContent: 'space-between',
        gap: 1.5,
        flexWrap: 'wrap',
      })}
    >
      <Typography variant="labelSmall" sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted })}>
        {t(
          'features.chatMessages.pipelineControlNotice',
          'Pipeline execution · steering disabled · Guardrails appear inline',
        )}
      </Typography>
      {canStop && (
        <BaseBtn
          size="small"
          variant="alarm"
          data-testid="chat-pipeline-stop-button"
          disabled={stopping || !onStopRun}
          onClick={() => onStopRun?.(activeRun.messageId)}
        >
          {stopping
            ? t('features.chatMessages.stoppingRun', 'Stopping...')
            : t('features.chatMessages.stopRun', 'Stop run')}
        </BaseBtn>
      )}
    </Box>
  );
}
