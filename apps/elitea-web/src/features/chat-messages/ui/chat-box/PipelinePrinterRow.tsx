import { lazy, Suspense, useCallback, useState, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import type { ToolActionDraft } from '@/entities/message/lib/toolActions';
import { t } from '@/shared/i18n';

import type { PipelineNodeSummary } from '../../lib/stepNodeCategory';
import { ToolModalErrorBoundary } from '../ActionView';
import { StepCategoryIcon } from './StepCategoryIcon';

const LazyToolModal = lazy(() => import('../ToolModal').then((module) => ({ default: module.ToolModal })));

export interface PipelinePrinterRowProps {
  readonly action: ToolActionDraft;
  readonly summary: PipelineNodeSummary;
}

/** Calm V4 row for pipeline `Printer` nodes (`Paused for reply` when `transition !== 'END'`, otherwise `Printed`). */
export function PipelinePrinterRow({ action, summary }: PipelinePrinterRowProps): ReactNode {
  const [modalOpen, setModalOpen] = useState(false);
  const handleClose = useCallback(() => setModalOpen(false), []);

  const isPaused = Boolean(summary.targetBranch && summary.targetBranch !== 'END');
  const badgeLabel = isPaused
    ? t('features.chatMessages.printerPausedForReply', 'Paused for reply')
    : t('features.chatMessages.printerPrinted', 'Printed');

  return (
    <>
      <Box
        data-testid="chat-pipeline-printer-row"
        sx={(theme: Theme) => ({
          px: 1.5,
          py: 0.75,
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
          <StepCategoryIcon category="printer" />
          <Typography
            variant="labelSmall"
            component="span"
            sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted, flexShrink: 0 })}
          >
            {t('features.chatMessages.printerPrefix', 'Printer:')}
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
            {summary.nodeId}
          </Typography>
          <Typography
            variant="labelSmall"
            component="span"
            data-testid="chat-pipeline-printer-status"
            sx={(theme: Theme) => ({
              px: 1,
              py: 0.25,
              borderRadius: theme.vars.shape.radiusSm,
              backgroundColor: isPaused
                ? `color-mix(in srgb, ${theme.vars.palette.role.warning} 14%, transparent)`
                : `color-mix(in srgb, ${theme.vars.palette.role.success} 13%, transparent)`,
              color: isPaused ? theme.vars.palette.role.warning : theme.vars.palette.role.success,
              flexShrink: 0,
            })}
          >
            {badgeLabel}
          </Typography>
          {isPaused && summary.targetBranch && (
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
              {`→ ${summary.targetBranch}`}
            </Typography>
          )}
        </Box>
        <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, flexShrink: 0 }}>
          {summary.durationLabel && (
            <Typography
              variant="labelSmall"
              component="span"
              sx={(theme: Theme) => ({
                color: theme.vars.palette.role.textMuted,
                fontVariantNumeric: 'tabular-nums',
              })}
            >
              {summary.durationLabel}
            </Typography>
          )}
          <Box
            component="button"
            type="button"
            data-testid="chat-pipeline-printer-view-details"
            onClick={() => setModalOpen(true)}
            sx={(theme: Theme) => ({
              border: 'none',
              background: 'transparent',
              p: 0,
              cursor: 'pointer',
              color: theme.vars.palette.role.textMuted,
              fontFamily: theme.typography.fontFamily,
              fontSize: theme.typography.labelSmall.fontSize,
              '&:hover': { color: theme.vars.palette.role.signal, textDecoration: 'underline' },
            })}
          >
            {t('features.chatMessages.viewDetails', 'View details')}
          </Box>
        </Box>
      </Box>
      {modalOpen && (
        <ToolModalErrorBoundary onClose={handleClose}>
          <Suspense fallback={null}>
            <LazyToolModal open={modalOpen} onClose={handleClose} toolAction={action} />
          </Suspense>
        </ToolModalErrorBoundary>
      )}
    </>
  );
}
