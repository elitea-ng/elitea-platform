import { t } from '@/shared/i18n';
import { shortId } from '@/shared/ui/IdText';

import { appliedSkillPresentation, SKILL_APPLIED_STEP } from './appliedSkills';
import { contextLabel, isInstructionNotFound, skillLabel } from './instructionStep';
import { savedChildCallPresentation } from './savedChildCall';
import { parseObjectId } from '@elitea/client-core/ids';

export type SemanticStepCategory = 'context' | 'skill' | 'mcp' | 'toolkit';

const ORCHESTRATOR_PLUMBING_TOOL_NAMES = new Set([
  'search_capabilities',
  'describe_capability',
  'wait_agent',
  'spawn_agent',
]);

const CONTEXT_TOOL_NAMES = new Set(['read_project_context', 'load_project_context', 'search_project_context', 'list_project_context']);
const SKILL_TOOL_NAMES = new Set([
  SKILL_APPLIED_STEP,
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
  if (typeof value === 'object' && value !== null && !Array.isArray(value)) {
    return value as Record<string, unknown>;
  }
  if (typeof value === 'string') {
    const trimmed = value.trim();
    if (trimmed.startsWith('{') && trimmed.endsWith('}')) {
      try {
        const parsed: unknown = JSON.parse(trimmed);
        if (typeof parsed === 'object' && parsed !== null && !Array.isArray(parsed)) {
          return parsed as Record<string, unknown>;
        }
      } catch {
        return undefined;
      }
    }
  }
  return undefined;
}

function firstText(record: Record<string, unknown> | undefined, keys: readonly string[]): string {
  if (!record) return '';
  for (const key of keys) {
    const text = asText(record[key]);
    if (text) return text;
  }
  return '';
}

function plainTextFallback(raw: unknown): string {
  const text = asText(raw);
  return text && !text.startsWith('{') ? text : '';
}

function parentAgentPathLeaf(container: Record<string, unknown> | undefined): string {
  const path = container?.['parent_agent_path'];
  if (!Array.isArray(path)) return '';
  for (let i = path.length - 1; i >= 0; i--) {
    const item = path[i];
    if (typeof item === 'string') {
      const cleaned = item.trim();
      if (cleaned) return cleaned;
    } else if (typeof item === 'object' && item !== null && !Array.isArray(item)) {
      const name = asText((item as Record<string, unknown>)['name']);
      if (name) return name;
    }
  }
  return '';
}

function launchOutputName(outputs: Record<string, unknown> | undefined): string {
  if (!outputs) return '';
  const directLeaf = parentAgentPathLeaf(outputs);
  if (directLeaf) return directLeaf;
  const directField = firstText(outputs, ['name', 'entity_name', 'target_name', 'display_name', 'agent_name', 'pipeline_name']);
  if (directField) return directField;
  for (const variant of ['Completed', 'Failed', 'Paused']) {
    const nested = asRecord(outputs[variant]);
    const nestedLeaf = parentAgentPathLeaf(nested) || firstText(nested, ['name', 'entity_name', 'target_name', 'display_name']);
    if (nestedLeaf) return nestedLeaf;
  }
  return '';
}

function resolveLaunchCapabilityTarget(action: {
  readonly toolInputs?: unknown;
  readonly toolOutputs?: unknown;
  readonly toolMeta?: Record<string, unknown> | undefined;
}): string {
  const metaTarget = asText(action.toolMeta?.['display_target']);
  if (metaTarget) return metaTarget;

  const outputs = asRecord(action.toolOutputs);
  const outputName = launchOutputName(outputs);
  if (outputName) return outputName;

  const inputs = asRecord(action.toolInputs);
  const explicitName = firstText(inputs, ['name', 'entity_name', 'target_name', 'display_name']);
  if (explicitName) return explicitName;

  const metaFallback =
    firstText(action.toolMeta, ['entity_name', 'target_name', 'display_name']) ||
    firstText(asRecord(action.toolMeta?.['metadata']), ['display_name', 'entity_name', 'target_name']);
  if (metaFallback) return metaFallback;

  const kind = asText(inputs?.['kind']);
  const rawId = inputs?.['id'];
  const hasObjectId = parseObjectId(typeof rawId === 'string' ? rawId.trim() : rawId) !== null;
  if (kind && hasObjectId) {
    return `${kind} #${shortId(String(rawId).trim())}`;
  }
  return '';
}

export interface SemanticStepPresentation {
  readonly category: SemanticStepCategory;
  readonly labelKey: string;
  readonly labelDefault: string;
  readonly target: string;
}

/** Classifies a tool action into Context, Skill, MCP, or Toolkit for calm activity rows. */
function classifyStepCategory(action: {
  readonly name?: string | undefined;
  readonly original_name?: string | undefined;
  readonly toolMeta?: Record<string, unknown> | undefined;
}): SemanticStepCategory {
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
    readonly toolInputs?: unknown;
    readonly toolOutputs?: unknown;
    readonly toolMeta?: Record<string, unknown> | undefined;
  },
): boolean {
  if (isReasoningAction(action)) return false;
  // Never hide failed or HITL-paused delegation/lookup calls from the operator.
  if (action.isError || action.status === 'error' || action.status === 'action_required') return false;
  const name = asText(action.name).toLowerCase();
  const originalName = asText(action.original_name).toLowerCase();
  if (name === 'launch_capability' || originalName === 'launch_capability') {
    return resolveLaunchCapabilityTarget(action) === '';
  }
  return ORCHESTRATOR_PLUMBING_TOOL_NAMES.has(name) || ORCHESTRATOR_PLUMBING_TOOL_NAMES.has(originalName);
}

