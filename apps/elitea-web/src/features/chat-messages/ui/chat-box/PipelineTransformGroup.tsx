import { lazy, Suspense, useCallback, useState, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import type { ToolActionDraft } from '@/entities/message/lib/toolActions';
import { t } from '@/shared/i18n';

import type { PipelineTransformItem } from '../../lib/pipelineTimelineItems';
import { formatActionsDuration } from '../../lib/stepCategory';
import { ToolModalErrorBoundary } from '../ActionView';

const LazyToolModal = lazy(() => import('../ToolModal').then((module) => ({ default: module.ToolModal })));

function TransformInlineRow({
  item,
  onInspect,
  compact = false,
}: {
  readonly item: PipelineTransformItem;
  readonly onInspect: (action: ToolActionDraft) => void;
  readonly compact?: boolean;
}): ReactNode {
  const { summary } = item;
  return (
    <Box
      data-testid={compact ? 'chat-pipeline-transform-subrow' : 'chat-pipeline-transform-row'}
      sx={(theme: Theme) => ({
        px: compact ? 0 : 1.5,
        py: compact ? 0.5 : 1,
        ...(compact
          ? {}
          : {
              borderRadius: theme.vars.shape.radiusSm,
              border: `1px solid ${theme.vars.palette.role.border}`,
              backgroundColor: `color-mix(in srgb, ${theme.vars.palette.role.surface} 45%, transparent)`,
            }),
        display: 'flex',
        alignItems: 'center',
        justifyContent: 'space-between',
        gap: 1,
      })}
    >
      <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, minWidth: 0, flex: 1 }}>
        <Typography
          variant="labelSmall"
          component="span"
          sx={(theme: Theme) => ({
            px: 1,
            py: 0.5,
            borderRadius: theme.vars.shape.radiusSm,
            backgroundColor: `color-mix(in srgb, ${theme.vars.palette.role.textMuted} 11%, transparent)`,
            color: theme.vars.palette.role.textMuted,
            flexShrink: 0,
          })}
        >
          {item.nodeType}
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
        {summary.detail && (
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
            {`· ${summary.detail}`}
          </Typography>
        )}
      </Box>
      <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, flexShrink: 0 }}>
        {summary.stateDelta && (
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
            {summary.stateDelta}
          </Typography>
        )}
        {summary.durationLabel && (
          <Typography
            variant="labelSmall"
            component="span"
            sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted, fontVariantNumeric: 'tabular-nums' })}
          >
            {summary.durationLabel}
          </Typography>
        )}
        <Box
          component="button"
          type="button"
          data-testid="chat-pipeline-transform-view-details"
          onClick={() => onInspect(item.action)}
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
  );
}

/**
 * Renders `StateModifier` / `SplitOut` / `Aggregate` in-place chronological
 * transform rows: standalone single steps stay inline, while 2+ adjacent
 * transform steps collapse inside a native `<details>` group.
 */
export function PipelineTransformGroup({ items }: { readonly items: readonly PipelineTransformItem[] }): ReactNode {
  const [inspected, setInspected] = useState<ToolActionDraft | undefined>(undefined);
  const handleClose = useCallback(() => setInspected(undefined), []);

  if (items.length === 0) return null;

  const totalDuration = formatActionsDuration(items.map((item) => item.action), false);
  const summaryNames = items.map((x) => `${x.nodeType}: ${x.summary.nodeId}`).join(' · ');

  return (
    <>
      {items.length === 1 ? (
        <TransformInlineRow item={items[0]!} onInspect={setInspected} />
      ) : (
        <Box
          data-testid="chat-pipeline-transform-group"
          sx={(theme: Theme) => ({
            px: 1.5,
            py: 0.5,
            borderRadius: theme.vars.shape.radiusSm,
            border: `1px solid ${theme.vars.palette.role.border}`,
            backgroundColor: `color-mix(in srgb, ${theme.vars.palette.role.surface} 45%, transparent)`,
          })}
        >
          <Box
            component="details"
            sx={(theme: Theme) => ({
              '& > summary': { listStyle: 'none', cursor: 'pointer' },
              '& > summary::-webkit-details-marker': { display: 'none' },
              '&::details-content': { contain: 'layout' },
              '&[open] > summary .transform-chevron': { transform: 'rotate(90deg)' },
              '& .transform-chevron': { transition: 'transform 160ms ease', color: theme.vars.palette.role.textMuted },
            })}
          >
            <Box
              component="summary"
              sx={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 1, minWidth: 0 }}
            >
              <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, minWidth: 0, flex: 1 }}>
                <Box component="span" className="transform-chevron" aria-hidden="true" sx={{ display: 'inline-flex' }}>
                  <svg width={13} height={13} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2">
                    <polyline points="9 18 15 12 9 6" />
                  </svg>
                </Box>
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
                  {t('features.chatMessages.transformGroupSummary', 'Transforms ({{count}} steps) · {{names}}', {
                    count: items.length,
                    names: summaryNames,
                  })}
                </Typography>
              </Box>
              <Typography
                variant="labelSmall"
                component="span"
                sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted, fontVariantNumeric: 'tabular-nums', flexShrink: 0 })}
              >
                {totalDuration}
              </Typography>
            </Box>
            <Box
              sx={(theme: Theme) => ({
                mt: 1,
                ml: 2,
                pl: 1.5,
                borderLeft: `1px solid ${theme.vars.palette.role.border}`,
                display: 'flex',
                flexDirection: 'column',
                gap: 0.5,
              })}
            >
              {items.map((item) => (
                <TransformInlineRow key={item.id} item={item} onInspect={setInspected} compact />
              ))}
            </Box>
          </Box>
        </Box>
      )}

      {inspected && (
        <ToolModalErrorBoundary onClose={handleClose}>
          <Suspense fallback={null}>
            <LazyToolModal open onClose={handleClose} toolAction={inspected} />
          </Suspense>
        </ToolModalErrorBoundary>
      )}
    </>
  );
}
