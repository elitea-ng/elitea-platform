import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import {
  buildStateEntries,
  defineSafeProp,
  truncateStatePreview,
  visibleStateKeyCount,
  type PipelineStateMeta,
} from '../../lib/pipelineStateView';

const INITIAL_VISIBLE_ROWS = 50;
const RAW_JSON_MAX_CHARS = 128 * 1024;

export interface PipelineStateTreeProps {
  readonly state: Readonly<Record<string, unknown>>;
  readonly writers?: Readonly<Record<string, string>> | undefined;
  readonly stateMeta?: PipelineStateMeta | undefined;
  readonly title?: string | undefined;
  readonly defaultShowInternal?: boolean | undefined;
  readonly isHydrating?: boolean | undefined;
}

function formatScalarOrJson(value: unknown): string {
  if (typeof value === 'string') return truncateStatePreview(value);
  try {
    return truncateStatePreview(JSON.stringify(value) ?? '');
  } catch {
    return truncateStatePreview(String(value));
  }
}

function serializeEntriesSafely(entries: ReturnType<typeof buildStateEntries>): string {
  const out: Record<string, unknown> = {};
  for (const entry of entries) {
    defineSafeProp(out, entry.key, entry.value);
  }
  try {
    return truncateStatePreview(JSON.stringify(out, null, 2) ?? '{}', RAW_JSON_MAX_CHARS);
  } catch {
    return '{}';
  }
}

/**
 * Shared structured JSON state inspector with `Tree | Raw JSON` mode,
 * `Show internal keys` toggle (default OFF), bounded pagination, and `Copy JSON`.
 */
