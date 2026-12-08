import { useCallback, useMemo, useState, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { buildStateEntries, visibleStateKeyCount } from '../../lib/pipelineStateView';

export interface PipelineStateTreeProps {
  readonly state: Readonly<Record<string, unknown>>;
  readonly writers?: Readonly<Record<string, string>> | undefined;
  readonly title?: string | undefined;
  readonly defaultShowInternal?: boolean | undefined;
}

function formatScalarOrJson(value: unknown): string {
  if (typeof value === 'string') return value;
  try {
    return JSON.stringify(value) ?? '';
  } catch {
    return String(value);
  }
}

/**
 * Shared structured JSON state inspector with `Tree | Raw JSON` mode,
 * `Show internal keys` toggle (default OFF), and `Copy JSON`.
 */
export function PipelineStateTree({
  state,
  writers,
  title,
  defaultShowInternal = false,
}: PipelineStateTreeProps): ReactNode {
  const [mode, setMode] = useState<'tree' | 'raw'>('tree');
  const [showInternal, setShowInternal] = useState(defaultShowInternal);
  const [copied, setCopied] = useState(false);

  const entries = useMemo(
    () => buildStateEntries(state, writers, showInternal),
    [state, writers, showInternal],
  );
  const visibleObject = useMemo(() => {
    const out: Record<string, unknown> = {};
    for (const entry of entries) {
      out[entry.key] = entry.value;
    }
    return out;
  }, [entries]);
  const rawJsonText = useMemo(() => JSON.stringify(visibleObject, null, 2), [visibleObject]);
  const visibleCount = useMemo(() => visibleStateKeyCount(state), [state]);

  const handleCopy = useCallback(() => {
    if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
      void navigator.clipboard.writeText(rawJsonText).catch(() => undefined);
    }
    setCopied(true);
    window.setTimeout(() => setCopied(false), 1500);
  }, [rawJsonText]);

  const heading = title ?? t('features.chatMessages.pipelineStateHeading', 'Final Pipeline State JSON ({{count}} keys)', {
    count: showInternal ? entries.length : visibleCount,
  });

  return (
    <Box data-testid="chat-pipeline-state-tree" sx={{ display: 'flex', flexDirection: 'column', gap: 1, width: '100%' }}>
      <Box sx={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 1, flexWrap: 'wrap' }}>
        <Typography variant="labelSmall" sx={(theme: Theme) => ({ fontWeight: 600, color: theme.vars.palette.role.text })}>
          {heading}
        </Typography>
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

      {entries.length === 0 ? (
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
          {entries.map((entry, idx) => (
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
        </Box>
      )}
    </Box>
  );
}
