import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import type { CodePhaseSummary } from '../lib/codeNodeGrouping';

const MAX_PHASE_LOG_CHARS = 8192;
const MAX_PHASE_LOG_LINES = 60;
const MAX_PHASE_ERROR_CHARS = 2048;

function boundPhaseText(raw: string, maxChars: number, maxLines?: number): string {
  let out = raw;
  let clipped = false;
  if (out.length > maxChars) {
    out = out.slice(0, maxChars);
    clipped = true;
  }
  if (maxLines !== undefined) {
    const lines = out.split('\n');
    if (lines.length > maxLines) {
      out = lines.slice(0, maxLines).join('\n');
      clipped = true;
    }
  }
  return clipped ? `${out}\n… (truncated)` : out;
}

export interface CodePhasesBreakdownProps {
  readonly phases: readonly CodePhaseSummary[];
}

function phaseStatusLabel(status: CodePhaseSummary['status']): string {
  if (status === 'failed') return t('features.chatMessages.stepMetaError', 'Failed');
  if (status === 'started') return t('features.chatMessages.statusRunning', 'Running');
  return t('features.chatMessages.stepMetaComplete', 'Complete');
}

function phaseStatusColor(theme: Theme, status: CodePhaseSummary['status']): string {
  if (status === 'failed') return theme.vars.palette.role.danger;
  if (status === 'started') return theme.vars.palette.role.signal;
  return theme.vars.palette.role.success;
}

function phaseStatusSoftBg(theme: Theme, status: CodePhaseSummary['status']): string {
  if (status === 'failed') return `color-mix(in srgb, ${theme.vars.palette.role.danger} 13%, transparent)`;
  if (status === 'started') return `color-mix(in srgb, ${theme.vars.palette.role.signal} 12%, transparent)`;
  return `color-mix(in srgb, ${theme.vars.palette.role.success} 13%, transparent)`;
}

function phaseDisplayName(phase: CodePhaseSummary['phase']): string {
  switch (phase) {
    case 'preparation':
      return t('features.chatMessages.codePhasePreparation', 'preparation');
    case 'hydration':
      return t('features.chatMessages.codePhaseHydration', 'hydration');
    case 'execution':
      return t('features.chatMessages.codePhaseExecution', 'execution');
  }
}

/**
 * Renders the collapsed Code node's `preparation` / `hydration` / `execution`
 * lifecycle phases inside `ToolModal` when opening `View details`.
 */
export function CodePhasesBreakdown({ phases }: CodePhasesBreakdownProps): ReactNode {
  if (phases.length === 0) return null;

  return (
    <Box
      data-testid="tool-modal-code-phases"
      sx={(theme: Theme) => ({
        gridColumn: '1 / -1',
        px: 3,
        py: 1.5,
        backgroundColor: theme.vars.palette.role.bg,
        borderTop: `1px solid ${theme.vars.palette.role.border}`,
        display: 'flex',
        flexDirection: 'column',
        gap: 1,
      })}
    >
      <Typography variant="labelSmall" sx={(theme: Theme) => ({ fontWeight: 600, color: theme.vars.palette.role.textMuted })}>
        {t('features.chatMessages.codePhasesTitle', 'Execution phases (preparation · hydration · execution)')}
      </Typography>
      <Box sx={{ display: 'flex', flexDirection: 'column', gap: 0.5 }}>
        {phases.map((item) => (
          <Box
            key={`${item.phase}-${item.action.id ?? ''}`}
            data-testid={`tool-modal-code-phase-${item.phase}`}
            sx={(theme: Theme) => ({
              px: 1.5,
              py: 1,
              borderRadius: theme.vars.shape.radiusSm,
              border: `1px solid ${theme.vars.palette.role.border}`,
              backgroundColor: theme.vars.palette.role.surface,
              display: 'flex',
              flexDirection: 'column',
              gap: 0.5,
            })}
          >
            <Box sx={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 1 }}>
              <Box sx={{ display: 'flex', alignItems: 'center', gap: 1 }}>
                <Typography
                  variant="labelSmall"
                  component="span"
                  sx={(theme: Theme) => ({ fontWeight: 600, color: theme.vars.palette.role.text })}
                >
                  {phaseDisplayName(item.phase)}
                </Typography>
                <Typography
                  variant="labelSmall"
                  component="span"
                  sx={(theme: Theme) => ({
                    px: 1,
                    py: 0.5,
                    borderRadius: theme.vars.shape.radiusSm,
                    backgroundColor: phaseStatusSoftBg(theme, item.status),
                    color: phaseStatusColor(theme, item.status),
                    fontWeight: 500,
                  })}
                >
                  {phaseStatusLabel(item.status)}
                </Typography>
              </Box>
              {item.durationLabel && (
                <Typography
                  variant="labelSmall"
                  component="span"
                  sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted, fontVariantNumeric: 'tabular-nums' })}
                >
                  {item.durationLabel}
                </Typography>
              )}
            </Box>
            {item.error && (
              <Typography
                variant="bodySmall"
                sx={(theme: Theme) => ({ color: theme.vars.palette.role.danger, whiteSpace: 'pre-wrap', wordBreak: 'break-word' })}
              >
                {boundPhaseText(item.error, MAX_PHASE_ERROR_CHARS)}
              </Typography>
            )}
            {(item.stdout || item.stderr) && (
              <Box
                component="pre"
                sx={(theme: Theme) => ({
                  m: 0,
                  px: 1,
                  py: 0.5,
                  borderRadius: theme.vars.shape.radiusSm,
                  backgroundColor: theme.vars.palette.role.codeBg,
                  color: theme.vars.palette.role.codeText,
                  fontSize: theme.typography.bodySmall.fontSize,
                  overflowX: 'auto',
                  whiteSpace: 'pre-wrap',
                  wordBreak: 'break-word',
                })}
              >
                {boundPhaseText([item.stdout, item.stderr].filter(Boolean).join('\n'), MAX_PHASE_LOG_CHARS, MAX_PHASE_LOG_LINES)}
              </Box>
            )}
          </Box>
        ))}
      </Box>
    </Box>
  );
}
