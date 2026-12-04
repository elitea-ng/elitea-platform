import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { computeRunCounts } from '../../lib/transcriptRuns';
import { useTranscriptViewer } from '../../model/transcriptViewerContext';

export function RunsStatusPill(): ReactNode {
  const viewer = useTranscriptViewer();
  if (!viewer || viewer.runs.length === 0) return null;

  const counts = computeRunCounts(viewer.runs);
  const parts: string[] = [];
  if (counts.running > 0) {
    parts.push(t('features.chatMessages.runsRunningCount', '{{count}} running', { count: counts.running }));
  }
  if (counts.needsYou > 0) {
    parts.push(t('features.chatMessages.runsNeedsYouCount', '{{count}} need you', { count: counts.needsYou }));
  }
  const activeSummary = parts.join(' · ');

  const handleToggle = (): void => {
    if (viewer.viewerMode === 'closed') {
      viewer.openPriorityRun();
    } else {
      viewer.closeViewer();
    }
  };

  const aggregateStatus =
    counts.needsYou > 0
      ? 'needs_you'
      : counts.running > 0
        ? 'running'
        : counts.failed > 0
          ? 'failed'
          : 'completed';

  const dotColor = (theme: Theme) =>
    counts.needsYou > 0
      ? theme.vars.palette.role.warning
      : counts.running > 0
        ? theme.vars.palette.role.signal
        : counts.failed > 0
          ? theme.vars.palette.role.danger
          : theme.vars.palette.role.success;

  return (
    <Box
      data-testid="chat-runs-status-bar"
      sx={{
        display: 'flex',
        alignItems: 'center',
        justifyContent: 'flex-start',
        gap: 1,
        px: 2,
        py: 0.5,
        backgroundColor: 'transparent',
      }}
    >
      <Box
        component="button"
        type="button"
        data-testid="chat-runs-toggle-btn"
        onClick={handleToggle}
        sx={(theme: Theme) => ({
          display: 'inline-flex',
          alignItems: 'center',
          gap: 1,
          px: 1.5,
          py: 0.5,
          borderRadius: theme.vars.shape.radiusPill,
          border: `1px solid ${viewer.viewerMode === 'closed' ? theme.vars.palette.role.border : theme.vars.palette.role.primary}`,
          backgroundColor: viewer.viewerMode === 'closed' ? theme.vars.palette.role.surface : theme.vars.palette.role.selected,
          color: theme.vars.palette.role.text,
          cursor: 'pointer',
          fontFamily: theme.typography.fontFamily,
          fontSize: theme.typography.labelSmall.fontSize,
          fontWeight: 500,
          fontVariantNumeric: 'tabular-nums',
          transition: 'background-color 120ms ease, border-color 120ms ease',
          '&:hover': {
            backgroundColor: theme.vars.palette.role.hover,
            borderColor: theme.vars.palette.role.primary,
          },
        })}
      >
        <Box
          component="span"
          aria-hidden="true"
          data-status={aggregateStatus}
          sx={(theme: Theme) => ({
            width: 8,
            height: 8,
            borderRadius: theme.vars.shape.radiusPill,
            backgroundColor: dotColor(theme),
            flexShrink: 0,
          })}
        />
        {t('features.chatMessages.runsBadge', 'Runs ({{count}})', { count: counts.total })}
      </Box>
      {activeSummary && (
        <Box
          component="button"
          type="button"
          data-testid="chat-runs-status-pill"
          onClick={viewer.openPriorityRun}
          sx={(theme: Theme) => ({
            display: 'inline-flex',
            alignItems: 'center',
            gap: 1,
            px: 1.5,
            py: 0.5,
            borderRadius: theme.vars.shape.radiusPill,
            border: `1px solid ${theme.vars.palette.role.border}`,
            backgroundColor: theme.vars.palette.role.surface,
            color: counts.needsYou > 0 ? theme.vars.palette.role.warning : theme.vars.palette.role.signal,
            cursor: 'pointer',
            fontFamily: theme.typography.fontFamily,
            fontSize: theme.typography.labelSmall.fontSize,
            fontWeight: 500,
            fontVariantNumeric: 'tabular-nums',
            transition: 'background-color 120ms ease, border-color 120ms ease',
            '&:hover': {
              backgroundColor: theme.vars.palette.role.hover,
              borderColor: theme.vars.palette.role.primary,
            },
          })}
        >
          <Box
            component="span"
            aria-hidden="true"
            sx={(theme: Theme) => ({
              width: 8,
              height: 8,
              borderRadius: theme.vars.shape.radiusPill,
              backgroundColor: dotColor(theme),
              flexShrink: 0,
            })}
          />
          <span>{activeSummary}</span>
          <Typography variant="labelSmall" component="span" sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted })}>
            ›
          </Typography>
        </Box>
      )}
    </Box>
  );
}
