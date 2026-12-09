import { useMemo, type ReactNode } from 'react';

import Box from '@mui/material/Box';
import type { Theme } from '@mui/material/styles';

import type { PipelineStateMeta } from '../../lib/pipelineStateView';
import { PipelineStateTree } from './PipelineStateTree';

export interface PipelineJsonAnswerCardProps {
  readonly value: Readonly<Record<string, unknown>> | readonly unknown[];
  readonly writers?: Readonly<Record<string, string>> | undefined;
  readonly stateMeta?: PipelineStateMeta | undefined;
  readonly isHydrating?: boolean | undefined;
}

/**
 * Pure-JSON pipeline final answer card rendered in place of raw Markdown
 * JSON when a pipeline finishes without prose.
 */
export function PipelineJsonAnswerCard({ value, writers, stateMeta, isHydrating }: PipelineJsonAnswerCardProps): ReactNode {
  const normalizedState = useMemo<Readonly<Record<string, unknown>>>(
    () => (Array.isArray(value) ? { items: value } : (value as Readonly<Record<string, unknown>>)),
    [value],
  );

  return (
    <Box
      data-testid="chat-pipeline-json-answer"
      sx={(theme: Theme) => ({
        width: '100%',
        borderRadius: theme.vars.shape.radiusMd,
        border: `1px solid ${theme.vars.palette.role.border}`,
        backgroundColor: theme.vars.palette.role.elevated,
        p: 1.5,
        boxSizing: 'border-box',
      })}
    >
      <PipelineStateTree state={normalizedState} writers={writers} stateMeta={stateMeta} isHydrating={isHydrating} />
    </Box>
  );
}
