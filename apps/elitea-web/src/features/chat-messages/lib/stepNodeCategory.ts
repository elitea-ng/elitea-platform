import type { ToolActionDraft } from '@/entities/message/lib/toolActions';

export type PipelineTransformKind = 'StateModifier' | 'SplitOut' | 'Aggregate';

export interface PipelineNodeSummary {
  readonly nodeType: string;
  readonly nodeId: string;
  readonly model?: string | undefined;
  readonly durationLabel?: string | undefined;
  readonly stateDelta?: string | undefined;
  readonly targetBranch?: string | undefined;
  readonly condition?: string | undefined;
  readonly detail?: string | undefined;
  readonly outputText?: string | undefined;
}

function asRecord(value: unknown): Record<string, unknown> | undefined {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined;
}

function text(value: unknown): string {
  return typeof value === 'string' ? value.trim() : '';
}

function pipelineNodeRecord(action: ToolActionDraft): Record<string, unknown> | undefined {
  return asRecord(action.toolMeta?.['pipeline_node_v1']);
}

function actionNodeType(action: ToolActionDraft): string {
  const pn = pipelineNodeRecord(action);
  const raw = text(pn?.['node_type']) || text(action.toolMeta?.['node_type']);
  return raw.toLowerCase();
}

/**
 * Standalone `code-debug` export steps carry `code_debug_v1` (often alongside
 * `node_type: 'code'`) with no lifecycle or result payload of their own. Keep
 * them distinct so standalone debug-export rows still render unless folded into
 * a matching activation's Code node cluster.
 */
export function isCodeDebugOnlyAction(action: ToolActionDraft): boolean {
  const meta = action.toolMeta;
  if (!meta) return false;
  if (meta['code_lifecycle_v1'] !== undefined || meta['code_result_v1'] !== undefined) return false;
  if (typeof action.id === 'string' && action.id.startsWith('code-debug-')) return true;
  if (typeof action.name === 'string' && action.name.endsWith(' / debug export')) return true;
  return meta['code_debug_v1'] !== undefined;
}

export function isCodePipelineAction(action: ToolActionDraft): boolean {
  if (isCodeDebugOnlyAction(action)) return false;
  if (actionNodeType(action) === 'code') return true;
  const meta = action.toolMeta;
  if (!meta) return false;
  return meta['code_lifecycle_v1'] !== undefined || meta['code_result_v1'] !== undefined;
}

export function isRouterPipelineAction(action: ToolActionDraft): boolean {
  const kind = actionNodeType(action);
  return kind === 'router' || kind === 'condition' || kind === 'decision';
}

export function isLlmPipelineAction(action: ToolActionDraft): boolean {
  const kind = actionNodeType(action);
  if (kind !== 'llm' && kind !== 'llm_node') return false;
  const pn = pipelineNodeRecord(action);
  const meta = action.toolMeta ?? {};
  const hasExplicitName = Boolean(
    text(pn?.['node_id']) || text(pn?.['name']) || text(meta['langgraph_node']) || text(meta['original_name']),
  );
  const hasContent = Boolean(text(action.thinking) || text(action.content));
  const isActiveOrFailed =
    Boolean(action.isError) || action.status === 'error' || action.status === 'processing' || action.status === 'running';
  if (!hasExplicitName && !hasContent && !isActiveOrFailed && action['hasThinking'] === false) {
    return false;
  }
  return true;
}

export function isFanoutMemberEnvelopeAction(action: ToolActionDraft): boolean {
  if (actionNodeType(action) === 'fanout_member') return true;
  if (action.type === 'map' || action.type === 'parallel') return true;
  return typeof action.id === 'string' && action.id.startsWith('fanout-member:');
}

const TRANSFORM_TYPE_MAP: Readonly<Record<string, PipelineTransformKind>> = {
  state_modifier: 'StateModifier',
  statemodifier: 'StateModifier',
  split_out: 'SplitOut',
  splitout: 'SplitOut',
  aggregate: 'Aggregate',
};

export function resolveTransformKind(action: ToolActionDraft): PipelineTransformKind | undefined {
  return TRANSFORM_TYPE_MAP[actionNodeType(action)];
}

export function isPrinterTerminalAction(action: ToolActionDraft): boolean {
  const kind = actionNodeType(action);
  return kind === 'printer' || kind === 'printer_terminal';
}

export function isPipelineStateAction(action: ToolActionDraft): boolean {
  return actionNodeType(action) === 'pipeline_state';
}

export function isFanoutSummaryContainerAction(action: ToolActionDraft): boolean {
  const meta = action.toolMeta;
  if (!meta) return false;
  if (meta['fanout_v1'] !== undefined) return false;
  return asRecord(meta['fanout_summary_v1']) !== undefined;
}

