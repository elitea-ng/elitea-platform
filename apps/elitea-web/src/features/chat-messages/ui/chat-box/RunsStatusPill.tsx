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

  return (
    <Box
      data-testid="chat-runs-status-bar"
      sx={(theme: Theme) => ({
        display: 'flex',
        alignItems: 'center',
        justifyContent: 'space-between',
        gap: 1,
        px: 2,
        py: 0.5,
        borderTop: `1px solid ${theme.vars.palette.role.border}`,
        backgroundColor: theme.vars.palette.role.surface,
      })}
    >
      <Box sx={{ display: 'flex', alignItems: 'center', gap: 1 }}>
        <Box
          component="button"
          type="button"
          data-testid="chat-runs-toggle-btn"
          onClick={handleToggle}
          sx={(theme: Theme) => ({
            display: 'inline-flex',
            alignItems: 'center',
            gap: 0.5,
            px: 1,
            py: 0,
            borderRadius: theme.vars.shape.radiusPill,
            border: `1px solid ${viewer.viewerMode === 'closed' ? theme.vars.palette.role.border : theme.vars.palette.role.primary}`,
            backgroundColor: viewer.viewerMode === 'closed' ? theme.vars.palette.role.elevated : theme.vars.palette.role.selected,
            color: theme.vars.palette.role.text,
            cursor: 'pointer',
            fontFamily: theme.typography.fontFamily,
            fontSize: theme.typography.labelSmall.fontSize,
            fontWeight: 600,
            lineHeight: 1.7,
            '&:hover': {
              backgroundColor: theme.vars.palette.role.hover,
            },
          })}
        >
          {t('features.chatMessages.runsBadge', 'Runs ({{count}})', { count: counts.total })}
        </Box>
        {activeSummary && (
          <Typography
            variant="labelSmall"
            data-testid="chat-runs-status-pill"
            sx={(theme: Theme) => ({
              px: 1,
              borderRadius: theme.vars.shape.radiusPill,
              backgroundColor: theme.vars.palette.role.elevated,
              border: `1px solid ${theme.vars.palette.role.border}`,
              color: counts.needsYou > 0 ? theme.vars.palette.role.warning : theme.vars.palette.role.signal,
              fontWeight: 500,
            })}
          >
            {activeSummary}
          </Typography>
        )}
      </Box>
    </Box>
  );
}
