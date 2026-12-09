import type { ToolCallStepWire } from './wire';

const PIPELINE_TRACE_META_KEYS = [
  'node_type',
  'language',
  'code_lifecycle_v1',
  'code_result_v1',
  'pipeline_node_v1',
  'fanout_summary_v1',
  'pipeline_state_v1',
  'is_pipeline',
  'finish_reason',
] as const;

function applyPipelineTraceMeta(
  out: Record<string, unknown>,
  step: ToolCallStepWire,
  nestedMeta: Readonly<Record<string, unknown>>,
  meta: Readonly<Record<string, unknown>>,
): void {
  const stepRecord = step as unknown as Record<string, unknown>;
  for (const key of PIPELINE_TRACE_META_KEYS) {
    const value = nestedMeta[key] ?? meta[key] ?? stepRecord[key];
    if (value !== undefined) {
      out[key] = value;
    }
  }
}

/**
 * Extracts semantic and V4 pipeline/Code metadata fields from a persisted or
 * reconstructed `ToolCallStepWire` so F5 reload matches live SSE frames.
 */
export function extractSemanticToolMeta(step: ToolCallStepWire): Record<string, unknown> {
  const toolMeta = step.tool_meta ?? {};
  const nestedMeta = toolMeta.metadata ?? {};
  const meta = step.metadata ?? {};
  const out: Record<string, unknown> = {
    agent_type: toolMeta.agent_type ?? nestedMeta.agent_type ?? meta.agent_type,
  };
  if (toolMeta.display_target !== undefined) out.display_target = toolMeta.display_target;
  if (toolMeta.loaded_skill !== undefined) out.loaded_skill = toolMeta.loaded_skill;
  const fanout = nestedMeta.fanout_v1 ?? meta.fanout_v1;
  if (fanout !== undefined) out.fanout_v1 = fanout;
  if (step.pause) out.pause = step.pause;
  applyPipelineTraceMeta(out, step, nestedMeta, meta);
  return out;
}

/** Resolves action `type` from `toolMeta`, matching live `agent_fanout_member` frames on reload. */
export function resolveFanoutMemberActionType(
  toolMeta: Readonly<Record<string, unknown>>,
  fallback: string,
): string {
  if (toolMeta['node_type'] === 'fanout_member') {
    const fanout = toolMeta['fanout_v1'] as Readonly<Record<string, unknown>> | undefined;
    if (fanout?.['kind'] === 'map') return 'map';
    if (fanout?.['kind'] === 'parallel') return 'parallel';
  }
  return fallback;
}
