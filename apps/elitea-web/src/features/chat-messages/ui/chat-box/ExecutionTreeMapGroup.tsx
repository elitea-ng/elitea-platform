import { useState, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { isUrgentOrActiveStatus, type ExecutionTreeMapGroupItem } from '../../lib/executionTreeGrouping';
import type { ExecutionRunNode, ExecutionRunStatus } from '../../lib/transcriptRuns';

export function statusDotColor(theme: Theme, status: ExecutionRunStatus): string {
  switch (status) {
    case 'running':
    case 'stopping':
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

function aggregateGroupStatus(workers: readonly ExecutionRunNode[]): ExecutionRunStatus {
  if (workers.some((w) => w.status === 'needs_you')) return 'needs_you';
  if (workers.some((w) => w.status === 'stopping')) return 'stopping';
  if (workers.some((w) => w.status === 'running')) return 'running';
  if (workers.some((w) => w.status === 'failed')) return 'failed';
  return 'completed';
}

/** Visual indentation stops growing after three nested tiers so T4–T6 rows stay readable in the rail. */
export const MAX_VISUAL_INDENT_DEPTH = 3;

export interface ExecutionTreeMapGroupProps {
  readonly item: ExecutionTreeMapGroupItem;
  readonly activeRunId: string | undefined;
  readonly indentDepth?: number;
  readonly renderWorker: (run: ExecutionRunNode) => ReactNode;
}

/** Single summary row (`data-testid="chat-execution-tree-map-group"`) collapsing Map workers in the rail. */
export function ExecutionTreeMapGroup({
  item,
  activeRunId,
  indentDepth = 0,
  renderWorker,
}: ExecutionTreeMapGroupProps): ReactNode {
  const capIndent = indentDepth >= MAX_VISUAL_INDENT_DEPTH;
  const [expanded, setExpanded] = useState(false);
  const groupStatus = aggregateGroupStatus(item.workers);
  const completed = item.workers.filter((w) => w.status === 'completed' || w.status === 'stopped').length;
  const focusWorkers = item.workers.filter((w) => w.id === activeRunId || isUrgentOrActiveStatus(w.status));
  const displayedWorkers = expanded ? item.workers : focusWorkers;

  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: 0.5 }}>
      <Box
        component="button"
        type="button"
        data-testid="chat-execution-tree-map-group"
        aria-expanded={expanded}
        onClick={() => setExpanded((prev) => !prev)}
        sx={(theme: Theme) => ({
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          gap: 1,
          width: '100%',
          textAlign: 'left',
          px: 1.5,
          py: 1,
          borderRadius: theme.vars.shape.radiusMd,
          border: `1px solid ${theme.vars.palette.role.border}`,
          backgroundColor: theme.vars.palette.role.surface,
          color: theme.vars.palette.role.text,
          cursor: 'pointer',
          '&:hover': { backgroundColor: theme.vars.palette.role.hover },
        })}
      >
        <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, minWidth: 0, flex: 1 }}>
          <Box
            component="span"
            aria-hidden="true"
            sx={(theme: Theme) => ({
              width: 8,
              height: 8,
              borderRadius: theme.vars.shape.radiusPill,
              backgroundColor: statusDotColor(theme, groupStatus),
              flexShrink: 0,
            })}
          />
          <Typography
            variant="labelSmall"
            component="span"
            sx={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', fontWeight: 600 }}
          >
            {t('features.chatMessages.treeMapGroup', 'Map · {{label}} ({{done}}/{{total}})', {
              label: item.label,
              done: completed,
              total: item.workers.length,
            })}
          </Typography>
        </Box>
        <Typography variant="labelSmall" component="span" sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted })}>
          {expanded ? '▾' : '▸'}
        </Typography>
      </Box>

      {displayedWorkers.length > 0 && (
        <Box
          sx={(theme: Theme) => ({
            ml: capIndent ? 0 : 1.5,
            pl: capIndent ? 0.5 : 1,
            borderLeft: `1px solid ${theme.vars.palette.role.border}`,
            display: 'flex',
            flexDirection: 'column',
            gap: 0.5,
            minWidth: 0,
          })}
        >
          {displayedWorkers.map((worker) => renderWorker(worker))}
        </Box>
      )}
    </Box>
  );
}
