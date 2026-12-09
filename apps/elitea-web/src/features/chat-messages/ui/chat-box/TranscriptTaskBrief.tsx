import { useState, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import Collapse from '@mui/material/Collapse';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { extractBriefFromToolInputs } from '../../lib/transcriptBrief';
import type { ExecutionRunNode } from '../../lib/transcriptRuns';
import { useTraceStepDetail } from '../../model/traceStepDetail';

export interface TranscriptTaskBriefProps {
  readonly run: ExecutionRunNode;
  readonly active: boolean;
}

/**
 * Renders the collapsible `Task brief` disclosure for a transcript run.
 * On F5 reload, lazily hydrates the wrapper row's TOASTed `tool_inputs`
 * when `run.brief` is absent, and stays hidden if no non-empty brief exists.
 */
export function TranscriptTaskBrief({ run, active }: TranscriptTaskBriefProps): ReactNode {
  const [briefOpen, setBriefOpen] = useState(false);
  const detail = useTraceStepDetail(run.briefTraceStep, active && !run.brief && Boolean(run.briefTraceStep));
  const resolvedBrief = run.brief || extractBriefFromToolInputs(detail?.toolInputs) || '';

  if (!resolvedBrief) return null;

  return (
    <Box>
      <Box
        component="button"
        type="button"
        data-testid="chat-transcript-task-brief-toggle"
        aria-expanded={briefOpen}
        onClick={() => setBriefOpen((prev) => !prev)}
        sx={(theme: Theme) => ({
          display: 'inline-flex',
          alignItems: 'center',
          gap: 0.5,
          border: 'none',
          background: 'transparent',
          cursor: 'pointer',
          p: 0,
          color: theme.vars.palette.role.textMuted,
          '&:hover': { color: theme.vars.palette.role.text },
        })}
      >
        <Typography variant="labelSmall" sx={{ fontWeight: 500 }}>
          {briefOpen ? '▾' : '▸'} {t('features.chatMessages.taskBrief', 'Task brief')}
        </Typography>
      </Box>
      <Collapse in={briefOpen}>
        <Typography
          variant="bodySmall"
          data-testid="chat-transcript-task-brief-body"
          sx={(theme: Theme) => ({ mt: 0.5, ml: 2, color: theme.vars.palette.role.textMuted, whiteSpace: 'pre-wrap' })}
        >
          {resolvedBrief}
        </Typography>
      </Collapse>
    </Box>
  );
}
