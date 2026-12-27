import { useState, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import {
  buildBranchPlan,
  buildChildrenByParent,
} from '../../lib/executionTreeGrouping';
import type { ExecutionRunNode } from '../../lib/transcriptRuns';
import { useTranscriptViewer } from '../../model/transcriptViewerContext';
import { ExecutionTreeMapGroup, MAX_VISUAL_INDENT_DEPTH, statusDotColor } from './ExecutionTreeMapGroup';

function tierTag(run: ExecutionRunNode): string {
  return run.tier === 0 ? t('features.chatMessages.tierRoot', 'Root') : `T${run.tier}`;
}

interface TreeContextData {
  readonly byId: ReadonlyMap<string, ExecutionRunNode>;
  readonly childrenByParent: ReadonlyMap<string | null, readonly ExecutionRunNode[]>;
  readonly activeRunId: string | undefined;
  readonly focusMemo: Map<string, boolean>;
  readonly expandedCompletedParents: ReadonlySet<string>;
  readonly onToggleCompleted: (parentId: string) => void;
  readonly onOpenRun: (runId: string) => void;
}

function TreeRunNode({
  run,
  ctx,
  indentDepth,
}: {
  readonly run: ExecutionRunNode;
  readonly ctx: TreeContextData;
  readonly indentDepth: number;
}): ReactNode {
  const capIndent = indentDepth >= MAX_VISUAL_INDENT_DEPTH;
  const selected = run.id === ctx.activeRunId;
  const isLive = run.status === 'running' || run.status === 'stopping' || run.status === 'needs_you';
  const showDuration = Boolean(run.duration && run.duration !== '—');
  const rightTag = run.dagCacheHit
    ? t('features.chatMessages.dagCached', 'Cached')
    : run.parallelGroup;
  const hasChildren = (ctx.childrenByParent.get(run.id)?.length ?? 0) > 0;
  const kindDisplay = run.kindLabel || (run.isTemporary ? t('features.chatMessages.temporaryRun', 'Subagent') : '');

  return (
    <Box key={run.id} sx={{ display: 'flex', flexDirection: 'column', gap: 0.5 }}>
      <Box
        component="button"
        type="button"
        data-testid="chat-execution-tree-item"
        data-run-id={run.id}
        aria-current={selected ? 'true' : undefined}
        onClick={() => ctx.onOpenRun(run.id)}
        sx={(theme: Theme) => ({
          display: 'flex',
          flexDirection: 'column',
          gap: 0.5,
          width: '100%',
          textAlign: 'left',
          px: 1.5,
          py: 1,
          borderRadius: theme.vars.shape.radiusMd,
          border: '1px solid transparent',
          borderLeft: `2px solid ${selected ? theme.vars.palette.role.primary : 'transparent'}`,
          backgroundColor: selected ? theme.vars.palette.role.selected : 'transparent',
          color: theme.vars.palette.role.text,
          cursor: 'pointer',
          minWidth: 0,
          transition: 'background-color 120ms ease, border-color 120ms ease',
          '&:hover': {
            backgroundColor: selected ? theme.vars.palette.role.selected : theme.vars.palette.role.hover,
          },
        })}
      >
        <Box sx={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 1, width: '100%', minWidth: 0 }}>
          <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, minWidth: 0, flex: 1 }}>
            <Box
              component="span"
              aria-hidden="true"
              sx={(theme: Theme) => ({
                width: 8,
                height: 8,
                borderRadius: theme.vars.shape.radiusPill,
                backgroundColor: statusDotColor(theme, run.status),
                flexShrink: 0,
                ...(isLive
                  ? {
                      animation: 'elPulseDot 1.6s ease-in-out infinite',
                      '@keyframes elPulseDot': {
                        '0%, 100%': { opacity: 1, transform: 'scale(1)' },
                        '50%': { opacity: 0.42, transform: 'scale(0.86)' },
                      },
                      '@media (prefers-reduced-motion: reduce)': { animation: 'none' },
                    }
                  : {}),
              })}
            />
            <Typography
              variant="labelSmall"
              component="span"
              sx={{
                flex: 1,
                minWidth: 0,
                overflow: 'hidden',
                textOverflow: 'ellipsis',
                whiteSpace: 'nowrap',
                fontWeight: 500,
              }}
            >
              {run.name}
            </Typography>
          </Box>
          {showDuration && (
            <Typography
              variant="labelSmall"
              component="span"
              sx={(theme: Theme) => ({
                color: theme.vars.palette.role.textMuted,
                fontVariantNumeric: 'tabular-nums',
                flexShrink: 0,
              })}
            >
              {run.duration}
            </Typography>
          )}
        </Box>
        <Box
          sx={(theme: Theme) => ({
            pl: 2,
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'space-between',
            gap: 1,
            width: '100%',
            minWidth: 0,
            color: theme.vars.palette.role.textMuted,
            fontVariantNumeric: 'tabular-nums',
          })}
        >
          <Typography
            variant="labelSmall"
            component="span"
            sx={{
              overflow: 'hidden',
              textOverflow: 'ellipsis',
              whiteSpace: 'nowrap',
              minWidth: 0,
              color: 'inherit',
            }}
          >
            {kindDisplay ? `${tierTag(run)} · ${kindDisplay}` : tierTag(run)}
          </Typography>
          {rightTag && (
            <Typography
              variant="labelSmall"
              component="span"
              sx={(theme: Theme) => ({
                flexShrink: 0,
                color: run.dagCacheHit ? theme.vars.palette.role.aiText : theme.vars.palette.role.textMuted,
              })}
            >
              {rightTag}
            </Typography>
          )}
        </Box>
      </Box>
      {hasChildren && (
        <Box
          data-testid="chat-execution-tree-children"
          data-indent-capped={capIndent ? 'true' : undefined}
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
          <TreeBranch parentId={run.id} ctx={ctx} indentDepth={indentDepth + 1} />
        </Box>
      )}
    </Box>
  );
}

