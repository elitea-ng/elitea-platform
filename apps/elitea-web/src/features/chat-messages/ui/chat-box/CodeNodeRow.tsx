import { lazy, Suspense, useCallback, useMemo, useState, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import type { GroupedCodeNode } from '../../lib/codeNodeGrouping';
import { formatBoundedJsonPreview } from '../../lib/stepNodeCategory';
import { useTraceStepDetail } from '../../model/traceStepDetail';
import { ToolModalErrorBoundary } from '../ActionView';
import { StepCategoryIcon } from './StepCategoryIcon';

const LazyToolModal = lazy(() => import('../ToolModal').then((module) => ({ default: module.ToolModal })));

export interface CodeNodeRowProps {
  readonly group: GroupedCodeNode;
}

function statusBadgeLabel(status: GroupedCodeNode['status']): string {
  if (status === 'failed') return t('features.chatMessages.stepMetaError', 'Failed');
  if (status === 'running') return t('features.chatMessages.statusRunning', 'Running');
  return t('features.chatMessages.stepMetaComplete', 'Complete');
}

function statusBadgeColor(theme: Theme, status: GroupedCodeNode['status']): string {
  if (status === 'failed') return theme.vars.palette.role.danger;
  if (status === 'running') return theme.vars.palette.role.signal;
  return theme.vars.palette.role.success;
}

function statusBadgeBg(theme: Theme, status: GroupedCodeNode['status']): string {
  if (status === 'failed') return `color-mix(in srgb, ${theme.vars.palette.role.danger} 13%, transparent)`;
  if (status === 'running') return `color-mix(in srgb, ${theme.vars.palette.role.signal} 12%, transparent)`;
  return `color-mix(in srgb, ${theme.vars.palette.role.success} 13%, transparent)`;
}

/**
 * V4 collapsed `Code node: <node_id>` row folding `preparation` / `hydration` /
 * `execution` lifecycle phases, sibling result, and debug export into one row.
 */
export function CodeNodeRow({ group }: CodeNodeRowProps): ReactNode {
  const [modalOpen, setModalOpen] = useState(false);
  const handleClose = useCallback(() => setModalOpen(false), []);
  const needsDetailFetch =
    group.resultPreview === undefined &&
    group.resultAction?.traceStepId !== undefined &&
    group.resultAction?.traceMessageGroupId !== undefined;
  const fetchedDetail = useTraceStepDetail(group.resultAction, needsDetailFetch);
  const effectivePreview = useMemo(
    () => (group.resultPreview !== undefined ? group.resultPreview : (fetchedDetail?.output ? fetchedDetail.output : undefined)),
    [fetchedDetail?.output, group.resultPreview],
  );
  const preview = useMemo(() => formatBoundedJsonPreview(effectivePreview), [effectivePreview]);
  const modalAction = useMemo(
    () => ({
      type: 'code',
      name: group.nodeId,
      status: group.status === 'failed' ? 'error' : group.status === 'running' ? 'processing' : 'complete',
      isError: group.status === 'failed',
      toolInputs: fetchedDetail?.toolInputs ?? group.resultAction?.toolInputs ?? group.phases[0]?.action.toolInputs,
      toolOutputs: fetchedDetail?.output ?? group.resultPreview ?? group.resultAction?.toolOutputs ?? '',
      toolMeta: {
        ...group.resultAction?.toolMeta,
        ...(group.debugProof !== undefined ? { code_debug_v1: group.debugProof } : {}),
        code_phases_v1: group.phases,
        language: group.language,
        node_id: group.nodeId,
      },
      ...(group.resultAction?.traceStepId !== undefined
        ? { traceStepId: group.resultAction.traceStepId, traceMessageGroupId: group.resultAction.traceMessageGroupId }
        : group.phases.at(-1)?.action.traceStepId !== undefined
          ? { traceStepId: group.phases.at(-1)!.action.traceStepId, traceMessageGroupId: group.phases.at(-1)!.action.traceMessageGroupId }
          : {}),
    }),
    [fetchedDetail?.output, fetchedDetail?.toolInputs, group],
  );

  return (
    <>
      <Box
        data-testid="chat-code-node-row"
        data-code-node-id={group.nodeId}
        sx={(theme: Theme) => ({
          px: 1.5,
          py: 1,
          borderRadius: theme.vars.shape.radiusSm,
          border: `1px solid ${group.status === 'failed' ? theme.vars.palette.role.danger : theme.vars.palette.role.border}`,
          backgroundColor: theme.vars.palette.role.surface,
          display: 'flex',
          flexDirection: 'column',
          gap: 1,
        })}
      >
        <Box sx={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 1, flexWrap: 'wrap' }}>
          <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, minWidth: 0, flexWrap: 'wrap' }}>
            <StepCategoryIcon category="code" />
            <Typography
              variant="labelSmall"
              component="span"
              sx={(theme: Theme) => ({ fontWeight: 600, color: theme.vars.palette.role.text })}
            >
              {t('features.chatMessages.codeNodeTitle', 'Code node: {{name}}', { name: group.nodeId })}
            </Typography>
            <Typography
              variant="labelSmall"
              component="span"
              sx={(theme: Theme) => ({
                px: 1,
                py: 0.5,
                borderRadius: theme.vars.shape.radiusSm,
                backgroundColor: `color-mix(in srgb, ${theme.vars.palette.role.textMuted} 11%, transparent)`,
                color: theme.vars.palette.role.textMuted,
                fontVariantNumeric: 'tabular-nums',
              })}
            >
              {group.durationLabel ? `${group.language} · ${group.durationLabel}` : group.language}
            </Typography>
            <Typography
              variant="labelSmall"
              component="span"
              data-testid="chat-code-node-status"
              sx={(theme: Theme) => ({
                px: 1,
                py: 0.5,
                borderRadius: theme.vars.shape.radiusSm,
                backgroundColor: statusBadgeBg(theme, group.status),
                color: statusBadgeColor(theme, group.status),
                fontWeight: 500,
              })}
            >
              {statusBadgeLabel(group.status)}
            </Typography>
          </Box>
          <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, flexShrink: 0 }}>
            {group.stateDelta && (
              <Typography
                variant="labelSmall"
                component="span"
                sx={(theme: Theme) => ({
                  px: 1,
                  py: 0.5,
                  borderRadius: theme.vars.shape.radiusSm,
                  backgroundColor: `color-mix(in srgb, ${theme.vars.palette.role.textMuted} 11%, transparent)`,
                  color: theme.vars.palette.role.textMuted,
                  fontVariantNumeric: 'tabular-nums',
                })}
              >
                {group.stateDelta}
              </Typography>
            )}
            <Box
              component="button"
              type="button"
              data-testid="chat-code-node-view-details"
              onClick={() => setModalOpen(true)}
              sx={(theme: Theme) => ({
                border: 'none',
                background: 'transparent',
                p: 0,
                cursor: 'pointer',
                color: theme.vars.palette.role.textMuted,
                fontFamily: theme.typography.fontFamily,
                fontSize: theme.typography.labelSmall.fontSize,
                fontWeight: 500,
                '&:hover': { color: theme.vars.palette.role.signal, textDecoration: 'underline' },
              })}
            >
              {t('features.chatMessages.viewDetails', 'View details')}
            </Box>
          </Box>
        </Box>

        {group.status === 'failed' && group.errorMessage && (
          <Box
            role="alert"
            data-testid="chat-code-node-error"
            sx={(theme: Theme) => ({
              px: 1,
              py: 0.5,
              borderRadius: theme.vars.shape.radiusSm,
              backgroundColor: `color-mix(in srgb, ${theme.vars.palette.role.danger} 13%, transparent)`,
              color: theme.vars.palette.role.danger,
              fontSize: theme.typography.bodySmall.fontSize,
              wordBreak: 'break-word',
            })}
          >
            {group.errorMessage}
          </Box>
        )}

        {preview && (
          <Box
            component="pre"
            data-testid="chat-code-node-preview"
            sx={(theme: Theme) => ({
              m: 0,
              px: 1,
              py: 1,
              borderRadius: theme.vars.shape.radiusSm,
              border: `1px solid ${theme.vars.palette.role.border}`,
              backgroundColor: theme.vars.palette.role.codeBg,
              color: theme.vars.palette.role.codeText,
              fontSize: theme.typography.bodySmall.fontSize,
              lineHeight: 1.5,
              overflowX: 'auto',
              whiteSpace: 'pre-wrap',
              wordBreak: 'break-word',
            })}
          >
            {preview.text}
          </Box>
        )}
      </Box>

      {modalOpen && (
        <ToolModalErrorBoundary onClose={handleClose}>
          <Suspense fallback={null}>
            <LazyToolModal open={modalOpen} onClose={handleClose} toolAction={modalAction} />
          </Suspense>
        </ToolModalErrorBoundary>
      )}
    </>
  );
}