/** Resolves calm V3 category, action verb label, and semantic target without exposing internal skill/context tool names. */
export function resolveSemanticStepPresentation(
  action: {
    readonly name?: string | undefined;
    readonly original_name?: string | undefined;
    readonly status?: string | undefined;
    readonly toolInputs?: unknown;
    readonly toolOutputs?: unknown;
    readonly toolMeta?: Record<string, unknown> | undefined;
  },
): SemanticStepPresentation {
  const category = classifyStepCategory(action);
  const rawName = asText(action.name);
  const lower = (asText(action.original_name) || rawName).toLowerCase();
  const isRunning = action.status === 'processing' || action.status === 'running';
  const inputs = asRecord(action.toolInputs);
  const outputs = asRecord(action.toolOutputs);
  const rawArgText = plainTextFallback(action.toolInputs);
  const metaTarget = asText(action.toolMeta?.['display_target']);
  const loadedSkill = asText(action.toolMeta?.['loaded_skill']);

  if (lower === 'launch_capability' || rawName.toLowerCase() === 'launch_capability') {
    return {
      category: 'toolkit',
      labelKey: 'features.chatMessages.delegation.v3CalledSavedEntity',
      labelDefault: 'Called saved:',
      target: resolveLaunchCapabilityTarget(action) || rawArgText || 'Saved entity',
    };
  }
  if (lower === 'run_skill_script' || rawName.toLowerCase() === 'run_skill_script') {
    return {
      category: 'skill',
      labelKey: isRunning
        ? 'features.chatMessages.stepCategory.skillCodeRunning'
        : 'features.chatMessages.stepCategory.skillCodeExec',
      labelDefault: isRunning ? 'Executing skill code file:' : 'Executed skill code file:',
      target: firstText(inputs, ['script_path', 'path', 'file']) || firstText(outputs, ['script_path', 'path']) || firstText(inputs, ['skill', 'skill_name']) || metaTarget || loadedSkill || rawArgText || 'Skill script',
    };
  }
  if (lower === 'read_skill_file' || lower === 'load_skill_resource' || rawName.toLowerCase() === 'read_skill_file' || rawName.toLowerCase() === 'load_skill_resource') {
    return {
      category: 'skill',
      labelKey: isRunning
        ? 'features.chatMessages.stepCategory.skillFileLoading'
        : 'features.chatMessages.stepCategory.skillFileLoad',
      labelDefault: isRunning ? 'Loading skill file:' : 'Loaded skill file:',
      target: firstText(inputs, ['path', 'file', 'file_path', 'resource_path']) || firstText(outputs, ['path', 'file_path']) || firstText(inputs, ['skill', 'skill_name']) || metaTarget || loadedSkill || rawArgText || 'Skill file',
    };
  }
  // #4091: a pinned or mentioned skill the run applied (`invoked_skills`); see `./appliedSkills`.
  if (lower === SKILL_APPLIED_STEP) return appliedSkillPresentation(firstText(inputs, ['name']));
  if (lower === 'load_skill' || rawName.toLowerCase() === 'load_skill') {
    // ADR-0050 amendment 3, decision 7: a skill the model loaded from the
    // project's catalogue says so.
    const byModel = !isRunning && outputs?.['loaded_by_model'] === true;
    return {
      category: 'skill',
      ...skillLabel(action, isRunning, byModel),
      target: firstText(inputs, ['skill', 'skill_name', 'name']) || firstText(outputs, ['skill', 'skill_name', 'name']) || metaTarget || loadedSkill || rawArgText || 'Skill',
    };
  }
  if (lower === 'list_skills' || rawName.toLowerCase() === 'list_skills') {
    return {
      category: 'skill',
      labelKey: isRunning
        ? 'features.chatMessages.stepCategory.skillListing'
        : 'features.chatMessages.stepCategory.skillList',
      labelDefault: isRunning ? 'Listing skills:' : 'Listed skills:',
      target: firstText(inputs, ['query', 'filter']) || metaTarget || rawArgText || 'Available skills',
    };
  }
  if (lower === 'search_project_context' || rawName.toLowerCase() === 'search_project_context') {
    return {
      category: 'context',
      labelKey: isRunning
        ? 'features.chatMessages.stepCategory.contextSearching'
        : 'features.chatMessages.stepCategory.contextSearch',
      labelDefault: isRunning ? 'Searching project context:' : 'Searched project context:',
      target: firstText(inputs, ['query']) || metaTarget || rawArgText || 'Project context',
    };
  }
  if (lower === 'list_project_context' || rawName.toLowerCase() === 'list_project_context') {
    return {
      category: 'context',
      labelKey: isRunning
        ? 'features.chatMessages.stepCategory.contextListing'
        : 'features.chatMessages.stepCategory.contextList',
      labelDefault: isRunning ? 'Listing project context:' : 'Listed project context:',
      target: firstText(inputs, ['prefix', 'path']) || metaTarget || rawArgText || 'Project entries',
    };
  }
  if (category === 'context') {
    return {
      category: 'context',
      ...contextLabel(action, isRunning),
      target: firstText(inputs, ['entry_path', 'path', 'title', 'query']) || firstText(outputs, ['entry_path', 'path', 'title']) || metaTarget || rawArgText || 'Project context',
    };
  }
  if (category === 'skill') {
    return {
      category: 'skill',
      labelKey: isRunning
        ? 'features.chatMessages.stepCategory.skillLoading'
        : 'features.chatMessages.stepCategory.skill',
      labelDefault: isRunning ? 'Loading skill:' : 'Loaded skill:',
      target: firstText(inputs, ['script_path', 'path', 'file', 'skill', 'skill_name', 'name']) || metaTarget || loadedSkill || rawArgText || 'Skill',
    };
  }
  const savedChild = savedChildCallPresentation(rawName, lower, isRunning, action.toolMeta);
  if (savedChild) return savedChild;
  const toolkitName = asText(action.toolMeta?.['display_name']) || asText(action.toolMeta?.['toolkit_name']);
  const target = toolkitName && rawName && toolkitName.toLowerCase() !== rawName.toLowerCase()
    ? `${toolkitName} · ${rawName}`
    : (rawName || 'Action');
  if (category === 'mcp') {
    return { category, labelKey: 'features.chatMessages.stepCategory.mcp', labelDefault: 'MCP call:', target };
  }
  return { category: 'toolkit', labelKey: 'features.chatMessages.stepCategory.toolkit', labelDefault: 'Toolkit call:', target };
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
    const start = parseEpochMs(nonEmptyTime(action.created_at) ?? nonEmptyTime(action.timestamp) ?? nonEmptyTime(action.ended_at));
    if (!Number.isNaN(start)) minStart = Math.min(minStart, start);
    const end = parseEpochMs(
      nonEmptyTime(action.ended_at) ?? nonEmptyTime(action.timestamp) ?? nonEmptyTime(action.created_at),
    );
    if (!Number.isNaN(end)) maxEnd = Math.max(maxEnd, end);
  }
  if (minStart === Infinity) return '<1s';
  const effectiveEnd = isStreaming && liveNowMs !== undefined ? Math.max(maxEnd === -Infinity ? minStart : maxEnd, liveNowMs) : maxEnd;
  if (effectiveEnd === -Infinity) return '<1s';
  return formatCompactDuration(minStart, effectiveEnd);
}

