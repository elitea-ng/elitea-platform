import type { BlockedNotice } from '@elitea/client-core/stream';

export type ExecutionRunStatus = 'running' | 'needs_you' | 'failed' | 'stopped' | 'completed';

export interface ExecutionRunStep {
  readonly id: string;
  readonly kind: 'thought' | 'tool' | 'child_call' | 'message_out';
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
  readonly kindLabel: string;
  readonly isTemporary: boolean;
  readonly dagCacheHit: boolean;
  readonly status: ExecutionRunStatus;
  readonly parallelGroup?: string | undefined;
  readonly model?: string | undefined;
  readonly duration: string;
  readonly startedAtMs?: number | undefined;
  readonly stepsCount: number;
  readonly tokensLabel?: string | undefined;
  readonly brief: string;
  readonly messageId: string;
  readonly guardrailsCount: number;
  readonly steerable: boolean;
  readonly steps: readonly ExecutionRunStep[];
}

export interface RunCounts {
  readonly running: number;
  readonly needsYou: number;
  readonly failed: number;
  readonly completed: number;
  readonly total: number;
}