function TreeBranch({
  parentId,
  ctx,
  indentDepth,
}: {
  readonly parentId: string | null;
  readonly ctx: TreeContextData;
  readonly indentDepth: number;
}): ReactNode {
  const plan = buildBranchPlan(parentId, ctx.childrenByParent, ctx.byId, ctx.activeRunId, ctx.focusMemo);
  if (plan.visibleEntries.length === 0 && plan.hiddenCompletedRuns.length === 0) return null;
  const showCompleted = parentId !== null && ctx.expandedCompletedParents.has(parentId);

  return (
    <>
      {plan.visibleEntries.map((entry) =>
        entry.kind === 'map_group' ? (
          <ExecutionTreeMapGroup
            key={entry.id}
            item={entry}
            activeRunId={ctx.activeRunId}
            indentDepth={indentDepth}
            renderWorker={(worker) => <TreeRunNode key={worker.id} run={worker} ctx={ctx} indentDepth={indentDepth + 1} />}
          />
        ) : (
          <TreeRunNode key={entry.run.id} run={entry.run} ctx={ctx} indentDepth={indentDepth} />
        ),
      )}
      {parentId !== null && plan.hiddenCompletedRuns.length > 0 && (
        <>
          {showCompleted &&
            plan.hiddenCompletedRuns.map((run) => <TreeRunNode key={run.id} run={run} ctx={ctx} indentDepth={indentDepth} />)}
          <Box
            component="button"
            type="button"
            data-testid="chat-execution-tree-show-completed"
            onClick={() => ctx.onToggleCompleted(parentId)}
            sx={(theme: Theme) => ({
              border: 'none',
              background: 'transparent',
              textAlign: 'left',
              px: 1.5,
              py: 0.5,
              cursor: 'pointer',
              fontFamily: theme.typography.fontFamily,
              fontSize: theme.typography.labelSmall.fontSize,
              color: theme.vars.palette.role.signal,
              '&:hover': { textDecoration: 'underline' },
            })}
          >
            {showCompleted
              ? t('features.chatMessages.hideCompletedChildren', 'Hide completed ({{count}})', {
                  count: plan.hiddenCompletedRuns.length,
                })
              : t('features.chatMessages.showCompletedChildren', 'Show {{count}} completed', {
                  count: plan.hiddenCompletedRuns.length,
                })}
          </Box>
        </>
      )}
    </>
  );
}

export function ExecutionTreeRail(): ReactNode {
  const viewer = useTranscriptViewer();
  const [expandedCompletedParents, setExpandedCompletedParents] = useState<ReadonlySet<string>>(() => new Set());

  const handleToggleCompleted = (parentId: string): void => {
    setExpandedCompletedParents((prev) => {
      const next = new Set(prev);
      if (next.has(parentId)) next.delete(parentId);
      else next.add(parentId);
      return next;
    });
  };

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
          borderLeft: `1px solid ${theme.vars.palette.role.border}`,
          backgroundColor: theme.vars.palette.role.bg,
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
          ◂
        </Box>
      </Box>
    );
  }

  const byId = new Map(viewer.runs.map((run) => [run.id, run]));
  const childrenByParent = buildChildrenByParent(viewer.runs);
  const treeCtx: TreeContextData = {
    byId,
    childrenByParent,
    activeRunId: viewer.activeRunId,
    focusMemo: new Map(),
    expandedCompletedParents,
    onToggleCompleted: handleToggleCompleted,
    onOpenRun: viewer.openRun,
  };

  return (
    <Box
      data-testid="chat-execution-tree-rail"
      sx={(theme: Theme) => ({
        width: { xs: 220, lg: 248 },
        flexShrink: 0,
        display: 'flex',
        flexDirection: 'column',
        borderLeft: `1px solid ${theme.vars.palette.role.border}`,
        backgroundColor: theme.vars.palette.role.bg,
        minHeight: 0,
      })}
    >
      <Box
        sx={(theme: Theme) => ({
          height: 44,
          flexShrink: 0,
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          px: 2,
          borderBottom: `1px solid ${theme.vars.palette.role.border}`,
        })}
      >
        <Typography variant="labelSmall" sx={(theme: Theme) => ({ fontWeight: 600, color: theme.vars.palette.role.text })}>
          {t('features.chatMessages.executionTreeHeader', 'Execution tree')}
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
          ▸
        </Box>
      </Box>
      <Box sx={{ flex: 1, overflowY: 'auto', overflowX: 'auto', p: 1, display: 'flex', flexDirection: 'column', gap: 0.5, minWidth: 0 }}>
        <TreeBranch parentId={null} ctx={treeCtx} indentDepth={0} />
      </Box>
    </Box>
  );
}
