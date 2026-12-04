import type { ToolActionDraft } from '@/entities/message/lib/toolActions';

export type SemanticStepCategory = 'context' | 'skill' | 'mcp' | 'toolkit';

const ORCHESTRATOR_PLUMBING_TOOL_NAMES = new Set([
  'search_capabilities',
  'describe_capability',
  'wait_agent',
  'spawn_agent',
  'launch_capability',
]);

const CONTEXT_TOOL_NAMES = new Set(['read_project_context', 'search_project_context', 'list_project_context']);
const SKILL_TOOL_NAMES = new Set([
  'load_skill',
  'read_skill_file',
  'run_skill_script',
  'list_skills',
  'load_skill_resource',
]);

function asText(value: unknown): string {
  return typeof value === 'string' ? value.trim() : '';
}

function asRecord(value: unknown): Record<string, unknown> | undefined {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined;
}

/** Classifies a tool action into Context, Skill, MCP, or Toolkit for calm activity rows. */
export function classifyStepCategory(action: Pick<ToolActionDraft, 'name' | 'original_name' | 'toolMeta'>): SemanticStepCategory {
  const name = asText(action.name).toLowerCase();
  const originalName = asText(action.original_name).toLowerCase();
  const toolkitType = asText(action.toolMeta?.['toolkit_type']).toLowerCase();
  const toolkitName = asText(action.toolMeta?.['toolkit_name']).toLowerCase();
  const mcpServerUrl = asText(action.toolMeta?.['mcp_server_url']);

  if (CONTEXT_TOOL_NAMES.has(name) || CONTEXT_TOOL_NAMES.has(originalName) || toolkitType === 'context' || toolkitType === 'project_context') {
    return 'context';
  }
  if (SKILL_TOOL_NAMES.has(name) || SKILL_TOOL_NAMES.has(originalName) || toolkitType === 'skill' || toolkitType === 'skills') {
    return 'skill';
  }
  if (toolkitType === 'mcp' || mcpServerUrl !== '' || toolkitName.startsWith('mcp:') || toolkitName === 'mcp') {
    return 'mcp';
  }
  return 'toolkit';
}

/** Returns true when a tool action represents a model reasoning burst rather than a tool call. */
export function isReasoningAction(action: { readonly type?: string | null | undefined }): boolean {
  return action.type === 'llm' || action.type === 'thinking_step' || action.type === 'summary';
}

/**
 * Returns true for internal Orchestrator/delegation discovery and launch plumbing
 * that surfaces higher-level delegation chips instead of raw coordinator tool rows.
 */
export function isOrchestratorPlumbingAction(
  action: {
    readonly type?: string | null | undefined;
    readonly name?: string | null | undefined;
    readonly original_name?: string | null | undefined;
    readonly status?: string | null | undefined;
    readonly isError?: boolean | undefined;
  },
): boolean {
  if (isReasoningAction(action)) return false;
  // Never hide failed or HITL-paused delegation/lookup calls from the operator.
  if (action.isError || action.status === 'error' || action.status === 'action_required') return false;
  const name = asText(action.name).toLowerCase();
  const originalName = asText(action.original_name).toLowerCase();
  return ORCHESTRATOR_PLUMBING_TOOL_NAMES.has(name) || ORCHESTRATOR_PLUMBING_TOOL_NAMES.has(originalName);
}

/** Concise target label extracted from tool metadata or arguments. */
export function extractSemanticTarget(action: Pick<ToolActionDraft, 'name' | 'toolInputs' | 'toolMeta'>): string {
  const name = asText(action.name);
  const lowerName = name.toLowerCase();
  const inputs = asRecord(action.toolInputs);
  if (inputs) {
    const contextPath = asText(inputs['entry_path']) || asText(inputs['path']);
    if (CONTEXT_TOOL_NAMES.has(lowerName) && contextPath) return contextPath;
    const skillName =
      asText(inputs['skill']) ||
      asText(inputs['skill_name']) ||
      asText(inputs['file']) ||
      asText(inputs['script_path']);
    if (SKILL_TOOL_NAMES.has(lowerName) && skillName) return skillName;
  }
  const toolkitName = asText(action.toolMeta?.['display_name']) || asText(action.toolMeta?.['toolkit_name']);
  if (toolkitName && name && toolkitName.toLowerCase() !== name.toLowerCase()) {
    return `${toolkitName} · ${name}`;
  }
  return name || 'Action';
}

/** Compact duration string matching v3 calm transcripts (`<1s`, `8s`, `1m 4s`). */
function formatCompactDuration(startMs: number, endMs: number): string {
  const deltaMs = Math.max(0, endMs - startMs);
  const totalSeconds = Math.floor(deltaMs / 1000);
  if (totalSeconds < 1) return '<1s';
  const hours = Math.floor(totalSeconds / 3600);
  const minutes = Math.floor((totalSeconds % 3600) / 60);
  const seconds = totalSeconds % 60;
  if (hours > 0) return `${hours}h ${minutes}m`;
  if (minutes > 0) return `${minutes}m ${seconds}s`;
  return `${seconds}s`;
}

function nonEmptyTime(value: unknown): string | number | undefined {
  if (typeof value === 'string') return value.trim() !== '' ? value : undefined;
  return typeof value === 'number' ? value : undefined;
}

function parseEpochMs(value: unknown): number {
  if (typeof value !== 'string' && typeof value !== 'number') return NaN;
  return new Date(value).getTime();
}

/** Computes wall-clock span across actions, ticking against `liveNowMs` while streaming. */
export function formatActionsDuration(
  actions: readonly { readonly created_at?: unknown; readonly timestamp?: unknown; readonly ended_at?: unknown }[],
  isStreaming: boolean,
  liveNowMs?: number,
): string {
  let minStart = Infinity;
  let maxEnd = -Infinity;
  for (const action of actions) {
    const start = parseEpochMs(nonEmptyTime(action.created_at) ?? nonEmptyTime(action.timestamp));
    if (!Number.isNaN(start)) minStart = Math.min(minStart, start);
    const end = parseEpochMs(
      nonEmptyTime(action.timestamp) ?? nonEmptyTime(action.ended_at) ?? nonEmptyTime(action.created_at),
    );
    if (!Number.isNaN(end)) maxEnd = Math.max(maxEnd, end);
  }
  if (minStart === Infinity) return '<1s';
  const effectiveEnd = isStreaming && liveNowMs !== undefined ? Math.max(maxEnd === -Infinity ? minStart : maxEnd, liveNowMs) : maxEnd;
  if (effectiveEnd === -Infinity) return '<1s';
  return formatCompactDuration(minStart, effectiveEnd);
}
