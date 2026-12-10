import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import type { PipelineNodeSummary } from '../../lib/stepNodeCategory';
import { StepCategoryIcon } from './StepCategoryIcon';

export interface PipelineRouterRowProps {
  readonly summary: PipelineNodeSummary;
}

/** Compact one-liner `Routed: <node> -> <target>` row for pipeline Router/Condition nodes. */
export function PipelineRouterRow({ summary }: PipelineRouterRowProps): ReactNode {
  const routeText = summary.targetBranch ? `${summary.nodeId} → ${summary.targetBranch}` : summary.nodeId;

  return (
    <Box
      data-testid="chat-pipeline-router-row"
      sx={(theme: Theme) => ({
        px: 1.5,
        py: 0.5,
        borderRadius: theme.vars.shape.radiusSm,
        border: `1px solid ${theme.vars.palette.role.border}`,
        backgroundColor: theme.vars.palette.role.bg,
        display: 'flex',
        alignItems: 'center',
        justifyContent: 'space-between',
        gap: 1,
      })}
    >
      <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, minWidth: 0, flex: 1 }}>
        <StepCategoryIcon category="router" />
        <Typography variant="labelSmall" component="span" sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted, flexShrink: 0 })}>
          {t('features.chatMessages.routerPrefix', 'Routed:')}
        </Typography>
        <Typography
          variant="labelSmall"
          component="span"
          sx={(theme: Theme) => ({
            fontWeight: 600,
            color: theme.vars.palette.role.text,
            overflow: 'hidden',
            textOverflow: 'ellipsis',
            whiteSpace: 'nowrap',
          })}
        >
          {routeText}
        </Typography>
        {summary.condition && (
          <Typography
            variant="labelSmall"
            component="span"
            sx={(theme: Theme) => ({
              color: theme.vars.palette.role.textMuted,
              overflow: 'hidden',
              textOverflow: 'ellipsis',
              whiteSpace: 'nowrap',
            })}
          >
            {`(${summary.condition})`}
          </Typography>
        )}
      </Box>
      {summary.durationLabel && (
        <Typography
          variant="labelSmall"
          component="span"
          sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted, fontVariantNumeric: 'tabular-nums', flexShrink: 0 })}
        >
          {summary.durationLabel}
        </Typography>
      )}
    </Box>
  );
}
