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
 * `elitea_agent_<application>_v_<version>` (the worker's selector). It is an
 * internal id, never a label (#4019). The server builds it from the internal numbers of the
 * application and its version (`SavedApplicationCallName` in elitea-main), not from the GUIDs
 * of the contract, so the digits here are not a client id. If that name ever carries GUIDs,
 * change this pattern with it; the test next to `stepCategory` ties the two.
 */
const SAVED_CHILD_TOOL_NAME = /^elitea_agent_\d+_v_\d+$/;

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
