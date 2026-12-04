import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import type { ExecutionRunNode, ExecutionRunStatus } from '../../lib/transcriptRuns';
import { useTranscriptViewer } from '../../model/transcriptViewerContext';

function statusDotColor(theme: Theme, status: ExecutionRunStatus): string {
  switch (status) {
    case 'running':
      return theme.vars.palette.role.signal;
    case 'needs_you':
      return theme.vars.palette.role.warning;
    case 'failed':
      return theme.vars.palette.role.danger;
    case 'completed':
      return theme.vars.palette.role.success;
    case 'stopped':
    default:
      return theme.vars.palette.role.textDisabled;
  }
}

function tierTag(run: ExecutionRunNode): string {
  return run.tier === 0 ? t('features.chatMessages.tierRoot', 'Root') : `T${run.tier}`;
}

export function ExecutionTreeRail(): ReactNode {
  const viewer = useTranscriptViewer();
  if (!viewer || viewer.viewerMode === 'closed' || viewer.runs.length === 0) return null;

  if (!viewer.railOpen) {
    return (
      <Box
        data-testid="chat-execution-tree-rail"
        sx={(theme: Theme) => ({
          display: 'flex',
          flexDirection: 'column',
          alignItems: 'center',
          p: 0.5,
          borderRight: `1px solid ${theme.vars.palette.role.border}`,
          backgroundColor: theme.vars.palette.role.surface,
        })}
      >
        <Box
          component="button"
          type="button"
          data-testid="chat-execution-tree-toggle"
          aria-label={t('features.chatMessages.expandExecutionTree', 'Expand execution tree')}
          onClick={viewer.toggleRail}
          sx={(theme: Theme) => ({
            border: 'none',
            background: 'transparent',
            color: theme.vars.palette.role.textMuted,
            cursor: 'pointer',
            p: 0.5,
          })}
        >
          ▸
        </Box>
      </Box>
    );
  }

  return (
    <Box
      data-testid="chat-execution-tree-rail"
      sx={(theme: Theme) => ({
        width: 220,
        minWidth: 180,
        maxWidth: 260,
        flexShrink: 0,
        display: 'flex',
        flexDirection: 'column',
        borderRight: `1px solid ${theme.vars.palette.role.border}`,
        backgroundColor: theme.vars.palette.role.surface,
        overflowY: 'auto',
      })}
    >
      <Box
        sx={(theme: Theme) => ({
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          px: 1,
          py: 1,
          borderBottom: `1px solid ${theme.vars.palette.role.border}`,
        })}
      >
        <Typography variant="labelSmall" sx={(theme: Theme) => ({ fontWeight: 600, color: theme.vars.palette.role.text })}>
          {t('features.chatMessages.executionTreeTitle', 'Execution tree')} ({viewer.runs.length})
        </Typography>
        <Box
          component="button"
          type="button"
          data-testid="chat-execution-tree-toggle"
          aria-label={t('features.chatMessages.collapseExecutionTree', 'Collapse execution tree')}
          onClick={viewer.toggleRail}
          sx={(theme: Theme) => ({
            border: 'none',
            background: 'transparent',
            color: theme.vars.palette.role.textMuted,
            cursor: 'pointer',
            p: 0.5,
          })}
        >
          ◂
        </Box>
      </Box>
      <Box sx={{ display: 'flex', flexDirection: 'column', p: 0.5, gap: 0.5 }}>
        {viewer.runs.map((run) => {
          const selected = run.id === viewer.activeRunId;
          return (
            <Box
              key={run.id}
              component="button"
              type="button"
              data-testid="chat-execution-tree-item"
              data-run-id={run.id}
              aria-current={selected ? 'true' : undefined}
              onClick={() => viewer.openRun(run.id)}
              sx={(theme: Theme) => ({
                display: 'flex',
                alignItems: 'center',
                gap: 0.5,
                width: '100%',
                textAlign: 'left',
                pl: Math.min(run.tier, 6) + 1,
                pr: 1,
                py: 0.5,
                borderRadius: theme.vars.shape.radiusSm,
                border: `1px solid ${selected ? theme.vars.palette.role.primary : 'transparent'}`,
                backgroundColor: selected ? theme.vars.palette.role.selected : 'transparent',
                color: theme.vars.palette.role.text,
                cursor: 'pointer',
                minWidth: 0,
                '&:hover': {
                  backgroundColor: selected ? theme.vars.palette.role.selected : theme.vars.palette.role.hover,
                },
              })}
            >
              <Box
                component="span"
                aria-hidden="true"
                sx={(theme: Theme) => ({
                  width: 6,
                  height: 6,
                  borderRadius: theme.vars.shape.radiusPill,
                  backgroundColor: statusDotColor(theme, run.status),
                  flexShrink: 0,
                })}
              />
              <Typography
                variant="labelSmall"
                component="span"
                sx={(theme: Theme) => ({
                  color: theme.vars.palette.role.textDisabled,
                  fontFamily: theme.typography.fontFamilyMono,
                  flexShrink: 0,
                })}
              >
                {tierTag(run)}
              </Typography>
              <Typography
                variant="bodySmall"
                component="span"
                sx={{
                  flex: 1,
                  minWidth: 0,
                  overflow: 'hidden',
                  textOverflow: 'ellipsis',
                  whiteSpace: 'nowrap',
                  fontWeight: selected ? 600 : 400,
                }}
              >
                {run.name}
              </Typography>
              <Typography
                variant="labelSmall"
                component="span"
                sx={(theme: Theme) => ({ color: theme.vars.palette.role.textDisabled, flexShrink: 0 })}
              >
                {run.duration}
              </Typography>
            </Box>
          );
        })}
      </Box>
    </Box>
  );
}
