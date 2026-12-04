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

function TreeBranch({
  parentId,
  childrenByParent,
  activeRunId,
  onOpenRun,
}: {
  readonly parentId: string | null;
  readonly childrenByParent: ReadonlyMap<string | null, readonly ExecutionRunNode[]>;
  readonly activeRunId: string | undefined;
  readonly onOpenRun: (runId: string) => void;
}): ReactNode {
  const nodes = childrenByParent.get(parentId);
  if (!nodes?.length) return null;

  return (
    <>
      {nodes.map((run) => {
        const selected = run.id === activeRunId;
        const isLive = run.status === 'running' || run.status === 'needs_you';
        const showDuration = Boolean(run.duration && run.duration !== '—');
        const rightTag = run.dagCacheHit
          ? t('features.chatMessages.dagCached', 'Cached')
          : run.parallelGroup;
        const hasChildren = (childrenByParent.get(run.id)?.length ?? 0) > 0;
        const kindDisplay = run.kindLabel || (run.isTemporary ? t('features.chatMessages.temporaryRun', 'Temporary') : '');

        return (
          <Box key={run.id} sx={{ display: 'flex', flexDirection: 'column', gap: 0.5 }}>
            <Box
              component="button"
              type="button"
              data-testid="chat-execution-tree-item"
              data-run-id={run.id}
              aria-current={selected ? 'true' : undefined}
              onClick={() => onOpenRun(run.id)}
              sx={(theme: Theme) => ({
                display: 'flex',
                flexDirection: 'column',
                gap: 0.5,
                width: '100%',
                textAlign: 'left',
                px: 1.25,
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
                sx={(theme: Theme) => ({
                  ml: 1.5,
                  pl: 1,
                  borderLeft: `1px solid ${theme.vars.palette.role.border}`,
                  display: 'flex',
                  flexDirection: 'column',
                  gap: 0.5,
                })}
              >
                <TreeBranch
                  parentId={run.id}
                  childrenByParent={childrenByParent}
                  activeRunId={activeRunId}
                  onOpenRun={onOpenRun}
                />
              </Box>
            )}
          </Box>
        );
      })}
    </>
  );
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

  const runIds = new Set(viewer.runs.map((r) => r.id));
  const childrenByParent = new Map<string | null, ExecutionRunNode[]>();
  for (const run of viewer.runs) {
    const key = run.parentId && runIds.has(run.parentId) ? run.parentId : null;
    const bucket = childrenByParent.get(key) ?? [];
    bucket.push(run);
    childrenByParent.set(key, bucket);
  }

  return (
    <Box
      data-testid="chat-execution-tree-rail"
      sx={(theme: Theme) => ({
        width: { xs: 240, lg: 268 },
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
          px: 1.75,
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
      <Box sx={{ flex: 1, overflowY: 'auto', p: 1, display: 'flex', flexDirection: 'column', gap: 0.5 }}>
        <TreeBranch
          parentId={null}
          childrenByParent={childrenByParent}
          activeRunId={viewer.activeRunId}
          onOpenRun={viewer.openRun}
        />
      </Box>
    </Box>
  );
}