export function PipelineStateTree({
  state,
  writers,
  stateMeta,
  title,
  defaultShowInternal = false,
  isHydrating = false,
}: PipelineStateTreeProps): ReactNode {
  const [mode, setMode] = useState<'tree' | 'raw'>('tree');
  const [showInternal, setShowInternal] = useState(defaultShowInternal);
  const [copied, setCopied] = useState(false);
  const [visibleLimit, setVisibleLimit] = useState(INITIAL_VISIBLE_ROWS);
  const copyTimerRef = useRef<number | undefined>(undefined);

  useEffect(() => () => {
    if (copyTimerRef.current !== undefined) window.clearTimeout(copyTimerRef.current);
  }, []);

  const entries = useMemo(
    () => buildStateEntries(state, writers ?? stateMeta?.writers, showInternal, stateMeta?.stateTypes, stateMeta?.internalKeys),
    [state, writers, stateMeta?.writers, stateMeta?.stateTypes, stateMeta?.internalKeys, showInternal],
  );
  const rawJsonText = useMemo(
    () => (mode === 'raw' ? serializeEntriesSafely(entries) : ''),
    [entries, mode],
  );
  const visibleCount = useMemo(() => visibleStateKeyCount(state, stateMeta), [state, stateMeta]);
  const visibleEntries = useMemo(() => entries.slice(0, visibleLimit), [entries, visibleLimit]);
  const hiddenRowCount = Math.max(0, entries.length - visibleEntries.length);

  const handleCopy = useCallback(() => {
    const text = serializeEntriesSafely(entries);
    if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
      void navigator.clipboard.writeText(text).catch(() => undefined);
    }
    setCopied(true);
    if (copyTimerRef.current !== undefined) window.clearTimeout(copyTimerRef.current);
    copyTimerRef.current = window.setTimeout(() => {
      copyTimerRef.current = undefined;
      setCopied(false);
    }, 1500);
  }, [entries]);

  const heading = title ?? t('features.chatMessages.pipelineStateHeading', 'Final Pipeline State JSON ({{count}} keys)', {
    count: showInternal ? Math.max(entries.length, (stateMeta?.keys?.length ?? 0)) : visibleCount,
  });

  return (
    <Box data-testid="chat-pipeline-state-tree" sx={{ display: 'flex', flexDirection: 'column', gap: 1, width: '100%' }}>
      <Box sx={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 1, flexWrap: 'wrap' }}>
        <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, flexWrap: 'wrap' }}>
          <Typography variant="labelSmall" sx={(theme: Theme) => ({ fontWeight: 600, color: theme.vars.palette.role.text })}>
            {heading}
          </Typography>
          {stateMeta?.truncated && (
            <Typography
              variant="labelSmall"
              component="span"
              sx={(theme: Theme) => ({
                px: 0.5,
                borderRadius: theme.vars.shape.radiusSm,
                backgroundColor: `color-mix(in srgb, ${theme.vars.palette.role.warning} 14%, transparent)`,
                color: theme.vars.palette.role.warning,
              })}
            >
              {t('features.chatMessages.pipelineStateTruncated', 'truncated')}
            </Typography>
          )}
        </Box>
        <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, flexWrap: 'wrap' }}>
          <Box
            sx={(theme: Theme) => ({
              display: 'inline-flex',
              borderRadius: theme.vars.shape.radiusSm,
              border: `1px solid ${theme.vars.palette.role.border}`,
              overflow: 'hidden',
            })}
          >
            {(['tree', 'raw'] as const).map((item, idx) => (
              <Box
                key={item}
                component="button"
                type="button"
                data-testid={`chat-pipeline-state-mode-${item}`}
                aria-pressed={mode === item}
                onClick={() => setMode(item)}
                sx={(theme: Theme) => ({
                  px: 1,
                  py: 0.5,
                  border: 'none',
                  borderLeft: idx > 0 ? `1px solid ${theme.vars.palette.role.border}` : 'none',
                  backgroundColor: mode === item ? theme.vars.palette.role.selected : 'transparent',
                  color: mode === item ? theme.vars.palette.role.text : theme.vars.palette.role.textMuted,
                  fontFamily: theme.typography.fontFamily,
                  fontSize: theme.typography.labelSmall.fontSize,
                  fontWeight: mode === item ? 600 : 400,
                  cursor: 'pointer',
                })}
              >
                {item === 'tree'
                  ? t('features.chatMessages.pipelineStateTreeMode', 'Tree')
                  : t('features.chatMessages.pipelineStateRawMode', 'Raw JSON')}
              </Box>
            ))}
          </Box>
          <Box
            component="button"
            type="button"
            data-testid="chat-pipeline-state-toggle-internal"
            aria-pressed={showInternal}
            onClick={() => setShowInternal((prev) => !prev)}
            sx={(theme: Theme) => ({
              px: 1,
              py: 0.5,
              borderRadius: theme.vars.shape.radiusSm,
              border: `1px solid ${theme.vars.palette.role.border}`,
              backgroundColor: theme.vars.palette.role.surface,
              color: theme.vars.palette.role.text,
              fontFamily: theme.typography.fontFamily,
              fontSize: theme.typography.labelSmall.fontSize,
              cursor: 'pointer',
              '&:hover': { backgroundColor: theme.vars.palette.role.hover },
            })}
          >
            {showInternal
              ? t('features.chatMessages.pipelineStateHideInternal', 'Hide internal keys')
              : t('features.chatMessages.pipelineStateShowInternal', 'Show internal keys')}
          </Box>
          <Box
            component="button"
            type="button"
            data-testid="chat-pipeline-state-copy"
            onClick={handleCopy}
            sx={(theme: Theme) => ({
              px: 1,
              py: 0.5,
              borderRadius: theme.vars.shape.radiusSm,
              border: `1px solid ${theme.vars.palette.role.border}`,
              backgroundColor: theme.vars.palette.role.surface,
              color: theme.vars.palette.role.text,
              fontFamily: theme.typography.fontFamily,
              fontSize: theme.typography.labelSmall.fontSize,
              cursor: 'pointer',
              '&:hover': { backgroundColor: theme.vars.palette.role.hover },
            })}
          >
            {copied
              ? t('features.chatMessages.pipelineStateCopied', 'Copied')
              : t('features.chatMessages.pipelineStateCopy', 'Copy JSON')}
          </Box>
        </Box>
      </Box>

      {isHydrating && entries.length === 0 ? (
        <Typography variant="bodySmall" sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted })}>
          {t('features.chatMessages.pipelineStateLoading', 'Loading pipeline state…')}
        </Typography>
      ) : entries.length === 0 ? (
        <Typography variant="bodySmall" sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted })}>
          {t('features.chatMessages.pipelineStateEmpty', 'No state keys recorded yet.')}
        </Typography>
      ) : mode === 'raw' ? (
        <Box
          component="pre"
          data-testid="chat-pipeline-state-raw-json"
          sx={(theme: Theme) => ({
            m: 0,
            p: 1.5,
            borderRadius: theme.vars.shape.radiusSm,
            border: `1px solid ${theme.vars.palette.role.border}`,
            backgroundColor: theme.vars.palette.role.codeBg,
            color: theme.vars.palette.role.codeText,
            fontSize: theme.typography.bodySmall.fontSize,
            lineHeight: 1.5,
            overflow: 'auto',
            maxHeight: 280,
          })}
        >
          {rawJsonText}
        </Box>
      ) : (
        <Box
          data-testid="chat-pipeline-state-rows"
          sx={(theme: Theme) => ({
            borderRadius: theme.vars.shape.radiusSm,
            border: `1px solid ${theme.vars.palette.role.border}`,
            backgroundColor: theme.vars.palette.role.surface,
            overflow: 'hidden',
          })}
        >
          {visibleEntries.map((entry, idx) => (
            <Box
              key={entry.key}
              data-testid="chat-pipeline-state-entry"
              data-state-key={entry.key}
              sx={(theme: Theme) => ({
                px: 1.5,
                py: 1,
                borderTop: idx > 0 ? `1px solid ${theme.vars.palette.role.border}` : 'none',
                display: 'flex',
                alignItems: 'flex-start',
                justifyContent: 'space-between',
                gap: 1.5,
              })}
            >
              <Box sx={{ minWidth: 0 }}>
                <Box sx={{ display: 'flex', alignItems: 'center', gap: 1, flexWrap: 'wrap' }}>
                  <Typography variant="labelSmall" component="span" sx={(theme: Theme) => ({ fontWeight: 600, color: theme.vars.palette.role.text })}>
                    {entry.key}
                  </Typography>
                  <Typography
                    variant="labelSmall"
                    component="span"
                    sx={(theme: Theme) => ({
                      px: 0.5,
                      borderRadius: theme.vars.shape.radiusSm,
                      backgroundColor: `color-mix(in srgb, ${theme.vars.palette.role.textMuted} 11%, transparent)`,
                      color: theme.vars.palette.role.textMuted,
                    })}
                  >
                    {entry.typeLabel}
                  </Typography>
                  {entry.internal && (
                    <Typography
                      variant="labelSmall"
                      component="span"
                      sx={(theme: Theme) => ({
                        px: 0.5,
                        borderRadius: theme.vars.shape.radiusSm,
                        backgroundColor: `color-mix(in srgb, ${theme.vars.palette.role.ai} 16%, transparent)`,
                        color: theme.vars.palette.role.aiText,
                      })}
                    >
                      {t('features.chatMessages.pipelineStateInternalTag', 'internal')}
                    </Typography>
                  )}
                </Box>
                {entry.writer && (
                  <Typography variant="labelSmall" component="div" sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted })}>
                    {t('features.chatMessages.pipelineStateWriter', 'writer: {{writer}}', { writer: entry.writer })}
                  </Typography>
                )}
              </Box>
              <Box
                component="pre"
                sx={(theme: Theme) => ({
                  m: 0,
                  maxWidth: '58%',
                  textAlign: 'right',
                  color: theme.vars.palette.role.text,
                  fontSize: theme.typography.bodySmall.fontSize,
                  whiteSpace: 'pre-wrap',
                  wordBreak: 'break-word',
                })}
              >
                {formatScalarOrJson(entry.value)}
              </Box>
            </Box>
          ))}
          {hiddenRowCount > 0 && (
            <Box
              component="button"
              type="button"
              data-testid="chat-pipeline-state-show-more"
              onClick={() => setVisibleLimit((prev) => prev + INITIAL_VISIBLE_ROWS)}
              sx={(theme: Theme) => ({
                width: '100%',
                px: 1.5,
                py: 0.5,
                border: 'none',
                borderTop: `1px solid ${theme.vars.palette.role.border}`,
                backgroundColor: theme.vars.palette.role.bg,
                color: theme.vars.palette.role.signal,
                fontFamily: theme.typography.fontFamily,
                fontSize: theme.typography.labelSmall.fontSize,
                fontWeight: 500,
                cursor: 'pointer',
                textAlign: 'left',
              })}
            >
              {t('features.chatMessages.pipelineStateShowMore', 'Show more ({{count}} remaining)', { count: hiddenRowCount })}
            </Box>
          )}
        </Box>
      )}
    </Box>
  );
}