function formatActionDurationMs(action: ToolActionDraft): string {
  const pn = pipelineNodeRecord(action);
  const rawMs = pn?.['duration_ms'] ?? action.toolMeta?.['duration_ms'];
  if (typeof rawMs === 'number' && Number.isFinite(rawMs) && rawMs >= 0) {
    if (rawMs < 1000) return `${Math.round(rawMs)}ms`;
    return `${(rawMs / 1000).toFixed(rawMs >= 10_000 ? 1 : 2)}s`;
  }
  const start = typeof action.created_at === 'string' ? Date.parse(action.created_at) : NaN;
  const endRaw = action.ended_at || action.timestamp;
  const end = typeof endRaw === 'string' ? Date.parse(endRaw) : NaN;
  if (Number.isFinite(start) && Number.isFinite(end)) {
    const delta = Math.max(0, end - start);
    if (delta === 0) return '<1s';
    if (delta < 1000) return `${delta}ms`;
    return `${(delta / 1000).toFixed(1)}s`;
  }
  return '';
}

export function extractPipelineNodeSummary(action: ToolActionDraft): PipelineNodeSummary {
  const pn = pipelineNodeRecord(action);
  const meta = action.toolMeta ?? {};
  const outputs = asRecord(action.toolOutputs);
  const nodeType = actionNodeType(action);
  const nodeId =
    text(pn?.['node_id']) ||
    text(pn?.['name']) ||
    text(meta['langgraph_node']) ||
    text(meta['original_name']) ||
    text(action.name) ||
    'Node';
  const model =
    text(pn?.['model']) ||
    text(pn?.['model_name']) ||
    text(meta['ls_model_name']) ||
    text(meta['model_name']) ||
    undefined;
  const changedKeys = Array.isArray(pn?.['changed_keys'])
    ? pn['changed_keys'].filter((k): k is string => typeof k === 'string')
    : undefined;
  const derivedDelta = changedKeys && changedKeys.length > 0
    ? `+${changedKeys.length} ${changedKeys.length === 1 ? 'key' : 'keys'}`
    : undefined;
  const stateDelta = text(pn?.['state_delta']) || text(meta['state_delta']) || derivedDelta || undefined;
  const targetBranch =
    text(pn?.['target_node']) ||
    text(pn?.['selected_branch']) ||
    text(pn?.['target_branch']) ||
    text(pn?.['target']) ||
    text(pn?.['next_step']) ||
    text(meta['next_step']) ||
    text(outputs?.['next_step']) ||
    undefined;
  const condition = text(pn?.['condition']) || text(pn?.['transition']) || text(meta['condition']) || undefined;
  const itemCount = typeof pn?.['item_count'] === 'number' && Number.isFinite(pn['item_count']) ? `${pn['item_count']} items` : '';
  const detail = text(pn?.['detail']) || text(pn?.['summary']) || itemCount || undefined;
  const boundedOut = typeof action.toolOutputs === 'string'
    ? action.toolOutputs.trim().slice(0, 512)
    : outputs && typeof outputs['text'] === 'string'
      ? outputs['text'].trim().slice(0, 512)
      : '';
  const outputText = text(pn?.['output_text']) || text(action.content) || boundedOut || undefined;
  const durationLabel = text(pn?.['duration']) || formatActionDurationMs(action) || undefined;
  return {
    nodeType,
    nodeId,
    model,
    durationLabel,
    stateDelta,
    targetBranch,
    condition,
    detail,
    outputText,
  };
}

const MAX_PREVIEW_INPUT_CHARS = 256 * 1024;
const MAX_PREVIEW_LINES = 24;
const MAX_PREVIEW_CHARS = 4096;

/** Formats a bounded JSON preview string safe for inline timeline rows. */
export function formatBoundedJsonPreview(value: unknown): { readonly text: string; readonly truncated: boolean } | undefined {
  if (value === undefined || value === null) return undefined;
  let formatted: string;
  let truncated = false;
  if (typeof value === 'string') {
    if (value.length > MAX_PREVIEW_INPUT_CHARS) {
      formatted = value.slice(0, MAX_PREVIEW_CHARS);
      truncated = true;
    } else {
      const trimmed = value.trim();
      if (!trimmed) return undefined;
      try {
        const parsed: unknown = JSON.parse(trimmed);
        formatted = typeof parsed === 'object' && parsed !== null ? JSON.stringify(parsed, null, 2) : trimmed;
      } catch {
        formatted = trimmed;
      }
    }
  } else {
    try {
      formatted = JSON.stringify(value, null, 2);
    } catch {
      return undefined;
    }
  }
  if (formatted.length > MAX_PREVIEW_CHARS * 2) {
    formatted = formatted.slice(0, MAX_PREVIEW_CHARS * 2);
    truncated = true;
  }
  const lines = formatted.split('\n');
  if (lines.length > MAX_PREVIEW_LINES) {
    formatted = lines.slice(0, MAX_PREVIEW_LINES).join('\n');
    truncated = true;
  }
  if (formatted.length > MAX_PREVIEW_CHARS) {
    formatted = formatted.slice(0, MAX_PREVIEW_CHARS);
    truncated = true;
  }
  return { text: formatted, truncated };
}
