import { useCallback, useState, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import Collapse from '@mui/material/Collapse';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { formatActionsDuration } from '../../lib/stepCategory';
import { useModelDisplayName } from '../../model/modelDisplayName';
import { useTraceStepDetail } from '../../model/traceStepDetail';
import { calmPlainThoughtBodySx } from './CalmActivity.styles';

interface ThoughtBurstAction {
  readonly id?: string | undefined;
  readonly type?: string | undefined;
  readonly name?: string | undefined;
  readonly content?: string | undefined;
  readonly thinking?: unknown;
  readonly status?: string | undefined;
  readonly isError?: boolean | undefined;
  readonly timestamp?: string | undefined;
  readonly created_at?: unknown;
  readonly ended_at?: unknown;
  readonly traceStepId?: number | undefined;
  readonly traceMessageGroupId?: number | undefined;
  readonly toolMeta?: Readonly<Record<string, unknown>> | undefined;
}

export interface ThoughtBurstRowProps {
  readonly action: ThoughtBurstAction;
  readonly isStreaming?: boolean;
  readonly liveNowMs?: number | undefined;
  readonly defaultExpanded?: boolean;
}

/** The model the step ran on, as the step reports it (issue 3913). */
function stepModelId(action: ThoughtBurstAction): string | undefined {
  for (const key of ['ls_model_name', 'model_name'] as const) {
    const value = action.toolMeta?.[key];
    if (typeof value === 'string' && value.trim() !== '') return value;
  }
  return undefined;
}

function resolveInlineThoughtText(action: ThoughtBurstAction): string {
  const rawThinking = typeof action.thinking === 'string' ? action.thinking.trim() : '';
  if (rawThinking) return rawThinking;
  return typeof action.content === 'string' ? action.content.trim() : '';
}

/**
 * Calm collapsed model reasoning burst (`› Thought for Ns`).
 * Expands inline plain text (hydrating persisted rows lazily via `useTraceStepDetail` on click)
 * without purple icons, redundant step subtitles, or JSON inspection chrome.
 */
export function ThoughtBurstRow({
  action,
  isStreaming = false,
  liveNowMs,
  defaultExpanded = false,
}: ThoughtBurstRowProps): ReactNode {
  const [expanded, setExpanded] = useState(defaultExpanded);
  const inlineText = resolveInlineThoughtText(action);
  const needsHydration = expanded && inlineText === '' && action.traceStepId !== undefined;
  const traceIdentity =
    action.traceStepId !== undefined
      ? {
          traceStepId: action.traceStepId,
          ...(action.traceMessageGroupId !== undefined ? { traceMessageGroupId: action.traceMessageGroupId } : {}),
        }
      : undefined;
  const detail = useTraceStepDetail(traceIdentity, needsHydration);

  const hydratedText = (detail?.thinking || detail?.text || detail?.output || '').trim();
  const displayText = inlineText || hydratedText;
  const isError = Boolean(action.isError || action.status === 'error');
  const durationLabel = formatActionsDuration([action], isStreaming && action.status === 'processing', liveNowMs);
  const model = useModelDisplayName(stepModelId(action));

  const handleToggle = useCallback(() => {
    setExpanded((prev) => !prev);
  }, []);

  return (
    <Box data-testid="chat-thought-burst" sx={{ display: 'flex', flexDirection: 'column', gap: 0.5, py: 0.5 }}>
      <Box
        component="button"
        type="button"
        aria-expanded={expanded}
        onClick={handleToggle}
        sx={(theme: Theme) => ({
          display: 'flex',
          alignItems: 'center',
          gap: 0.5,
          width: '100%',
          textAlign: 'left',
          border: 'none',
          background: 'transparent',
          px: 0.5,
          py: 0.5,
          borderRadius: theme.vars.shape.radiusSm,
          cursor: 'pointer',
          color: isError ? theme.vars.palette.role.danger : theme.vars.palette.role.textMuted,
          '&:hover': {
            backgroundColor: theme.vars.palette.role.hover,
            color: theme.vars.palette.role.text,
          },
        })}
      >
        <Box
          component="span"
          aria-hidden="true"
          sx={{
            display: 'inline-flex',
            alignItems: 'center',
            justifyContent: 'center',
            flexShrink: 0,
            transform: expanded ? 'rotate(90deg)' : 'rotate(0deg)',
            transition: 'transform 160ms ease',
          }}
        >
          <svg width={14} height={14} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
            <polyline points="9 18 15 12 9 6" />
          </svg>
        </Box>
        <Typography variant="bodySmall" component="span" sx={{ fontWeight: 500, fontVariantNumeric: 'tabular-nums' }}>
          {t('features.chatMessages.thoughtBurstFor', 'Thought for {{duration}}', { duration: durationLabel })}
        </Typography>
        {model !== undefined && (
          <Typography variant="bodySmall" component="span" data-testid="chat-thought-burst-model" sx={(theme: Theme) => ({ color: theme.vars.palette.role.textMuted, minWidth: 0, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' })}>
            {t('features.chatMessages.thoughtBurstModel', '· {{model}}', { model })}
          </Typography>
        )}
      </Box>
      <Collapse in={expanded}>
        <Box sx={calmPlainThoughtBodySx} data-testid="chat-thought-burst-body">
          {needsHydration && detail === undefined
            ? t('features.chatMessages.loadingThought', 'Loading reasoning...')
            : displayText || t('features.chatMessages.emptyThought', 'No reasoning text recorded.')}
        </Box>
      </Collapse>
    </Box>
  );
}
