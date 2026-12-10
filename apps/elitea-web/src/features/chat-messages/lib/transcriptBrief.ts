import type { ToolActionDraft } from '@/entities/message/lib/toolActions';
import { convertJsonToString } from '@/shared/lib/json';

import {
  isCodePipelineAction,
  isFanoutMemberEnvelopeAction,
  isLlmPipelineAction,
  isPrinterTerminalAction,
  isRouterPipelineAction,
  resolveTransformKind,
} from './stepNodeCategory';
import type { BriefTraceStepRef } from './transcriptRuns.types';

const BRIEF_PRIORITY_KEYS = ['task', 'prompt', 'input', 'query', 'message'] as const;

function asPlainRecord(value: unknown): Record<string, unknown> | undefined {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined;
}

/**
 * Extracts a human-readable Task brief string from raw `tool_inputs`, returning
 * `undefined` when empty (`""`, `"{}"`, `[]`, `null`, `{}`) so empty trace
 * inputs never render synthetic placeholder noise.
 */
export function extractBriefFromToolInputs(raw: unknown): string | undefined {
  if (raw === null || raw === undefined) return undefined;
  if (typeof raw === 'string') {
    const trimmed = raw.trim();
    if (!trimmed || trimmed === '{}' || trimmed === '[]' || trimmed === 'null') return undefined;
    if (trimmed.startsWith('{') || trimmed.startsWith('[')) {
      try {
        return extractBriefFromToolInputs(JSON.parse(trimmed));
      } catch {
        return trimmed;
      }
    }
    return trimmed;
  }
  if (Array.isArray(raw)) {
    return raw.length > 0 ? convertJsonToString(raw) : undefined;
  }
  const record = asPlainRecord(raw);
  if (!record || Object.keys(record).length === 0) return undefined;
  for (const key of BRIEF_PRIORITY_KEYS) {
    const value = record[key];
    if (typeof value === 'string' && value.trim()) return value.trim();
  }
  return convertJsonToString(record);
}

function isPipelineInnerNode(draft: ToolActionDraft): boolean {
  return (
    isCodePipelineAction(draft) ||
    isRouterPipelineAction(draft) ||
    isLlmPipelineAction(draft) ||
    Boolean(resolveTransformKind(draft)) ||
    isPrinterTerminalAction(draft)
  );
}

function hasAgentOrPipelineWrapperType(draft: ToolActionDraft): boolean {
  if (!draft.parent_agent_name) return true;
  const toolkitType = draft.toolMeta?.['toolkit_type'];
  if (toolkitType === 'pipeline' || toolkitType === 'application') return true;
  const agentType = draft.toolMeta?.['agent_type'];
  return agentType === 'pipeline' || agentType === 'agent' || agentType === 'application';
}

/**
 * True only for the invocation wrapper action of a child agent/pipeline run
 * (including failed wrappers so errored runs still surface their real brief).
 * Inner MCP/toolkit/code steps are excluded so tool arguments never masquerade
 * as the run's Task brief.
 */
function isRunBriefWrapperAction(draft: ToolActionDraft, blockName: string): boolean {
  if (!blockName || draft.type !== 'tool' || isFanoutMemberEnvelopeAction(draft)) return false;
  if (draft.name !== blockName && draft.original_name !== blockName) return false;
  if (isPipelineInnerNode(draft)) return false;
  return hasAgentOrPipelineWrapperType(draft);
}

/**
 * Resolves the child run's Task brief strictly from its invocation wrapper row,
 * falling back to that wrapper row's trace-step identity for lazy post-F5
 * hydration instead of fabricating `<name> (Tier N)` placeholders or stealing
 * inner tool inputs.
 */
export function resolveChildRunBrief(
  drafts: readonly ToolActionDraft[],
  blockName: string,
): { readonly brief: string; readonly briefTraceStep?: BriefTraceStepRef | undefined } {
  const wrappers = drafts.filter((draft) => isRunBriefWrapperAction(draft, blockName));
  for (const draft of wrappers) {
    const brief = extractBriefFromToolInputs(draft.toolInputs);
    if (brief) return { brief };
  }
  const hydrating = wrappers.find(
    (draft) => draft.traceStepId !== undefined && draft.traceMessageGroupId !== undefined,
  );
  if (hydrating?.traceStepId !== undefined && hydrating.traceMessageGroupId !== undefined) {
    return {
      brief: '',
      briefTraceStep: {
        traceStepId: hydrating.traceStepId,
        traceMessageGroupId: hydrating.traceMessageGroupId,
      },
    };
  }
  return { brief: '' };
}
