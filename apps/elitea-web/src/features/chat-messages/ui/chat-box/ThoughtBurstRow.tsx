import { useCallback, useState, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import Collapse from '@mui/material/Collapse';
import type { Theme } from '@mui/material/styles';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';

import { formatActionsDuration } from '../../lib/stepCategory';
import { useTraceStepDetail } from '../../model/traceStepDetail';
import { calmPlainPreSx } from './CalmActivity.styles';
import { StepCategoryIcon } from './StepCategoryIcon';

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
}

export interface ThoughtBurstRowProps {
  readonly action: ThoughtBurstAction;
  readonly isStreaming?: boolean;
  readonly liveNowMs?: number | undefined;
  readonly defaultExpanded?: boolean;
}

function resolveInlineThoughtText(action: ThoughtBurstAction): string {
  const rawThinking = typeof action.thinking === 'string' ? action.thinking.trim() : '';
  if (rawThinking) return rawThinking;
  return typeof action.content === 'string' ? action.content.trim() : '';
}

function isGenericStepName(name: string | undefined): boolean {
  if (!name) return true;
  const normalized = name.trim().toLowerCase();
  return normalized === '' || normalized === 'llm' || normalized === 'thinking_step' || normalized === 'summary';
}

/**
 * Calm collapsed model reasoning burst (`Thought for Ns`).
 * Expands inline plain text (hydrating persisted rows lazily via `useTraceStepDetail` on click)
 * without JSON inspection chrome.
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

  const handleToggle = useCallback(() => {
    setExpanded((prev) => !prev);
  }, []);

  return (
    <Box data-testid="chat-thought-burst" sx={{ display: 'flex', flexDirection: 'column', gap: 0.5 }}>
      <Box
        component="button"
        type="button"
        aria-expanded={expanded}
        onClick={handleToggle}
        sx={(theme: Theme) => ({
          display: 'flex',
          alignItems: 'center',
          gap: 1,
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
        <StepCategoryIcon category="thought" />
        <Typography variant="bodySmall" component="span" sx={{ fontWeight: 500 }}>
          {t('features.chatMessages.thoughtBurstFor', 'Thought for {{duration}}', { duration: durationLabel })}
        </Typography>
        {!isGenericStepName(action.name) && (
          <Typography
            variant="labelSmall"
            component="span"
            sx={(theme: Theme) => ({ color: theme.vars.palette.role.textDisabled })}
          >
            {action.name}
          </Typography>
        )}
        <Typography
          variant="labelSmall"
          component="span"
          sx={(theme: Theme) => ({ ml: 'auto', color: theme.vars.palette.role.textDisabled })}
        >
          {expanded ? '▾' : '▸'}
        </Typography>
      </Box>
      <Collapse in={expanded}>
        <Box sx={calmPlainPreSx} data-testid="chat-thought-burst-body">
          {needsHydration && detail === undefined
            ? t('features.chatMessages.loadingThought', 'Loading reasoning...')
            : displayText || t('features.chatMessages.emptyThought', 'No reasoning text recorded.')}
        </Box>
      </Collapse>
    </Box>
  );
}
