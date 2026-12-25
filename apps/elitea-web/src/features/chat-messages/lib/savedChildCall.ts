/**
 * #4019: the activity-row label of a call to a saved child agent or pipeline.
 * Split out of `stepCategory.ts`, which calls it before its generic
 * "Toolkit call" fallback, to keep that file within its length budget.
 */
import { t } from '@/shared/i18n';

/** Structurally a `SemanticStepPresentation` of the toolkit category (not imported, to keep the two files acyclic). */
interface SavedChildCallPresentation {
  readonly category: 'toolkit';
  readonly labelKey: string;
  readonly labelDefault: string;
  readonly target: string;
}

function asText(value: unknown): string {
  return typeof value === 'string' ? value.trim() : '';
}

/**
 * The tool name a parent agent calls a saved child agent or pipeline by:
 * `elitea_agent_` and 24 hex digits, a digest of the two GUIDs (`SavedApplicationCallName` in
 * elitea-main, `application_tool_name` in the worker). It is an internal id, never a label
 * (#4019). Chats from before the change to GUIDs hold `elitea_agent_<number>_v_<number>`.
 */
const SAVED_CHILD_TOOL_NAME = /^elitea_agent_(?:[0-9a-f]{24}|\d+_v_\d+)$/;

/** #4019: a call to a saved child names the child, as `launch_capability` does; `undefined` for any other tool. */
export function savedChildCallPresentation(
  rawName: string,
  lower: string,
  isRunning: boolean,
  meta: Record<string, unknown> | undefined,
): SavedChildCallPresentation | undefined {
  if (!SAVED_CHILD_TOOL_NAME.test(rawName.toLowerCase()) && !SAVED_CHILD_TOOL_NAME.test(lower)) return undefined;
  const pipeline = asText(meta?.['toolkit_type']) === 'pipeline' || asText(meta?.['agent_type']) === 'pipeline';
  const fallback = pipeline
    ? t('features.chatMessages.delegation.kindSavedPipeline', 'Saved Pipeline')
    : t('features.chatMessages.delegation.kindSavedAgent', 'Saved Agent');
  const target = asText(meta?.['display_name']) || asText(meta?.['toolkit_name']) || fallback;
  if (!isRunning) {
    return { category: 'toolkit', labelKey: 'features.chatMessages.delegation.v3CalledSavedEntity', labelDefault: 'Called saved:', target };
  }
  return pipeline
    ? { category: 'toolkit', labelKey: 'features.chatMessages.delegation.savedPipeline', labelDefault: 'Calling saved pipeline:', target }
    : { category: 'toolkit', labelKey: 'features.chatMessages.delegation.savedAgent', labelDefault: 'Calling saved agent:', target };
}