interface ActionMetaInput {
  readonly name?: string | undefined;
  readonly original_name?: string | undefined;
  readonly toolOutputs?: unknown;
  readonly status?: string | undefined;
  readonly timestamp?: string | undefined;
  readonly created_at?: unknown;
  readonly ended_at?: unknown;
}

function formatActionElapsed(action: ActionMetaInput): string {
  const startRaw = action.created_at;
  const endRaw = action.ended_at ?? action.timestamp;
  if (typeof startRaw === 'string' && typeof endRaw === 'string') {
    const startMs = new Date(startRaw).getTime();
    const endMs = new Date(endRaw).getTime();
    if (!Number.isNaN(startMs) && !Number.isNaN(endMs)) {
      const deltaMs = Math.max(0, endMs - startMs);
      if (deltaMs > 0 && deltaMs < 1000) return `${deltaMs}ms`;
      if (deltaMs >= 1000) return formatActionsDuration([action], action.status === 'processing');
    }
  }
  return '';
}

function resolveActionStatusText(status: string | undefined, isError: boolean): string {
  if (isError) return t('features.chatMessages.stepMetaError', 'Failed');
  if (status === 'processing' || status === 'running') return t('features.chatMessages.statusRunning', 'Running');
  if (status === 'cancelled') return t('features.chatMessages.stepMetaCancelled', 'Cancelled');
  if (status === 'action_required') return t('features.chatMessages.stepMetaActionRequired', 'Action required');
  return t('features.chatMessages.stepMetaComplete', 'Complete');
}

export function buildActionMetaLine(action: ActionMetaInput, stepTitle: string, isError: boolean): string {
  const elapsed = formatActionElapsed(action);
  const statusText = !isError && isInstructionNotFound(action)
    ? t('features.chatMessages.stepMetaSkipped', 'Skipped')
    : resolveActionStatusText(action.status, isError);
  const rawName = (action.name ?? '').trim();
  const slug = rawName && rawName.toLowerCase() !== stepTitle.toLowerCase() ? rawName : '';
  return [elapsed, statusText, slug].filter(Boolean).join(' · ');
}
