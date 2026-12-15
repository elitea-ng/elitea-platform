import type { BlockedNotice } from '@elitea/client-core/stream';

import type { ToolActionDraft } from '@/entities/message/lib/toolActions';

import type { PipelineStateMeta } from './pipelineStateView';

export interface BriefTraceStepRef {
  readonly traceStepId: number;
  readonly traceMessageGroupId: number;
}

export type ExecutionRunStatus = 'running' | 'stopping' | 'needs_you' | 'failed' | 'stopped' | 'completed';

export interface ExecutionRunStep {
  readonly id: string;
  /** `waiting`: the node a paused run waits at (#3544). */
  readonly kind: 'thought' | 'tool' | 'child_call' | 'message_out' | 'waiting';
  readonly name: string;
  readonly status: string;
  readonly isError?: boolean | undefined;
  readonly summaryText: string;
  readonly childRunId?: string | undefined;
  readonly toolInputs?: unknown;
  readonly toolOutputs?: unknown;
  readonly toolMeta?: Record<string, unknown> | undefined;
  readonly traceStepId?: number | undefined;
  readonly traceMessageGroupId?: number | undefined;
  readonly durationLabel?: string | undefined;
  /** A refused tool call's notice (ADR-0058 E6.3), shown on its row. */
  readonly blockedNotice?: BlockedNotice | undefined;
}

export interface ExecutionRunNode {
  readonly id: string;
  readonly parentId: string | null;
  readonly tier: number;
  readonly name: string;
  readonly targetCallId?: string | undefined;
  readonly kindLabel: string;
  readonly isTemporary: boolean;
  readonly dagCacheHit: boolean;
  readonly isPipeline: boolean;
  readonly inPipelineSubtree: boolean;
  readonly isMapGroup?: boolean | undefined;
  readonly mapGroupKey?: string | undefined;
  readonly status: ExecutionRunStatus;
  readonly parallelGroup?: string | undefined;
  readonly model?: string | undefined;
  readonly duration: string;
  readonly startedAtMs?: number | undefined;
  readonly stepsCount: number;
  readonly tokensLabel?: string | undefined;
  readonly brief: string;
  readonly briefTraceStep?: BriefTraceStepRef | undefined;
  readonly messageId: string;
  readonly guardrailsCount: number;
  readonly steerable: boolean;
  readonly steps: readonly ExecutionRunStep[];
  readonly rawActions?: readonly ToolActionDraft[] | undefined;
  readonly pipelineState?: Readonly<Record<string, unknown>> | undefined;
  readonly pipelineStateMeta?: PipelineStateMeta | undefined;
  readonly pipelineStateWriters?: Readonly<Record<string, string>> | undefined;
  readonly pendingInterrupts?: readonly Record<string, unknown>[] | undefined;
}

export interface BuildTranscriptRunsOptions {
  readonly isPipelineConversation?: boolean | undefined;
  readonly isStopping?: boolean | undefined;
  readonly assistantName?: string | undefined;
}

export interface RunCounts {
  readonly running: number;
  readonly needsYou: number;
  readonly failed: number;
  readonly completed: number;
  readonly total: number;
}
